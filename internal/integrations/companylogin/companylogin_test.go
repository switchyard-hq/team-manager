package companylogin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/switchyard-hq/team-manager/internal/app/signin"
	mock "github.com/switchyard-hq/team-manager/internal/mock/companylogin"
	"github.com/switchyard-hq/team-manager/internal/platform"
)

// A whole sign-in is covered end to end (cmd/team-manager/sign_in_test.go);
// these tests cover answers that must be refused.

var attempt = signin.Attempt{ //nolint:gochecknoglobals // a fixed attempt
	State: "state", Nonce: "nonce", Verifier: "a-verifier-of-at-least-forty-three-characters",
}

// redirectURL is where the provider sends people back to.
const redirectURL = "http://localhost:8080/callback"

// newLogin is a login at a mock provider that can be switched off.
func newLogin(t *testing.T) (login *Login, down *atomic.Bool) {
	t.Helper()
	var handler http.Handler
	down = &atomic.Bool{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	provider, err := mock.NewProvider(server.URL, server.URL, redirectURL)
	require.NoError(t, err)
	handler = provider.Handler()
	return New(Settings{
		IssuerURL: server.URL, ClientID: mock.ClientID, ClientSecret: platform.Secret(mock.ClientSecret),
		RedirectURL: redirectURL,
	}), down
}

// codeFor signs in at the provider and returns the code it sends back.
func codeFor(t *testing.T, login *Login, email string) string {
	t.Helper()
	signInURL, err := login.SignInURL(t.Context(), attempt)
	require.NoError(t, err)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
		signInURL+"&login_hint="+url.QueryEscape(email), nil)
	require.NoError(t, err)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
	back, err := response.Location()
	require.NoError(t, err)
	assert.Equal(t, attempt.State, back.Query().Get("state"))
	return back.Query().Get("code")
}

func TestLogin_Account(t *testing.T) {
	t.Parallel()
	login, _ := newLogin(t)
	code := codeFor(t, login, "sara@example.com")
	account, err := login.Account(t.Context(), code, attempt)
	require.NoError(t, err)
	assert.Equal(t, login.settings.IssuerURL, account.Issuer)
	assert.NotEmpty(t, account.Subject)
	assert.Equal(t, "sara@example.com", account.Email)
	assert.True(t, account.EmailVerified)

	_, err = login.Account(t.Context(), code, attempt)
	require.ErrorContains(t, err, "redeem the code", "a code works once")
}

func TestLogin_RefusesAnotherAttemptsAnswer(t *testing.T) {
	t.Parallel()
	login, _ := newLogin(t)
	wrongVerifier := attempt
	wrongVerifier.Verifier = "another-verifier-of-at-least-forty-three-chars"
	_, err := login.Account(t.Context(), codeFor(t, login, "sara@example.com"), wrongVerifier)
	require.ErrorContains(t, err, "redeem the code")

	wrongNonce := attempt
	wrongNonce.Nonce = "another"
	_, err = login.Account(t.Context(), codeFor(t, login, "sara@example.com"), wrongNonce)
	require.ErrorIs(t, err, errWrongNonce)
}

func TestLogin_TriesTheProviderAgainAfterAnOutage(t *testing.T) {
	t.Parallel()
	login, down := newLogin(t)
	down.Store(true)
	_, err := login.SignInURL(t.Context(), attempt)
	require.ErrorContains(t, err, "reach the company login")
	_, err = login.Account(t.Context(), "code", attempt)
	require.ErrorContains(t, err, "reach the company login")
	down.Store(false)
	_, err = login.SignInURL(t.Context(), attempt)
	require.NoError(t, err)
}

func TestIDTokenClaims_ReadEachProvidersVerifiedEmail(t *testing.T) {
	t.Parallel()
	tests := map[string]bool{
		`{"email_verified":true}`: true, `{"email_verified":"true"}`: true, `{"xms_edov":true}`: true,
		`{"xms_edov":"1"}`: true, `{"xms_edov":1}`: true,
		`{}`: false, `{"email_verified":false}`: false, `{"email_verified":"false"}`: false,
		`{"xms_edov":null}`: false, `{"xms_edov":0}`: false,
	}
	for body, want := range tests {
		var claims idTokenClaims
		require.NoError(t, json.Unmarshal([]byte(body), &claims), body)
		assert.Equal(t, want, bool(claims.EmailVerified || claims.EmailDomainVerified), body)
	}
}
