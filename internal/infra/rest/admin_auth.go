package rest

import (
	"context"
	"crypto/subtle"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/switchyard-hq/team-manager/internal/app/signin"
	"github.com/switchyard-hq/team-manager/internal/domain/people"
	"github.com/switchyard-hq/team-manager/internal/platform"
)

const (
	// minAdminTokenLength is the shortest admin token accepted at startup.
	minAdminTokenLength = 32
	// defaultMaxAuthFailures is how many bad tokens a client IP may send per
	// authFailureWindow before it is locked out until the window ends, when
	// the caller sets no limit.
	defaultMaxAuthFailures = 5
	authFailureWindow      = time.Minute
	// pruneFailuresOver is the number of tracked IPs above which expired
	// windows are dropped, so the map cannot grow without bound.
	pruneFailuresOver = 1024
	bearerPrefix      = "Bearer "
	// tokenActor names whoever used the admin token in the audit log.
	tokenActor = "admin"
)

// ErrWeakAdminToken means the configured admin token is too short.
var ErrWeakAdminToken = errors.New("admin token must be at least 32 characters")

// authAuditor records failed admin logins; postgres.Repository is one.
type authAuditor interface {
	RecordAuthFailure(ctx context.Context, clientIP string, at time.Time) error
}

// sessionChecker knows who a console session belongs to; signin.Service is one.
type sessionChecker interface {
	// Person returns who is signed in, or signin.ErrNoSession.
	Person(ctx context.Context, token string) (*people.Person, error)
}

// caller is who sent an admin request: a person, or whoever holds the admin
// token (person is nil).
type caller struct{ person *people.Person }

// callerKey is the context key of the request's caller.
type callerKey struct{}

// callerOf returns who sent the request; the guard has put them in ctx.
func callerOf(ctx context.Context) caller {
	who, _ := ctx.Value(callerKey{}).(caller)
	return who
}

// name is what the audit log calls the caller.
func (c caller) name() string {
	if c.person == nil {
		return tokenActor
	}
	return c.person.Email()
}

// role is what the caller may do; the admin token may do everything.
func (c caller) role() people.Role {
	if c.person == nil {
		return people.Admin
	}
	return c.person.Role()
}

// AdminAuth guards the admin API. People send the session cookie they got
// by signing in; scripts, and whoever adds the first admin, send
// "Authorization: Bearer <admin token>". Anyone let in may read, but only
// an admin may change anything.
//
// The token is compared in constant time. Every wrong one is audited, and a
// client IP that fails maxFailures times in a window is answered 429 until
// the window ends, so the token cannot be guessed. A session is too long to
// guess, so an unknown one, like none at all, is just answered 401.
type AdminAuth struct {
	token       []byte
	sessions    sessionChecker
	crossSite   *http.CrossOriginProtection
	maxFailures int
	audit       authAuditor
	now         func() time.Time
	log         *slog.Logger
	mu          sync.Mutex
	failed      map[string]failures // by client IP
}

// failures counts one IP's bad tokens since the window started.
type failures struct {
	count int
	since time.Time
}

// NewAdminAuth checks the token is strong enough and returns the guard.
// maxFailures is the bad tokens an IP may send per minute; zero means 5.
func NewAdminAuth(
	token platform.Secret, sessions sessionChecker, maxFailures int, audit authAuditor, now func() time.Time,
	log *slog.Logger,
) (*AdminAuth, error) {
	if len(token.Reveal()) < minAdminTokenLength {
		return nil, ErrWeakAdminToken
	}
	if maxFailures <= 0 {
		maxFailures = defaultMaxAuthFailures
	}
	return &AdminAuth{
		token: []byte(token.Reveal()), sessions: sessions, crossSite: http.NewCrossOriginProtection(),
		maxFailures: maxFailures,
		audit:       audit, now: now, log: log, failed: map[string]failures{},
	}, nil
}

// guard lets a request through to next with the admin token or a session,
// and tells next who the caller is.
func (a *AdminAuth) guard(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var who caller
		var allowed bool
		if r.Header.Get("Authorization") != "" {
			allowed = a.checkToken(w, r)
		} else {
			who, allowed = a.checkSession(w, r)
		}
		if allowed {
			next(w, r.WithContext(context.WithValue(r.Context(), callerKey{}, who)))
		}
	}
}

// checkToken reports whether the request carries the admin token; if not,
// it has answered the request.
func (a *AdminAuth) checkToken(w http.ResponseWriter, r *http.Request) bool {
	clientAddr := clientIP(r)
	now := a.now()
	if wait := a.lockedFor(clientAddr, now); wait > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Round(time.Second).Seconds())))
		writeError(w, http.StatusTooManyRequests, codeTooManyAttempts, "too many failed attempts; try again later")
		return false
	}
	given, ok := strings.CutPrefix(r.Header.Get("Authorization"), bearerPrefix)
	if !ok || subtle.ConstantTimeCompare([]byte(given), a.token) != 1 {
		a.fail(r.Context(), clientAddr, now)
		writeUnauthorized(w, "a valid admin token is required")
		return false
	}
	return true
}

// checkSession returns the person signed in, if they may do what the
// request asks; if not, it has answered the request.
func (a *AdminAuth) checkSession(w http.ResponseWriter, r *http.Request) (caller, bool) {
	cookie, err := r.Cookie(sessionCookie)
	if err != nil {
		writeUnauthorized(w, "sign in, or send the admin token")
		return caller{}, false
	}
	person, err := a.sessions.Person(r.Context(), cookie.Value)
	switch {
	case errors.Is(err, signin.ErrNoSession):
		writeUnauthorized(w, "the session is over; sign in again")
		return caller{}, false
	case err != nil:
		a.log.ErrorContext(r.Context(), "session check failed", slog.Any("error", err))
		writeError(w, http.StatusInternalServerError, codeInternal, "internal error")
		return caller{}, false
	}
	if r.Method != http.MethodGet && !person.Role().CanChange() {
		writeError(w, http.StatusForbidden, codeForbidden, "only an admin may change this")
		return caller{}, false
	}
	// The browser sends the cookie by itself, so check this site sent the
	// request. (The check lets reads through.)
	if err := a.crossSite.Check(r); err != nil {
		writeError(w, http.StatusForbidden, codeForbidden, "requests from another site are refused")
		return caller{}, false
	}
	return caller{person: person}, true
}

// writeUnauthorized answers 401.
func writeUnauthorized(w http.ResponseWriter, message string) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="switchyard-admin"`)
	writeError(w, http.StatusUnauthorized, codeUnauthorized, message)
}

// lockedFor returns how long clientAddr stays locked out; 0 if it is not.
func (a *AdminAuth) lockedFor(clientAddr string, now time.Time) time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()
	entry, ok := a.failed[clientAddr]
	if !ok || entry.count < a.maxFailures {
		return 0
	}
	return max(entry.since.Add(authFailureWindow).Sub(now), 0)
}

// fail counts a bad token from clientAddr and audits it.
func (a *AdminAuth) fail(ctx context.Context, clientAddr string, now time.Time) {
	a.mu.Lock()
	entry := a.failed[clientAddr]
	if now.Sub(entry.since) >= authFailureWindow {
		entry = failures{since: now}
	}
	entry.count++
	a.failed[clientAddr] = entry
	if len(a.failed) > pruneFailuresOver {
		for other, old := range a.failed {
			if now.Sub(old.since) >= authFailureWindow {
				delete(a.failed, other)
			}
		}
	}
	a.mu.Unlock()

	// The audit outlives a client that hangs up.
	if err := a.audit.RecordAuthFailure(context.WithoutCancel(ctx), clientAddr, now); err != nil {
		a.log.ErrorContext(ctx, "audit failed admin login", slog.String("client_ip", clientAddr), slog.Any("error", err))
	}
	a.log.WarnContext(ctx, "admin login failed", slog.String("client_ip", clientAddr))
}

// clientIP is the caller's IP from the connection. Proxy headers are not
// trusted: anyone could set them to dodge the lockout.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
