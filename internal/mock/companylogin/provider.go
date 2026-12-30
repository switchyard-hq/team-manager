// Package companylogin is a stand-in for the company's identity provider:
// enough OpenID Connect to sign in for real, with no account anywhere. It
// asks for an email address and believes it, so it is for tests only.
package companylogin

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

const (
	// ClientID is the one registration it knows.
	ClientID = "switchyard"
	// ClientSecret is that registration's secret.
	ClientSecret = "mock-client-secret" //nolint:gosec // the mock's own, worth nothing
	// UnverifiedDomain is the domain whose addresses it says are not verified.
	UnverifiedDomain = "unverified.example.com"

	paramCode     = "code"
	keyID         = "mock-key"
	keyBits       = 2048
	tokenLifetime = 5 * time.Minute
	maxFormBytes  = 64 << 10
)

// signInPage asks who to sign in as, and keeps the request's parameters.
//
//nolint:gochecknoglobals // a constant template
var signInPage = template.Must(template.New("sign-in").Parse(`<!doctype html>
<html lang="en"><title>Mock company login</title>
<h1>Mock company login</h1>
<form>
{{range $name, $values := .}}{{range $values}}<input type="hidden" name="{{$name}}" value="{{.}}">
{{end}}{{end}}<label>Email <input name="login_hint" type="email" required autofocus></label>
<button>Continue</button>
</form></html>
`))

// Provider is the mock. Create one with NewProvider.
type Provider struct {
	issuer      string
	browserURL  string
	redirectURL string
	signer      jose.Signer
	keys        jose.JSONWebKeySet
	mu          sync.Mutex
	grants      map[string]grant // by code
}

// grant is a sign-in waiting for its code to be redeemed.
type grant struct {
	email, nonce, challenge string
}

// NewProvider returns a mock named issuer, the URL services reach it at.
// browserURL is where browsers do: the same, unless it runs in Docker.
// redirectURL is the one address it sends people back to, as an app
// registered with a real provider has.
func NewProvider(issuer, browserURL, redirectURL string) (*Provider, error) {
	key, err := rsa.GenerateKey(rand.Reader, keyBits)
	if err != nil {
		return nil, fmt.Errorf("make a signing key: %w", err)
	}
	signer, err := jose.NewSigner(
		jose.SigningKey{Algorithm: jose.RS256, Key: jose.JSONWebKey{Key: key, KeyID: keyID}}, nil)
	if err != nil {
		return nil, fmt.Errorf("make a signer: %w", err)
	}
	return &Provider{
		issuer: issuer, browserURL: browserURL, redirectURL: redirectURL, signer: signer, grants: map[string]grant{},
		keys: jose.JSONWebKeySet{Keys: []jose.JSONWebKey{
			{Key: key.Public(), KeyID: keyID, Algorithm: string(jose.RS256), Use: "sig"},
		}},
	}, nil
}

// Handler serves the provider.
func (p *Provider) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", p.configuration)
	mux.HandleFunc("GET /keys", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, p.keys) })
	mux.HandleFunc("GET /authorize", p.authorize)
	mux.HandleFunc("POST /token", p.token)
	return mux
}

func (p *Provider) configuration(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                p.issuer,
		"authorization_endpoint":                p.browserURL + "/authorize",
		"token_endpoint":                        p.issuer + "/token",
		"jwks_uri":                              p.issuer + "/keys",
		"response_types_supported":              []string{paramCode},
		"subject_types_supported":               []string{"public"},
		"id_token_signing_alg_values_supported": []string{string(jose.RS256)},
	})
}

// authorize asks for an email address, or takes it from login_hint, and
// sends the browser back with a code.
func (p *Provider) authorize(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	if query.Get("redirect_uri") != p.redirectURL || query.Get("client_id") != ClientID ||
		query.Get("response_type") != paramCode || query.Get("code_challenge_method") != "S256" {
		http.Error(w, "not a sign-in request this mock knows", http.StatusBadRequest)
		return
	}
	email := query.Get("login_hint")
	if email == "" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = signInPage.Execute(w, query) // the browser may have gone; nothing else to do
		return
	}
	code := rand.Text()
	p.mu.Lock()
	p.grants[code] = grant{
		email: email, nonce: query.Get("nonce"), challenge: query.Get("code_challenge"),
	}
	p.mu.Unlock()
	back := url.Values{paramCode: {code}, "state": {query.Get("state")}}
	http.Redirect(w, r, p.redirectURL+"?"+back.Encode(), http.StatusFound)
}

// token redeems a code, once, for an ID token.
func (p *Provider) token(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	id, secret, ok := r.BasicAuth()
	if !ok {
		id, secret = r.PostFormValue("client_id"), r.PostFormValue("client_secret")
	}
	if id != ClientID || secret != ClientSecret {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_client"})
		return
	}
	code := r.PostFormValue(paramCode)
	p.mu.Lock()
	granted, known := p.grants[code]
	delete(p.grants, code)
	p.mu.Unlock()
	challenge := sha256.Sum256([]byte(r.PostFormValue("code_verifier")))
	if !known || r.PostFormValue("redirect_uri") != p.redirectURL ||
		granted.challenge != base64.RawURLEncoding.EncodeToString(challenge[:]) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant"})
		return
	}
	idToken, err := p.idToken(granted)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token": rand.Text(), "token_type": "Bearer", "id_token": idToken,
		"expires_in": int(tokenLifetime.Seconds()),
	})
}

// idToken signs who was granted. The subject depends only on the email, so
// a person keeps their account when the mock restarts.
func (p *Provider) idToken(granted grant) (string, error) {
	subject := sha256.Sum256([]byte(strings.ToLower(granted.email)))
	now := time.Now()
	signed, err := jwt.Signed(p.signer).Claims(jwt.Claims{
		Issuer: p.issuer, Subject: hex.EncodeToString(subject[:]), Audience: jwt.Audience{ClientID},
		IssuedAt: jwt.NewNumericDate(now), Expiry: jwt.NewNumericDate(now.Add(tokenLifetime)),
	}).Claims(map[string]any{
		"nonce": granted.nonce, "email": granted.email,
		"email_verified": !strings.HasSuffix(granted.email, "@"+UnverifiedDomain),
	}).Serialize()
	if err != nil {
		return "", fmt.Errorf("sign the ID token: %w", err)
	}
	return signed, nil
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body) //nolint:errchkjson // the client may have gone; nothing else to do
}
