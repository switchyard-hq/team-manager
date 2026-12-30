// Package signin is the use case of signing in to the console with a
// company account. The company login says who someone is; a person an admin
// added gets a session, everyone else is refused.
package signin

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/switchyard-hq/team-manager/internal/domain/people"
)

var (
	// ErrRefused means the company login knows who it is, but they may not
	// use the console; the error it wraps says why.
	ErrRefused = errors.New("sign-in refused")
	// ErrNotAdded is the reason for someone no admin has added.
	ErrNotAdded = errors.New("no admin has added this person")
	// ErrNoSession means nobody is signed in with the session given.
	ErrNoSession = errors.New("no such session")
	// ErrWrongAttempt means the answer belongs to a sign-in this browser did
	// not start.
	ErrWrongAttempt = errors.New("this sign-in was not started by this browser")
)

// Attempt is one sign-in under way: secrets the browser keeps while it is
// at the company login. State ties the answer to the browser that asked,
// Nonce ties the ID token to this attempt, and Verifier (PKCE) proves that
// whoever redeems the code also started the sign-in.
type Attempt struct {
	State    string
	Nonce    string
	Verifier string
}

// Session is a new session. Token is for the person's browser only.
type Session struct {
	Token     string
	ExpiresAt time.Time
}

// SavedSession is a session as stored: by its hash, so a copy of the
// database signs nobody in.
type SavedSession struct {
	TokenHash string
	CreatedAt time.Time
	ExpiresAt time.Time
}

// CompanyLogin is the company's identity provider.
type CompanyLogin interface {
	// SignInURL is where the browser goes to sign in.
	SignInURL(ctx context.Context, attempt Attempt) (string, error)
	// Account redeems the code the browser came back with.
	Account(ctx context.Context, code string, attempt Attempt) (people.SignedInAccount, error)
}

// Repository stores sessions and finds the people they belong to.
type Repository interface {
	// SignIn finds the person account belongs to (ErrNotAdded if nobody),
	// has them accept it, and saves them with the session and an audit entry.
	SignIn(ctx context.Context, account people.SignedInAccount, session SavedSession) (*people.Person, error)
	// RecordRefusedSignIn audits an account that was refused.
	RecordRefusedSignIn(ctx context.Context, email, reason string, at time.Time) error
	// PersonBySession returns who has the live session, or ErrNoSession.
	PersonBySession(ctx context.Context, tokenHash string, now time.Time) (*people.Person, error)
	// EndSession deletes the session, if there is one.
	EndSession(ctx context.Context, tokenHash string) error
}

// Service signs people in and out. Create one with NewService.
type Service struct {
	login      CompanyLogin
	repository Repository
	lifetime   time.Duration
	now        func() time.Time
}

// NewService builds the service; a session lasts for lifetime.
func NewService(
	login CompanyLogin, repository Repository, lifetime time.Duration, now func() time.Time,
) *Service {
	return &Service{login: login, repository: repository, lifetime: lifetime, now: now}
}

// Begin starts a sign-in: the browser keeps the attempt and goes to the URL.
func (s *Service) Begin(ctx context.Context) (Attempt, string, error) {
	// PKCE wants a verifier of 43 characters or more; rand.Text gives 26.
	attempt := Attempt{State: rand.Text(), Nonce: rand.Text(), Verifier: rand.Text() + rand.Text()}
	url, err := s.login.SignInURL(ctx, attempt)
	if err != nil {
		return Attempt{}, "", fmt.Errorf("begin sign-in: %w", err)
	}
	return attempt, url, nil
}

// Complete finishes a sign-in with what the company login sent the browser
// back with, and starts a session.
func (s *Service) Complete(ctx context.Context, attempt Attempt, state, code string) (Session, error) {
	if attempt.State == "" || subtle.ConstantTimeCompare([]byte(attempt.State), []byte(state)) != 1 {
		return Session{}, ErrWrongAttempt
	}
	account, err := s.login.Account(ctx, code, attempt)
	if err != nil {
		return Session{}, fmt.Errorf("complete sign-in: %w", err)
	}
	now := s.now().UTC()
	session := Session{Token: rand.Text(), ExpiresAt: now.Add(s.lifetime)}
	_, err = s.repository.SignIn(ctx, account,
		SavedSession{TokenHash: hashToken(session.Token), CreatedAt: now, ExpiresAt: session.ExpiresAt})
	if isRefusal(err) {
		return Session{}, s.refuse(ctx, account, err, now)
	}
	if err != nil {
		return Session{}, fmt.Errorf("complete sign-in: %w", err)
	}
	return session, nil
}

// isRefusal reports whether err is about the person, not a failure.
func isRefusal(err error) bool {
	return errors.Is(err, ErrNotAdded) || errors.Is(err, people.ErrEmailUnverified) ||
		errors.Is(err, people.ErrOtherAccount)
}

// Person returns who is signed in with a session, or ErrNoSession.
func (s *Service) Person(ctx context.Context, token string) (*people.Person, error) {
	if token == "" {
		return nil, ErrNoSession
	}
	person, err := s.repository.PersonBySession(ctx, hashToken(token), s.now())
	if err != nil {
		return nil, fmt.Errorf("check session: %w", err)
	}
	return person, nil
}

// End signs a session out; one that is already over is fine.
func (s *Service) End(ctx context.Context, token string) error {
	if err := s.repository.EndSession(ctx, hashToken(token)); err != nil {
		return fmt.Errorf("end session: %w", err)
	}
	return nil
}

// refuse audits who was refused and why.
func (s *Service) refuse(ctx context.Context, account people.SignedInAccount, reason error, now time.Time) error {
	who := people.NormalizeEmail(account.Email)
	if who == "" {
		who = "company account " + account.Subject
	}
	if err := s.repository.RecordRefusedSignIn(ctx, who, reason.Error(), now); err != nil {
		return fmt.Errorf("audit refused sign-in: %w", err)
	}
	return fmt.Errorf("%w: %w", ErrRefused, reason)
}

// hashToken is the form a session is stored in. The token is 130 random
// bits, so a plain hash cannot be guessed back.
func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
