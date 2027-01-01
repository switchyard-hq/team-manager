package rest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/switchyard-hq/go-service-kit/httpapi"
	"github.com/switchyard-hq/go-service-kit/secret"

	"github.com/switchyard-hq/team-manager/internal/app/signin"
	"github.com/switchyard-hq/team-manager/internal/domain/people"
)

// tokenActor names whoever used the admin token in the audit log.
const tokenActor = "admin"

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
	sender, _ := ctx.Value(callerKey{}).(caller)
	return sender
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
// A session is too long to guess, so an unknown one is just answered 401.
type AdminAuth struct {
	adminToken *httpapi.AdminTokenAuth
	sessions   sessionChecker
	crossSite  *http.CrossOriginProtection
	logger     *slog.Logger
}

// NewAdminAuth returns the guard for the admin token and the sessions.
// maxFailures is the bad tokens an IP may send per minute; zero means 5.
func NewAdminAuth(
	token secret.Value, sessions sessionChecker, maxFailures int, auditor httpapi.AuthFailureAuditor,
	now func() time.Time, logger *slog.Logger,
) (*AdminAuth, error) {
	adminToken, err := httpapi.NewAdminTokenAuth(token, maxFailures, auditor, now, logger)
	if err != nil {
		return nil, fmt.Errorf("admin token: %w", err)
	}
	return &AdminAuth{
		adminToken: adminToken, sessions: sessions, crossSite: http.NewCrossOriginProtection(), logger: logger,
	}, nil
}

// guard lets a request through to next with the admin token or a session,
// and tells next who the caller is.
func (a *AdminAuth) guard(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var sender caller
		var allowed bool
		if r.Header.Get("Authorization") != "" {
			allowed = a.adminToken.Check(writeError, w, r)
		} else {
			sender, allowed = a.checkSession(w, r)
		}
		if allowed {
			next(w, r.WithContext(context.WithValue(r.Context(), callerKey{}, sender)))
		}
	}
}

// checkSession returns the person signed in, if they may do what the
// request asks; if not, it has answered the request.
func (a *AdminAuth) checkSession(w http.ResponseWriter, r *http.Request) (caller, bool) {
	cookie, err := r.Cookie(sessionCookie)
	if err != nil {
		httpapi.WriteUnauthorized(writeError, w, "sign in, or send the admin token")
		return caller{}, false
	}
	person, err := a.sessions.Person(r.Context(), cookie.Value)
	switch {
	case errors.Is(err, signin.ErrNoSession):
		httpapi.WriteUnauthorized(writeError, w, "the session is over; sign in again")
		return caller{}, false
	case err != nil:
		writeInternalError(w, r, a.logger, "session check failed", err)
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
