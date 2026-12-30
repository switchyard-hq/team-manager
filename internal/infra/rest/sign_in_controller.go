package rest

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/switchyard-hq/team-manager/internal/app/signin"
	"github.com/switchyard-hq/team-manager/internal/domain/people"
)

const (
	// SignInCallbackPath is where the company login sends the browser back
	// to; it must be registered there, after the public URL.
	SignInCallbackPath = "/admin/v1/sign-in/callback"

	// sessionCookie holds a person's session. Every service that serves part
	// of the admin API reads it (contracts/http/team-manager-internal.v1.yaml).
	sessionCookie     = "switchyard_session"
	sessionCookiePath = "/admin/"
	// attemptCookie holds a sign-in under way, for as long as one may take.
	attemptCookie     = "switchyard_sign_in"
	attemptCookiePath = "/admin/v1/sign-in"
	attemptLifetime   = 10 * time.Minute
	// attemptParts is how many secrets an attempt has; a dot joins them.
	attemptParts = 3

	// consolePath is the console's page, on the same origin. After a sign-in
	// that failed, the sign_in parameter says why.
	consolePath    = "/console/"
	signInRefused  = consolePath + "?sign_in=refused"
	signInFailed   = consolePath + "?sign_in=failed"
	cacheControl   = "Cache-Control"
	neverCached    = "no-store"
	signInNotSetUp = "no company login is set up; use the admin token"
)

// signInService signs people in and out; signin.Service is one.
type signInService interface {
	sessionChecker

	Begin(ctx context.Context) (signin.Attempt, string, error)
	Complete(ctx context.Context, attempt signin.Attempt, state, code string) (signin.Session, error)
	End(ctx context.Context, token string) error
}

// SignInOptions shape the sign-in.
type SignInOptions struct {
	// CompanyLogin is whether a company login is set up.
	CompanyLogin bool
	// SecureCookies keeps the cookies off plain HTTP; off only when the
	// public URL is http, for a stack on one's own computer.
	SecureCookies bool
}

// SignInController signs people in to the console with their company
// account, and tells the other services who a session belongs to.
type SignInController struct {
	service       signInService
	signInOptions SignInOptions
	adminAuth     *AdminAuth
	serviceAuth   *ServiceAuth
	log           *slog.Logger
}

// NewSignInController returns the sign-in controller.
func NewSignInController(
	service signInService, options SignInOptions, adminAuth *AdminAuth, serviceAuth *ServiceAuth, log *slog.Logger,
) *SignInController {
	return &SignInController{
		service: service, signInOptions: options, adminAuth: adminAuth, serviceAuth: serviceAuth, log: log,
	}
}

// me answers GET /admin/v1/me.
//
//	@Summary	Who is signed in
//	@Tags		sign-in
//	@Produce	json
//	@Security	AdminToken
//	@Success	200	{object}	meResponse
//	@Failure	401	{object}	errorBody	"not signed in, or wrong admin token"
//	@Failure	429	{object}	errorBody	"too many failed logins from this IP"
//	@Router		/admin/v1/me [get]
func (c *SignInController) me(w http.ResponseWriter, r *http.Request) {
	who := callerOf(r.Context())
	answer := meResponse{Role: string(who.role())}
	if who.person != nil {
		answer.Email = who.person.Email()
	}
	w.Header().Set(cacheControl, neverCached)
	writeJSON(w, http.StatusOK, answer)
}

// options answers GET /admin/v1/sign-in/options.
//
//	@Summary	How one can sign in
//	@Tags		sign-in
//	@Produce	json
//	@Success	200	{object}	signInOptionsResponse
//	@Router		/admin/v1/sign-in/options [get]
func (c *SignInController) options(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, signInOptionsResponse{CompanyLogin: c.signInOptions.CompanyLogin})
}

// signIn answers GET /admin/v1/sign-in.
//
//	@Summary		Sign in with a company account
//	@Description	For browsers: goes to the company login, which comes back to /admin/v1/sign-in/callback.
//	@Tags			sign-in
//	@Success		302
//	@Failure		404	{object}	errorBody	"no company login is set up"
//	@Router			/admin/v1/sign-in [get]
func (c *SignInController) signIn(w http.ResponseWriter, r *http.Request) {
	if !c.signInOptions.CompanyLogin {
		writeError(w, http.StatusNotFound, codeNotFound, signInNotSetUp)
		return
	}
	attempt, signInURL, err := c.service.Begin(r.Context())
	if err != nil {
		c.log.ErrorContext(r.Context(), "sign-in failed", slog.Any("error", err))
		c.redirect(w, r, signInFailed)
		return
	}
	// Lax, not Strict: the browser comes back from the company's site.
	c.setCookie(w, &http.Cookie{ //nolint:gosec // setCookie sets HttpOnly and Secure
		Name: attemptCookie, Value: strings.Join([]string{attempt.State, attempt.Nonce, attempt.Verifier}, "."),
		Path: attemptCookiePath, MaxAge: int(attemptLifetime.Seconds()), SameSite: http.SameSiteLaxMode,
	})
	c.redirect(w, r, signInURL)
}

// callback answers GET /admin/v1/sign-in/callback.
//
//	@Summary		Finish signing in
//	@Description	The company login sends the browser here; it goes on to the console, signed in.
//	@Tags			sign-in
//	@Param			state	query	string	false	"ties the answer to the browser that asked"
//	@Param			code	query	string	false	"redeemed for who signed in"
//	@Success		302
//	@Failure		404	{object}	errorBody	"no company login is set up"
//	@Router			/admin/v1/sign-in/callback [get]
func (c *SignInController) callback(w http.ResponseWriter, r *http.Request) {
	if !c.signInOptions.CompanyLogin {
		writeError(w, http.StatusNotFound, codeNotFound, signInNotSetUp)
		return
	}
	attempt := attemptOf(r)
	c.setCookie(w, &http.Cookie{ //nolint:gosec // setCookie sets HttpOnly and Secure
		Name: attemptCookie, Path: attemptCookiePath, MaxAge: -1, SameSite: http.SameSiteLaxMode,
	})
	query := r.URL.Query()
	session, err := c.service.Complete(r.Context(), attempt, query.Get("state"), query.Get("code"))
	switch {
	case errors.Is(err, signin.ErrRefused):
		c.log.WarnContext(r.Context(), "sign-in refused", slog.Any("error", err))
		c.redirect(w, r, signInRefused)
	case err != nil:
		c.log.ErrorContext(r.Context(), "sign-in failed", slog.Any("error", err))
		c.redirect(w, r, signInFailed)
	default:
		c.setCookie(w, &http.Cookie{ //nolint:gosec // setCookie sets HttpOnly and Secure
			Name: sessionCookie, Value: session.Token, Path: sessionCookiePath,
			Expires: session.ExpiresAt, SameSite: http.SameSiteStrictMode,
		})
		c.redirect(w, r, consolePath)
	}
}

// signOut answers POST /admin/v1/sign-out.
//
//	@Summary	End the session
//	@Tags		sign-in
//	@Success	204
//	@Failure	403	{object}	errorBody	"sent by another site"
//	@Router		/admin/v1/sign-out [post]
func (c *SignInController) signOut(w http.ResponseWriter, r *http.Request) {
	if err := c.adminAuth.crossSite.Check(r); err != nil {
		writeError(w, http.StatusForbidden, codeForbidden, "requests from another site are refused")
		return
	}
	if cookie, err := r.Cookie(sessionCookie); err == nil {
		if err := c.service.End(r.Context(), cookie.Value); err != nil {
			c.log.ErrorContext(r.Context(), "sign-out failed", slog.Any("error", err))
			writeError(w, http.StatusInternalServerError, codeInternal, "internal error")
			return
		}
	}
	c.setCookie(w, &http.Cookie{ //nolint:gosec // setCookie sets HttpOnly and Secure
		Name: sessionCookie, Path: sessionCookiePath, MaxAge: -1, SameSite: http.SameSiteStrictMode,
	})
	w.WriteHeader(http.StatusNoContent)
}

// checkSession answers POST /internal/v1/session-check.
//
//	@Summary		Who a console session belongs to (internal)
//	@Description	For other Switchyard services only: the edge never routes /internal/.
//	@Tags			internal
//	@Accept			json
//	@Produce		json
//	@Security		ServiceToken
//	@Param			request	body		sessionCheckRequest	true	"the session"
//	@Success		200		{object}	checkedSessionResponse
//	@Failure		400		{object}	errorBody	"not a session check"
//	@Failure		401		{object}	errorBody	"missing or wrong service token"
//	@Router			/internal/v1/session-check [post]
func (c *SignInController) checkSession(w http.ResponseWriter, r *http.Request) {
	var body sessionCheckRequest
	if !decodeAdminBody(w, r, &body) {
		return
	}
	person, err := c.service.Person(r.Context(), body.Session)
	if err != nil && !errors.Is(err, signin.ErrNoSession) {
		c.log.ErrorContext(r.Context(), "session check failed", slog.Any("error", err))
		writeError(w, http.StatusInternalServerError, codeInternal, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, checkedSessionResponse{Person: toCheckedPerson(person)})
}

func toCheckedPerson(person *people.Person) *checkedPerson {
	if person == nil {
		return nil
	}
	return &checkedPerson{ID: person.ID(), Email: person.Email(), Role: string(person.Role())}
}

// attemptOf reads the sign-in this browser has under way; zero if none.
func attemptOf(r *http.Request) signin.Attempt {
	cookie, err := r.Cookie(attemptCookie)
	if err != nil {
		return signin.Attempt{}
	}
	parts := strings.Split(cookie.Value, ".")
	if len(parts) != attemptParts {
		return signin.Attempt{}
	}
	return signin.Attempt{State: parts[0], Nonce: parts[1], Verifier: parts[2]}
}

// setCookie sets cookie out of scripts' reach.
func (c *SignInController) setCookie(w http.ResponseWriter, cookie *http.Cookie) { //nolint:gosec // SameSite is set
	cookie.HttpOnly = true
	cookie.Secure = c.signInOptions.SecureCookies
	http.SetCookie(w, cookie)
}

// redirect sends the browser on; the answer may set cookies, so no cache
// may keep it.
func (*SignInController) redirect(w http.ResponseWriter, r *http.Request, location string) {
	w.Header().Set(cacheControl, neverCached)
	http.Redirect(w, r, location, http.StatusFound)
}
