package rest

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/switchyard-hq/team-manager/internal/app/signin"
	"github.com/switchyard-hq/team-manager/internal/domain/people"
)

const (
	// sessionCookie holds a person's session. Every service that serves part
	// of the admin API reads it (contracts/http/team-manager-internal.v1.yaml).
	sessionCookie     = "switchyard_session"
	sessionCookiePath = "/admin/"

	cacheControl = "Cache-Control"
	neverCached  = "no-store"

	signInRefused = "wrong email or password; after 10 wrong passwords an account is locked for 15 minutes"
)

// signInService signs people up, in and out; signin.Service is one.
type signInService interface {
	sessionChecker

	SignUp(ctx context.Context, email, password string) error
	SignIn(ctx context.Context, email, password string) (signin.Session, error)
	ChoosePassword(ctx context.Context, linkSecret, password string) error
	End(ctx context.Context, token string) error
}

// SignInOptions shape the sign-in.
type SignInOptions struct {
	// SecureCookies keeps the cookies off plain HTTP; off only when the
	// public URL is http, for a stack on one's own computer.
	SecureCookies bool
}

// SignInController signs people up for the console and in to it, and tells
// the other services who a session belongs to.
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

// signUp answers POST /admin/v1/sign-up.
//
//	@Summary		Ask for access to the console
//	@Description	An admin has to let the person in before they can sign in. The answer is the same for an
//	@Description	address that is already known, for which nothing changes.
//	@Tags			sign-in
//	@Accept			json
//	@Param			request	body	credentialsRequest	true	"the email and a new password"
//	@Success		202
//	@Failure		400	{object}	errorBody	"invalid email or weak password"
//	@Failure		403	{object}	errorBody	"sent by another site"
//	@Failure		429	{object}	errorBody	"too many people are waiting for an admin"
//	@Router			/admin/v1/sign-up [post]
func (c *SignInController) signUp(w http.ResponseWriter, r *http.Request) {
	var body credentialsRequest
	if !c.fromThisSite(w, r) || !decodeAdminBody(w, r, &body) {
		return
	}
	if err := c.service.SignUp(r.Context(), body.Email, body.Password); err != nil {
		c.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

// signIn answers POST /admin/v1/sign-in.
//
//	@Summary		Sign in with an email and password
//	@Description	Sets the session cookie, which every service behind /admin/ accepts.
//	@Tags			sign-in
//	@Accept			json
//	@Param			request	body	credentialsRequest	true	"the email and password"
//	@Success		204
//	@Failure		400	{object}	errorBody	"not a sign-in"
//	@Failure		401	{object}	errorBody	"wrong_credentials: wrong email or password, or locked out"
//	@Failure		403	{object}	errorBody	"waiting_for_admin: no admin has let them in; or sent by another site"
//	@Router			/admin/v1/sign-in [post]
func (c *SignInController) signIn(w http.ResponseWriter, r *http.Request) {
	var body credentialsRequest
	if !c.fromThisSite(w, r) || !decodeAdminBody(w, r, &body) {
		return
	}
	session, err := c.service.SignIn(r.Context(), body.Email, body.Password)
	if err != nil {
		c.writeError(w, r, err)
		return
	}
	c.setCookie(w, &http.Cookie{ //nolint:gosec // setCookie sets HttpOnly and Secure
		Name: sessionCookie, Value: session.Token, Path: sessionCookiePath,
		Expires: session.ExpiresAt, SameSite: http.SameSiteStrictMode,
	})
	w.Header().Set(cacheControl, neverCached)
	w.WriteHeader(http.StatusNoContent)
}

// choosePassword answers POST /admin/v1/password.
//
//	@Summary		Choose a password with a link from an admin
//	@Description	The link works once. Every session of the person ends.
//	@Tags			sign-in
//	@Accept			json
//	@Param			request	body	choosePasswordRequest	true	"the link's secret and the new password"
//	@Success		204
//	@Failure		400	{object}	errorBody	"weak password"
//	@Failure		403	{object}	errorBody	"sent by another site"
//	@Failure		404	{object}	errorBody	"the link was used, replaced or has expired"
//	@Router			/admin/v1/password [post]
func (c *SignInController) choosePassword(w http.ResponseWriter, r *http.Request) {
	var body choosePasswordRequest
	if !c.fromThisSite(w, r) || !decodeAdminBody(w, r, &body) {
		return
	}
	if err := c.service.ChoosePassword(r.Context(), body.Secret, body.Password); err != nil {
		c.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// signOut answers POST /admin/v1/sign-out.
//
//	@Summary	End the session
//	@Tags		sign-in
//	@Success	204
//	@Failure	403	{object}	errorBody	"sent by another site"
//	@Router		/admin/v1/sign-out [post]
func (c *SignInController) signOut(w http.ResponseWriter, r *http.Request) {
	if !c.fromThisSite(w, r) {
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

// fromThisSite reports whether this site sent the request; if another did,
// it has answered it.
func (c *SignInController) fromThisSite(w http.ResponseWriter, r *http.Request) bool {
	if err := c.adminAuth.crossSite.Check(r); err != nil {
		writeError(w, http.StatusForbidden, codeForbidden, "requests from another site are refused")
		return false
	}
	return true
}

// writeError maps a use-case error to its status; unknown errors are logged
// and answered 500 without detail.
func (c *SignInController) writeError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, people.ErrInvalidEmail), errors.Is(err, people.ErrWeakPassword):
		writeError(w, http.StatusBadRequest, codeInvalidRequest, err.Error())
	case errors.Is(err, signin.ErrRefused):
		c.log.WarnContext(r.Context(), "sign-in refused", slog.Any("error", err))
		writeError(w, http.StatusUnauthorized, codeWrongCredentials, signInRefused)
	case errors.Is(err, people.ErrWaiting):
		writeError(w, http.StatusForbidden, codeWaitingForAdmin, "an admin has to let you in first")
	case errors.Is(err, signin.ErrNoSuchLink), errors.Is(err, people.ErrLinkExpired):
		writeError(w, http.StatusNotFound, codeNotFound, "this link was used or has expired; ask an admin for a new one")
	case errors.Is(err, signin.ErrTooManyWaiting):
		writeError(w, http.StatusTooManyRequests, codeTooManyAttempts, signin.ErrTooManyWaiting.Error())
	default:
		c.log.ErrorContext(r.Context(), "sign-in request failed", slog.Any("error", err))
		writeError(w, http.StatusInternalServerError, codeInternal, "internal error")
	}
}

// setCookie sets cookie out of scripts' reach.
func (c *SignInController) setCookie(w http.ResponseWriter, cookie *http.Cookie) { //nolint:gosec // SameSite is set
	cookie.HttpOnly = true
	cookie.Secure = c.signInOptions.SecureCookies
	http.SetCookie(w, cookie)
}
