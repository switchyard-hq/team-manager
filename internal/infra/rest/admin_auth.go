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
)

// ErrWeakAdminToken means the configured admin token is too short.
var ErrWeakAdminToken = errors.New("admin token must be at least 32 characters")

// authAuditor records failed admin logins; postgres.Repository is one.
type authAuditor interface {
	RecordAuthFailure(ctx context.Context, clientIP string, at time.Time) error
}

// AdminAuth guards the admin API: callers send "Authorization: Bearer
// <admin token>". The token is compared in constant time. Every failure is
// audited, and a client IP that fails maxFailures times in a window is
// answered 429 until the window ends, so the token cannot be guessed.
type AdminAuth struct {
	token       []byte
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
	token platform.Secret, maxFailures int, audit authAuditor, now func() time.Time, log *slog.Logger,
) (*AdminAuth, error) {
	if len(token.Reveal()) < minAdminTokenLength {
		return nil, ErrWeakAdminToken
	}
	if maxFailures <= 0 {
		maxFailures = defaultMaxAuthFailures
	}
	return &AdminAuth{
		token: []byte(token.Reveal()), maxFailures: maxFailures,
		audit: audit, now: now, log: log, failed: map[string]failures{},
	}, nil
}

// guard lets a request through to next only with the admin token.
func (a *AdminAuth) guard(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		clientAddr := clientIP(r)
		now := a.now()
		if wait := a.lockedFor(clientAddr, now); wait > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(int(wait.Round(time.Second).Seconds())))
			writeError(w, http.StatusTooManyRequests, codeTooManyAttempts, "too many failed attempts; try again later")
			return
		}
		given, ok := strings.CutPrefix(r.Header.Get("Authorization"), bearerPrefix)
		if !ok || subtle.ConstantTimeCompare([]byte(given), a.token) != 1 {
			a.fail(r.Context(), clientAddr, now)
			w.Header().Set("WWW-Authenticate", `Bearer realm="switchyard-admin"`)
			writeError(w, http.StatusUnauthorized, codeUnauthorized, "a valid admin token is required")
			return
		}
		next(w, r)
	}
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
