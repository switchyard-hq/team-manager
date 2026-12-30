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

	"github.com/switchyard-hq/team-manager/internal/mock/companylogin"
)

// browser is a person's browser: it keeps cookies, and stops at redirects
// so a test can follow them one by one.
type browser struct {
	client *http.Client
}

func newBrowser(t *testing.T) *browser {
	t.Helper()
	jar, err := cookiejar.New(nil)
	require.NoError(t, err)
	return &browser{client: &http.Client{
		Jar: jar, Timeout: requestTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// open sends a request as the console does; site is its Sec-Fetch-Site.
func (b *browser) open(t *testing.T, method, address, body, site string) (reply, http.Header) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), method, address, strings.NewReader(body))
	require.NoError(t, err)
	if site != "" {
		request.Header.Set("Sec-Fetch-Site", site)
	}
	response, err := b.client.Do(request)
	require.NoError(t, err)
	defer func() { _ = response.Body.Close() }()
	data, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	return reply{code: response.StatusCode, body: string(data)}, response.Header
}

// console calls the admin API as the console's page does.
func (b *browser) console(t *testing.T, method, path, body string) reply {
	t.Helper()
	answer, _ := b.open(t, method, serviceURL+path, body, "same-origin")
	return answer
}

// atCompanyLogin starts a sign-in, signs in at the company login with email
// and returns where that sends the browser back to.
func (b *browser) atCompanyLogin(t *testing.T, email string) string {
	t.Helper()
	started, headers := b.open(t, http.MethodGet, serviceURL+"/admin/v1/sign-in", "", "same-origin")
	require.Equal(t, http.StatusFound, started.code, started.body)
	companyLogin := headers.Get("Location")
	require.True(t, strings.HasPrefix(companyLogin, companyLoginURL+"/authorize?"), companyLogin)
	accepted, headers := b.open(t, http.MethodGet, companyLogin+"&login_hint="+url.QueryEscape(email), "", "")
	require.Equal(t, http.StatusFound, accepted.code, accepted.body)
	return headers.Get("Location")
}

// signIn signs in with email and returns the page the browser ends up at.
func (b *browser) signIn(t *testing.T, email string) string {
	t.Helper()
	done, headers := b.open(t, http.MethodGet, b.atCompanyLogin(t, email), "", "cross-site")
	require.Equal(t, http.StatusFound, done.code, done.body)
	return headers.Get("Location")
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

// addPerson lets a new person sign in and returns their ID and email.
func addPerson(t *testing.T, role string) (id, email string) {
	t.Helper()
	email = uniqueSlug(t) + "@example.com"
	added := admin(t, http.MethodPost, "/admin/v1/people", `{"email":"`+email+`","role":"`+role+`"}`)
	require.Equal(t, http.StatusCreated, added.code, added.body)
	id, _ = added.decoded(t)["id"].(string)
	return id, email
}

// signedIn returns the browser of a new person with role who has signed in.
func signedIn(t *testing.T, role string) (person *browser, id, email string) {
	t.Helper()
	id, email = addPerson(t, role)
	person = newBrowser(t)
	require.Equal(t, "/console/", person.signIn(t, email))
	return person, id, email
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

// TestSignIn_AuditLogNamesThePerson: an admin signs in with their company
// account and works in the console; the audit log says who did it, and
// signing out ends the session for good.
func TestSignIn_AuditLogNamesThePerson(t *testing.T) {
	t.Parallel()
	pool := openDatabase(t)
	sara, _, email := signedIn(t, "admin")
	assert.JSONEq(t, `{"email":"`+email+`","role":"admin"}`, sara.console(t, http.MethodGet, "/admin/v1/me", "").body)

	created := sara.console(t, http.MethodPost, "/admin/v1/teams",
		`{"slug":"`+uniqueSlug(t)+`","name":"Search","rps":5,"burst":5}`)
	require.Equal(t, http.StatusCreated, created.code, created.body)
	assert.Equal(t, []string{"person.signed_in: admin", "team.created"}, auditOf(t, pool, email))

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

// TestSignIn_RefusesWhoMayNotSignIn: people nobody added, and addresses the
// company login has not verified, get no session, and the audit log says why.
func TestSignIn_RefusesWhoMayNotSignIn(t *testing.T) {
	t.Parallel()
	pool := openDatabase(t)
	unverified := uniqueSlug(t) + "@" + companylogin.UnverifiedDomain
	require.Equal(t, http.StatusCreated,
		admin(t, http.MethodPost, "/admin/v1/people", `{"email":"`+unverified+`","role":"admin"}`).code)
	for email, reason := range map[string]string{
		uniqueSlug(t) + "@example.com": "no admin has added this person",
		unverified:                     "the company login has not verified this email address",
	} {
		visitor := newBrowser(t)
		assert.Equal(t, "/console/?sign_in=refused", visitor.signIn(t, email))
		assert.Empty(t, visitor.session(t))
		assert.Equal(t, []string{"person.sign_in_refused: " + reason}, auditOf(t, pool, email))
	}
}

// TestSignIn_RefusesAnAnswerThisBrowserDidNotAskFor: a link that would sign
// a victim in to the attacker's account does nothing, and a sign-in's
// answer works once.
func TestSignIn_RefusesAnAnswerThisBrowserDidNotAskFor(t *testing.T) {
	t.Parallel()
	_, email := addPerson(t, "admin")
	attacker, victim := newBrowser(t), newBrowser(t)
	link := attacker.atCompanyLogin(t, email)
	victim.atCompanyLogin(t, email) // the victim has a sign-in of their own under way
	callback := serviceURL + "/admin/v1/sign-in/callback"
	for _, address := range []string{link, callback, callback + "?error=access_denied"} {
		_, headers := victim.open(t, http.MethodGet, address, "", "cross-site")
		assert.Equal(t, "/console/?sign_in=failed", headers.Get("Location"))
		assert.Empty(t, victim.session(t))
	}

	_, headers := attacker.open(t, http.MethodGet, link, "", "cross-site")
	require.Equal(t, "/console/", headers.Get("Location"))
	_, headers = attacker.open(t, http.MethodGet, link, "", "cross-site")
	assert.Equal(t, "/console/?sign_in=failed", headers.Get("Location"), "the same answer again")
}

// TestSignIn_RefusesChangesFromAnotherSite: the browser sends the cookie by
// itself, so a page elsewhere must not be able to use it.
func TestSignIn_RefusesChangesFromAnotherSite(t *testing.T) {
	t.Parallel()
	sara, _, _ := signedIn(t, "admin")
	for _, path := range []string{"/admin/v1/teams", "/admin/v1/sign-out"} {
		answer, _ := sara.open(t, http.MethodPost, serviceURL+path, `{}`, "cross-site")
		assert.Equal(t, http.StatusForbidden, answer.code, path)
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

	require.Equal(t, "/console/", sara.signIn(t, email))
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
