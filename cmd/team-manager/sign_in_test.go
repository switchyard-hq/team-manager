//go:build e2e

package main_test

import (
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// goodPassword is every test person's, unless a test says otherwise.
const goodPassword = "four words in a row"

// browser is a person's browser: it keeps cookies.
type browser struct {
	client *http.Client
}

func newBrowser(t *testing.T) *browser {
	t.Helper()
	jar, err := cookiejar.New(nil)
	require.NoError(t, err)
	return &browser{client: &http.Client{Jar: jar, Timeout: requestTimeout}}
}

// open sends a request as a page on site does; site is its Sec-Fetch-Site.
func (b *browser) open(t *testing.T, method, path, body, site string) reply {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), method, serviceURL+path, strings.NewReader(body))
	require.NoError(t, err)
	request.Header.Set("Sec-Fetch-Site", site)
	response, err := b.client.Do(request)
	require.NoError(t, err)
	defer func() { _ = response.Body.Close() }()
	data, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	return reply{code: response.StatusCode, body: string(data)}
}

// console calls the admin API as the console's page does.
func (b *browser) console(t *testing.T, method, path, body string) reply {
	t.Helper()
	return b.open(t, method, path, body, "same-origin")
}

// signUp asks for access.
func (b *browser) signUp(t *testing.T, email, password string) reply {
	t.Helper()
	return b.console(t, http.MethodPost, "/admin/v1/sign-up", `{"email":"`+email+`","password":"`+password+`"}`)
}

// signIn signs in, or is refused.
func (b *browser) signIn(t *testing.T, email, password string) reply {
	t.Helper()
	return b.console(t, http.MethodPost, "/admin/v1/sign-in", `{"email":"`+email+`","password":"`+password+`"}`)
}

// choosePassword uses a password link.
func (b *browser) choosePassword(t *testing.T, secret, password string) reply {
	t.Helper()
	return b.console(t, http.MethodPost, "/admin/v1/password", `{"secret":"`+secret+`","password":"`+password+`"}`)
}

// session is the value of the browser's session cookie.
func (b *browser) session(t *testing.T) string {
	t.Helper()
	address, err := url.Parse(serviceURL + "/admin/")
	require.NoError(t, err)
	for _, cookie := range b.client.Jar.Cookies(address) {
		if cookie.Name == "switchyard_session" {
			return cookie.Value
		}
	}
	return ""
}

// personID finds who has access, or waits for it, by email.
func personID(t *testing.T, email string) string {
	t.Helper()
	var id string
	require.NoError(t, openDatabase(t).QueryRow(t.Context(),
		"SELECT id FROM people WHERE email = $1 AND removed_at IS NULL", email).Scan(&id))
	return id
}

// signedUp returns the ID and email of a new person who waits for an admin.
func signedUp(t *testing.T) (id, email string) {
	t.Helper()
	email = uniqueSlug(t) + "@example.com"
	asked := newBrowser(t).signUp(t, email, goodPassword)
	require.Equal(t, http.StatusAccepted, asked.code, asked.body)
	return personID(t, email), email
}

// letIn gives a person a role, as an admin does.
func letIn(t *testing.T, id, role string) {
	t.Helper()
	accepted := admin(t, http.MethodPatch, "/admin/v1/people/"+id, `{"role":"`+role+`"}`)
	require.Equal(t, http.StatusOK, accepted.code, accepted.body)
}

// signedIn returns the browser of a new person with role who has signed in.
func signedIn(t *testing.T, role string) (person *browser, id, email string) {
	t.Helper()
	id, email = signedUp(t)
	letIn(t, id, role)
	person = newBrowser(t)
	answer := person.signIn(t, email, goodPassword)
	require.Equal(t, http.StatusNoContent, answer.code, answer.body)
	return person, id, email
}

// passwordLink makes a password link for a person and returns its secret.
func passwordLink(t *testing.T, id string) string {
	t.Helper()
	made := admin(t, http.MethodPost, "/admin/v1/people/"+id+"/password-link", "")
	require.Equal(t, http.StatusCreated, made.code, made.body)
	secret, _ := made.decoded(t)["secret"].(string)
	require.NotEmpty(t, secret)
	return secret
}

// auditOf lists "action: detail" for what actor did, oldest first.
func auditOf(t *testing.T, pool *pgxpool.Pool, actor string) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(),
		"SELECT action || coalesce(': ' || detail, '') FROM audit_events WHERE actor = $1 ORDER BY id", actor)
	require.NoError(t, err)
	defer rows.Close()
	var actions []string
	for rows.Next() {
		var action string
		require.NoError(t, rows.Scan(&action))
		actions = append(actions, action)
	}
	require.NoError(t, rows.Err())
	return actions
}

// TestSignUp_WaitsUntilAnAdminLetsThemIn: signing up alone opens nothing.
// An admin sees who is waiting and gives them a role; then they sign in.
func TestSignUp_WaitsUntilAnAdminLetsThemIn(t *testing.T) {
	t.Parallel()
	pool := openDatabase(t)
	id, email := signedUp(t)
	omar := newBrowser(t)
	waiting := omar.signIn(t, email, goodPassword)
	assert.Equal(t, http.StatusForbidden, waiting.code)
	assert.Contains(t, waiting.body, `"code":"waiting_for_admin"`)
	assert.Empty(t, omar.session(t))
	assert.Contains(t, admin(t, http.MethodGet, "/admin/v1/people", "").body, `"email":"`+email+`","status":"waiting"`)

	letIn(t, id, "member")
	require.Equal(t, http.StatusNoContent, omar.signIn(t, strings.ToUpper(email), goodPassword).code)
	assert.JSONEq(t, `{"email":"`+email+`","role":"member"}`, omar.console(t, http.MethodGet, "/admin/v1/me", "").body)
	assert.Equal(t, []string{
		"person.signed_up", "person.sign_in_refused: waiting for an admin to let them in", "person.signed_in: member",
	}, auditOf(t, pool, email))

	var stored string
	require.NoError(t, pool.QueryRow(t.Context(), "SELECT password_hash FROM people WHERE id = $1", id).Scan(&stored))
	assert.True(t, strings.HasPrefix(stored, "$argon2id$"), "a password is stored only as its hash")
}

// TestSignUp_DoesNotSayWhoHasAnAccount: signing up again, even with another
// password, gets the same answer and changes nothing.
func TestSignUp_DoesNotSayWhoHasAnAccount(t *testing.T) {
	t.Parallel()
	_, _, email := signedIn(t, "admin")
	stranger := newBrowser(t)
	assert.Equal(t, reply{code: http.StatusAccepted}, stranger.signUp(t, email, "a password of my own"))
	wrong := stranger.signIn(t, email, "a password of my own")
	unknown := stranger.signIn(t, uniqueSlug(t)+"@example.com", "a password of my own")
	assert.Equal(t, http.StatusUnauthorized, wrong.code)
	assert.Contains(t, wrong.body, `"code":"wrong_credentials"`)
	assert.Equal(t, unknown, wrong)
	assert.Empty(t, stranger.session(t))
}

func TestSignUp_RefusesBadRequests(t *testing.T) {
	t.Parallel()
	visitor := newBrowser(t)
	both := visitor.signUp(t, "sara", "short")
	assert.Equal(t, http.StatusBadRequest, both.code)
	assert.Contains(t, both.body, "email: must be an email address")
	assert.Contains(t, both.body, "password: must have 12 to 128 characters")
}

// TestSignIn_AuditLogNamesThePerson: an admin signs in and works in the
// console; the audit log says who did it, and signing out ends the session
// for good.
func TestSignIn_AuditLogNamesThePerson(t *testing.T) {
	t.Parallel()
	pool := openDatabase(t)
	sara, _, email := signedIn(t, "admin")
	created := sara.console(t, http.MethodPost, "/admin/v1/teams",
		`{"slug":"`+uniqueSlug(t)+`","name":"Search","rps":5,"burst":5}`)
	require.Equal(t, http.StatusCreated, created.code, created.body)
	assert.Equal(t, []string{"person.signed_up", "person.signed_in: admin", "team.created"}, auditOf(t, pool, email))

	session := sara.session(t)
	require.NotEmpty(t, session)
	var stored int
	require.NoError(t, pool.QueryRow(t.Context(),
		"SELECT count(*) FROM sessions WHERE token_hash = $1", session).Scan(&stored))
	assert.Zero(t, stored, "a session is stored only as its hash")

	require.Equal(t, http.StatusNoContent, sara.console(t, http.MethodPost, "/admin/v1/sign-out", "").code)
	assert.Empty(t, sara.session(t))
	assert.JSONEq(t, `{"person":null}`, checkSession(t, session).body, "a kept copy no longer works")
	assert.Equal(t, http.StatusUnauthorized, sara.console(t, http.MethodGet, "/admin/v1/me", "").code)
}

// TestSignIn_LocksAfterTenWrongPasswords: then even the right password is
// refused, with the same answer; who is signed in stays so, and a password
// link opens the account again.
func TestSignIn_LocksAfterTenWrongPasswords(t *testing.T) {
	t.Parallel()
	sara, id, email := signedIn(t, "member")
	guesser := newBrowser(t)
	var wrong reply
	for range 10 {
		wrong = guesser.signIn(t, email, "not the password")
		require.Equal(t, http.StatusUnauthorized, wrong.code)
	}
	assert.Equal(t, wrong, guesser.signIn(t, email, goodPassword))
	assert.Equal(t, http.StatusOK, sara.console(t, http.MethodGet, "/admin/v1/me", "").code)

	require.Equal(t, http.StatusNoContent, guesser.choosePassword(t, passwordLink(t, id), "another good one").code)
	assert.Equal(t, http.StatusNoContent, sara.signIn(t, email, "another good one").code)
}

// TestPasswordLink_ReplacesAForgottenPassword: the link works once, ends
// the person's sessions and leaves only the new password working.
func TestPasswordLink_ReplacesAForgottenPassword(t *testing.T) {
	t.Parallel()
	pool := openDatabase(t)
	sara, id, email := signedIn(t, "member")
	replaced, secret := passwordLink(t, id), passwordLink(t, id)
	visitor := newBrowser(t)
	assert.Equal(t, http.StatusNotFound, visitor.choosePassword(t, replaced, "another good one").code)
	assert.Equal(t, http.StatusBadRequest, visitor.choosePassword(t, secret, "short").code)
	name, _, _ := strings.Cut(email, "@")
	assert.Equal(t, http.StatusBadRequest, visitor.choosePassword(t, secret, name+" 2026").code)
	require.Equal(t, http.StatusNoContent, visitor.choosePassword(t, secret, "another good one").code)
	assert.Equal(t, http.StatusNotFound, visitor.choosePassword(t, secret, "a third good one").code)

	assert.Equal(t, http.StatusUnauthorized, sara.console(t, http.MethodGet, "/admin/v1/me", "").code)
	assert.Equal(t, http.StatusUnauthorized, sara.signIn(t, email, goodPassword).code)
	assert.Equal(t, http.StatusNoContent, sara.signIn(t, email, "another good one").code)
	assert.Contains(t, auditOf(t, pool, email), "person.password_chosen: member")

	late := passwordLink(t, id)
	_, err := pool.Exec(t.Context(), "UPDATE people SET password_link_expires_at = $2 WHERE id = $1",
		id, time.Now().Add(-time.Second))
	require.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, visitor.choosePassword(t, late, "a third good one").code)
}

// TestSignIn_RefusesRequestsFromAnotherSite: the browser sends the cookie by
// itself, so a page elsewhere must not be able to use it, nor sign a victim
// in to the attacker's account.
func TestSignIn_RefusesRequestsFromAnotherSite(t *testing.T) {
	t.Parallel()
	sara, _, _ := signedIn(t, "admin")
	for _, path := range []string{"teams", "sign-up", "sign-in", "password", "sign-out"} {
		assert.Equal(t, http.StatusForbidden,
			sara.open(t, http.MethodPost, "/admin/v1/"+path, `{}`, "cross-site").code, path)
	}
	assert.Equal(t, http.StatusOK, sara.console(t, http.MethodGet, "/admin/v1/me", "").code)
}

// TestSignIn_SessionEndsByItself: a session past its lifetime is refused,
// and cleared at the next sign-in.
func TestSignIn_SessionEndsByItself(t *testing.T) {
	t.Parallel()
	pool := openDatabase(t)
	sara, id, email := signedIn(t, "admin")
	_, err := pool.Exec(t.Context(), "UPDATE sessions SET expires_at = $2 WHERE person_id = $1",
		id, time.Now().Add(-time.Second))
	require.NoError(t, err)
	assert.Equal(t, http.StatusUnauthorized, sara.console(t, http.MethodGet, "/admin/v1/me", "").code)

	require.Equal(t, http.StatusNoContent, sara.signIn(t, email, goodPassword).code)
	var left int
	require.NoError(t, pool.QueryRow(t.Context(), "SELECT count(*) FROM sessions WHERE person_id = $1", id).Scan(&left))
	assert.Equal(t, 1, left)
}

// checkSession asks who a session belongs to, as the other services do.
func checkSession(t *testing.T, session string) reply {
	t.Helper()
	return send(t, testServiceToken, http.MethodPost, serviceURL+"/internal/v1/session-check",
		`{"session":"`+session+`"}`)
}

// TestSessionCheck_ResponseMatchesTheContract: each answer is what
// resources/contracts/http/team-manager-internal.v1.yaml promises.
func TestSessionCheck_ResponseMatchesTheContract(t *testing.T) {
	t.Parallel()
	omar, id, email := signedIn(t, "approver")
	found := checkSession(t, omar.session(t))
	assert.JSONEq(t, `{"person":{"id":"`+id+`","email":"`+email+`","role":"approver"}}`, found.body)
	address := serviceURL + "/internal/v1/session-check"
	notACheck := send(t, testServiceToken, http.MethodPost, address, `[]`)
	tests := map[string]struct {
		answer reply
		schema string
		status int
	}{
		"signed in":        {found, "CheckedSession", http.StatusOK},
		"unknown session":  {checkSession(t, "unknown"), "CheckedSession", http.StatusOK},
		"empty session":    {checkSession(t, ""), "CheckedSession", http.StatusOK},
		"not a check":      {notACheck, "ErrorResponse", http.StatusBadRequest},
		"no service token": {send(t, "", http.MethodPost, address, `{}`), "ErrorResponse", http.StatusUnauthorized},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.status, tc.answer.code, tc.answer.body)
			body, err := jsonschema.UnmarshalJSON(strings.NewReader(tc.answer.body))
			require.NoError(t, err)
			assert.NoError(t, contractSchema(t, tc.schema).Validate(body), tc.answer.body)
		})
	}
}
