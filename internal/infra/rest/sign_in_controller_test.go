package rest

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/switchyard-hq/go-service-kit/httpapi"

	"github.com/switchyard-hq/team-manager/internal/app/peopleadmin"
	"github.com/switchyard-hq/team-manager/internal/app/signin"
	"github.com/switchyard-hq/team-manager/internal/domain/people"
)

// Signing in, roles and people are covered end to end
// (cmd/team-manager/{sign_in,people}_test.go); these tests cover failures
// and settings the end-to-end service cannot show.

// fakeSignIn answers with err, or signs an admin in.
type fakeSignIn struct{ err error }

func (f *fakeSignIn) SignUp(context.Context, string, string) error         { return f.err }
func (f *fakeSignIn) ChoosePassword(context.Context, string, string) error { return f.err }

func (f *fakeSignIn) SignIn(context.Context, string, string) (signin.Session, error) {
	return signin.Session{Token: "session", ExpiresAt: time.Now().Add(time.Hour)}, f.err
}

func (f *fakeSignIn) Person(context.Context, string) (*people.Person, error) {
	if f.err != nil {
		return nil, f.err
	}
	return people.NewPerson(teamID, "sara@example.com", "admin", adminNow)
}

func (f *fakeSignIn) SignOut(context.Context, string) error { return f.err }

// fakePeople fails every use case with err.
type fakePeople struct{ err error }

func (f fakePeople) AddPerson(context.Context, string, string, string) (*people.Person, error) {
	return nil, f.err
}

func (f fakePeople) ChangeRole(context.Context, string, string, string) (*people.Person, error) {
	return nil, f.err
}

func (f fakePeople) CreatePasswordLink(context.Context, string, string) (peopleadmin.PasswordLink, error) {
	return peopleadmin.PasswordLink{}, f.err
}

func (f fakePeople) RemovePerson(context.Context, string, string) error { return f.err }
func (f fakePeople) People(context.Context) ([]*people.Person, error)   { return nil, f.err }

// browse sends a request with a session cookie.
func browse(t *testing.T, handler http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	request.Header.Set("Cookie", sessionCookie+"=session")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

func TestSignIn_CookiesAreSecureOnHTTPS(t *testing.T) {
	t.Parallel()
	for _, secure := range []bool{true, false} {
		handler := newTeamManagerHandler(t, handlerOptions{
			signIn: &fakeSignIn{}, signInOptions: SignInOptions{SecureCookies: secure},
		})
		cookies := browse(t, handler, http.MethodPost, "/admin/v1/sign-in", `{}`).Result().Cookies()
		assert.Len(t, cookies, 1)
		for _, cookie := range cookies {
			assert.True(t, cookie.HttpOnly)
			assert.Equal(t, secure, cookie.Secure)
			assert.Equal(t, http.SameSiteStrictMode, cookie.SameSite)
		}
	}
}

func TestSignIn_ErrorStatuses(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		err  error
		want int
		code string
	}{
		"bad email":        {people.ErrInvalidEmail, http.StatusBadRequest, codeInvalidRequest},
		"weak password":    {people.ErrWeakPassword, http.StatusBadRequest, codeInvalidRequest},
		"refused":          {signin.ErrRefused, http.StatusUnauthorized, codeWrongCredentials},
		"waiting":          {people.ErrWaiting, http.StatusForbidden, codeWaitingForAdmin},
		"no such link":     {signin.ErrNoSuchLink, http.StatusNotFound, httpapi.CodeNotFound},
		"expired link":     {people.ErrLinkExpired, http.StatusNotFound, httpapi.CodeNotFound},
		"too many waiting": {signin.ErrTooManyWaiting, http.StatusTooManyRequests, httpapi.CodeTooManyAttempts},
		"unexpected":       {errDatabaseDown, http.StatusInternalServerError, httpapi.CodeInternal},
	}
	for name, testCase := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			handler := newTeamManagerHandler(t, handlerOptions{signIn: &fakeSignIn{err: testCase.err}})
			for _, path := range []string{"/admin/v1/sign-up", "/admin/v1/sign-in", "/admin/v1/password"} {
				answer := browse(t, handler, http.MethodPost, path, `{}`)
				assert.Equal(t, testCase.want, answer.Code, path)
				assert.Contains(t, answer.Body.String(), `"code":"`+testCase.code+`"`, path)
				assert.NotContains(t, answer.Body.String(), errDatabaseDown.Error())
				assert.Empty(t, answer.Result().Cookies())
				assert.Equal(t, http.StatusBadRequest, browse(t, handler, http.MethodPost, path, `nope`).Code, path)
			}
		})
	}
}

func TestSession_FailuresAnswer500(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	handler := newTeamManagerHandler(t, handlerOptions{signIn: &fakeSignIn{err: errDatabaseDown}, logs: &logs})
	assert.Equal(t, http.StatusInternalServerError, browse(t, handler, http.MethodGet, "/admin/v1/me", "").Code)
	assert.Equal(t, http.StatusInternalServerError, browse(t, handler, http.MethodPost, "/admin/v1/sign-out", "").Code)
	check := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/internal/v1/session-check",
		strings.NewReader(`{"session":"session"}`))
	check.Header.Set("Authorization", "Bearer "+testServiceToken)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, check)
	assert.Equal(t, http.StatusInternalServerError, recorder.Code)
	assert.NotContains(t, recorder.Body.String(), errDatabaseDown.Error())
	assert.Contains(t, logs.String(), errDatabaseDown.Error())
}

func TestPeopleController_ErrorStatuses(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		err  error
		want int
	}{
		"bad email":  {people.ErrInvalidEmail, http.StatusBadRequest},
		"bad role":   {people.ErrInvalidRole, http.StatusBadRequest},
		"not found":  {peopleadmin.ErrPersonNotFound, http.StatusNotFound},
		"taken":      {peopleadmin.ErrEmailTaken, http.StatusConflict},
		"removed":    {people.ErrRemoved, http.StatusConflict},
		"unexpected": {errors.New("disk full"), http.StatusInternalServerError},
	}
	for name, testCase := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			handler := newTeamManagerHandler(t, handlerOptions{people: fakePeople{testCase.err}, signIn: &fakeSignIn{}})
			path := "/admin/v1/people"
			assert.Equal(t, testCase.want, browse(t, handler, http.MethodGet, path, "").Code)
			assert.Equal(t, testCase.want, browse(t, handler, http.MethodPost, path, `{}`).Code)
			assert.Equal(t, testCase.want, browse(t, handler, http.MethodPatch, path+"/"+teamID, `{}`).Code)
			assert.Equal(t, testCase.want, browse(t, handler, http.MethodPost, path+"/"+teamID+"/remove", "").Code)
			assert.Equal(t, testCase.want, browse(t, handler, http.MethodPost, path+"/"+teamID+"/password-link", "").Code)
			assert.Equal(t, http.StatusNotFound, browse(t, handler, http.MethodPost, path+"/nobody/remove", "").Code)
			assert.Equal(t, http.StatusNotFound,
				browse(t, handler, http.MethodPost, path+"/nobody/password-link", "").Code)
			assert.Equal(t, http.StatusNotFound, browse(t, handler, http.MethodPatch, path+"/nobody", `{}`).Code)
			assert.Equal(t, http.StatusBadRequest, browse(t, handler, http.MethodPost, path, `{"nope":1}`).Code)
			assert.Equal(t, http.StatusBadRequest, browse(t, handler, http.MethodPatch, path+"/"+teamID, `nope`).Code)
		})
	}
}
