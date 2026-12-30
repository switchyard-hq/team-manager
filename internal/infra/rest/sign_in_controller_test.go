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

	"github.com/switchyard-hq/team-manager/internal/app/peopleadmin"
	"github.com/switchyard-hq/team-manager/internal/app/signin"
	"github.com/switchyard-hq/team-manager/internal/domain/people"
)

// Signing in, roles and people are covered end to end
// (cmd/team-manager/{sign_in,people}_test.go); these tests cover failures
// and settings the end-to-end service cannot show.

// fakeSignIn answers with err, or signs an admin in.
type fakeSignIn struct{ err error }

func (f *fakeSignIn) Begin(context.Context) (signin.Attempt, string, error) {
	return signin.Attempt{State: "s", Nonce: "n", Verifier: "v"}, "https://login.example.com/authorize", f.err
}

func (f *fakeSignIn) Complete(context.Context, signin.Attempt, string, string) (signin.Session, error) {
	return signin.Session{Token: "session", ExpiresAt: time.Now().Add(time.Hour)}, f.err
}

func (f *fakeSignIn) Person(context.Context, string) (*people.Person, error) {
	if f.err != nil {
		return nil, f.err
	}
	return people.NewPerson(teamID, "sara@example.com", "admin", adminNow)
}

func (f *fakeSignIn) End(context.Context, string) error { return f.err }

// fakePeople fails every use case with err.
type fakePeople struct{ err error }

func (f fakePeople) AddPerson(context.Context, string, string, string) (*people.Person, error) {
	return nil, f.err
}

func (f fakePeople) ChangeRole(context.Context, string, string, string) (*people.Person, error) {
	return nil, f.err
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
			signIn: &fakeSignIn{}, signInOptions: SignInOptions{CompanyLogin: true, SecureCookies: secure},
		})
		for _, path := range []string{"/admin/v1/sign-in", SignInCallbackPath} {
			cookies := call(t, handler, "", http.MethodGet, path).Result().Cookies()
			assert.NotEmpty(t, cookies)
			for _, cookie := range cookies {
				assert.True(t, cookie.HttpOnly, cookie.Name)
				assert.Equal(t, secure, cookie.Secure, cookie.Name)
			}
		}
	}
}

func TestSignIn_OffWithoutACompanyLogin(t *testing.T) {
	t.Parallel()
	handler := newTeamManagerHandler(t, handlerOptions{signIn: &fakeSignIn{}})
	options := call(t, handler, "", http.MethodGet, "/admin/v1/sign-in/options")
	assert.JSONEq(t, `{"company_login":false}`, options.Body.String())
	for _, path := range []string{"/admin/v1/sign-in", SignInCallbackPath} {
		assert.Equal(t, http.StatusNotFound, call(t, handler, "", http.MethodGet, path).Code, path)
	}
}

func TestSignIn_FailuresGoBackToTheConsoleOrAnswer500(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	handler := newTeamManagerHandler(t, handlerOptions{
		signIn: &fakeSignIn{err: errDatabaseDown}, signInOptions: SignInOptions{CompanyLogin: true}, logs: &logs,
	})
	for _, path := range []string{"/admin/v1/sign-in", SignInCallbackPath} {
		answer := call(t, handler, "", http.MethodGet, path)
		assert.Equal(t, http.StatusFound, answer.Code, path)
		assert.Equal(t, signInFailed, answer.Header().Get("Location"), path)
	}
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
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			handler := newTeamManagerHandler(t, handlerOptions{people: fakePeople{tc.err}, signIn: &fakeSignIn{}})
			path := "/admin/v1/people"
			assert.Equal(t, tc.want, browse(t, handler, http.MethodGet, path, "").Code)
			assert.Equal(t, tc.want, browse(t, handler, http.MethodPost, path, `{}`).Code)
			assert.Equal(t, tc.want, browse(t, handler, http.MethodPatch, path+"/"+teamID, `{}`).Code)
			assert.Equal(t, tc.want, browse(t, handler, http.MethodPost, path+"/"+teamID+"/remove", "").Code)
			assert.Equal(t, http.StatusNotFound, browse(t, handler, http.MethodPost, path+"/nobody/remove", "").Code)
			assert.Equal(t, http.StatusNotFound, browse(t, handler, http.MethodPatch, path+"/nobody", `{}`).Code)
			assert.Equal(t, http.StatusBadRequest, browse(t, handler, http.MethodPost, path, `{"nope":1}`).Code)
			assert.Equal(t, http.StatusBadRequest, browse(t, handler, http.MethodPatch, path+"/"+teamID, `nope`).Code)
		})
	}
}
