// Package companylogin signs people in at the company's identity provider
// with OpenID Connect, which Google, Microsoft Entra ID, Okta and Keycloak
// all speak: which one is used is only configuration.
package companylogin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/switchyard-hq/team-manager/internal/app/signin"
	"github.com/switchyard-hq/team-manager/internal/domain/people"
	"github.com/switchyard-hq/team-manager/internal/platform"
)

// requestTimeout bounds each call to the provider.
const requestTimeout = 10 * time.Second

var (
	errNoIDToken  = errors.New("the company login sent no ID token")
	errWrongNonce = errors.New("the ID token belongs to another sign-in")
)

var _ signin.CompanyLogin = (*Login)(nil)

// Settings are this service's registration at the provider.
type Settings struct {
	// IssuerURL names the provider, e.g. https://accounts.google.com.
	IssuerURL    string
	ClientID     string
	ClientSecret platform.Secret
	// RedirectURL is where the provider sends the browser back to.
	RedirectURL string
}

// Login is the company's provider. It reads the provider's configuration at
// the first sign-in, not at startup, so an outage there stops nobody who
// uses the admin token or is signed in already.
type Login struct {
	settings Settings
	client   *http.Client
	mu       sync.Mutex
	provider *oidc.Provider // nil until read
}

// New returns the login for settings.
func New(settings Settings) *Login {
	return &Login{settings: settings, client: &http.Client{Timeout: requestTimeout}}
}

// SignInURL is where the browser goes to sign in.
func (l *Login) SignInURL(ctx context.Context, attempt signin.Attempt) (string, error) {
	provider, err := l.discover(ctx)
	if err != nil {
		return "", err
	}
	return l.oauth(provider).AuthCodeURL(attempt.State,
		oidc.Nonce(attempt.Nonce), oauth2.S256ChallengeOption(attempt.Verifier)), nil
}

// Account redeems code and returns who the ID token says signed in, once
// its signature, issuer, audience, expiry and nonce are checked.
func (l *Login) Account(ctx context.Context, code string, attempt signin.Attempt) (people.SignedInAccount, error) {
	provider, err := l.discover(ctx)
	if err != nil {
		return people.SignedInAccount{}, err
	}
	ctx = oidc.ClientContext(ctx, l.client)
	token, err := l.oauth(provider).Exchange(ctx, code, oauth2.VerifierOption(attempt.Verifier))
	if err != nil {
		return people.SignedInAccount{}, fmt.Errorf("redeem the code: %w", err)
	}
	rawIDToken, ok := token.Extra("id_token").(string)
	if !ok {
		return people.SignedInAccount{}, errNoIDToken
	}
	idToken, err := provider.Verifier(&oidc.Config{ClientID: l.settings.ClientID}).Verify(ctx, rawIDToken)
	if err != nil {
		return people.SignedInAccount{}, fmt.Errorf("check the ID token: %w", err)
	}
	if idToken.Nonce != attempt.Nonce {
		return people.SignedInAccount{}, errWrongNonce
	}
	var claims idTokenClaims
	if err := idToken.Claims(&claims); err != nil {
		return people.SignedInAccount{}, fmt.Errorf("read the ID token: %w", err)
	}
	return people.SignedInAccount{
		Issuer: idToken.Issuer, Subject: idToken.Subject, Email: claims.Email,
		EmailVerified: bool(claims.EmailVerified || claims.EmailDomainVerified),
	}, nil
}

// discover reads the provider's configuration once; a failure is tried
// again at the next sign-in.
func (l *Login) discover(ctx context.Context) (*oidc.Provider, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.provider != nil {
		return l.provider, nil
	}
	provider, err := oidc.NewProvider(oidc.ClientContext(ctx, l.client), l.settings.IssuerURL)
	if err != nil {
		return nil, fmt.Errorf("reach the company login: %w", err)
	}
	l.provider = provider
	return provider, nil
}

func (l *Login) oauth(provider *oidc.Provider) *oauth2.Config {
	return &oauth2.Config{
		ClientID: l.settings.ClientID, ClientSecret: l.settings.ClientSecret.Reveal(),
		RedirectURL: l.settings.RedirectURL, Endpoint: provider.Endpoint(),
		Scopes: []string{oidc.ScopeOpenID, "email"},
	}
}

// idTokenClaims are the claims read beside the standard ones.
type idTokenClaims struct {
	Email string `json:"email"`
	// EmailVerified is the standard claim; Google and most others send it.
	EmailVerified looseBool `json:"email_verified"`
	// EmailDomainVerified is Microsoft Entra ID's claim for the same thing,
	// sent when the app registration asks for it.
	EmailDomainVerified looseBool `json:"xms_edov"`
}

// looseBool reads true, "true", 1 and "1" as true, since providers differ;
// everything else is false.
type looseBool bool

// UnmarshalJSON implements json.Unmarshaler.
func (b *looseBool) UnmarshalJSON(data []byte) error {
	var value any
	if err := json.Unmarshal(data, &value); err != nil {
		return fmt.Errorf("read a yes-or-no claim: %w", err)
	}
	*b = looseBool(value == true || value == "true" || value == "1" || value == float64(1))
	return nil
}
