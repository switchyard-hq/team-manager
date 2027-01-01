// Package signin is the use case of signing up for the console and signing
// in to it, with an email and a password. Whoever signs up waits until an
// admin lets them in.
package signin

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/switchyard-hq/team-manager/internal/domain/people"
)

var (
	// ErrRefused means the email or the password is wrong, or the person is
	// locked out. Callers are not told which: that would say who has an
	// account.
	ErrRefused = errors.New("sign-in refused")
	// ErrNobody means nobody has this email address.
	ErrNobody = errors.New("nobody has this email address")
	// ErrNoSession means nobody is signed in with the session given.
	ErrNoSession = errors.New("no such session")
	// ErrAlreadyKnown means someone with this email address signed up or was
	// added before.
	ErrAlreadyKnown = errors.New("this email address is already known")
	// ErrTooManyWaiting means no one else can sign up until an admin has
	// gone through who is waiting.
	ErrTooManyWaiting = errors.New("too many people are waiting for an admin; ask one to go through them")
	// ErrNoSuchLink means a password link was used, replaced or never made.
	ErrNoSuchLink = errors.New("no such password link")
)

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

// Attempt is one try at signing in, its password already checked.
type Attempt struct {
	Email string
	// CheckedHash is the hash the password was checked against, and
	// RightPassword whether it matched.
	CheckedHash   string
	RightPassword bool
	// Session starts if the attempt succeeds.
	Session SavedSession
}

// Passwords hashes passwords and checks them.
type Passwords interface {
	Hash(ctx context.Context, password string) (string, error)
	// Matches reports whether password is hash's; nothing matches an empty
	// hash, which takes as long to find out.
	Matches(ctx context.Context, hash, password string) (bool, error)
}

// Repository stores people's passwords and sessions.
type Repository interface {
	// SignUp saves a person who waits for an admin, with an audit entry. It
	// returns ErrAlreadyKnown or ErrTooManyWaiting if it cannot.
	SignUp(ctx context.Context, person *people.Person) error
	// PasswordHash is the hash of the person with this email; empty if there
	// is no such person, or they have no password.
	PasswordHash(ctx context.Context, email string) (string, error)
	// SignIn has the person take the attempt and saves them, with the
	// session if it succeeds. It returns the rule the attempt broke, or
	// ErrNobody.
	SignIn(ctx context.Context, attempt Attempt) error
	// ChoosePassword loads the person the link was made for (ErrNoSuchLink
	// if nobody), applies choose, saves them, ends their sessions and audits
	// it.
	ChoosePassword(ctx context.Context, linkHash string, at time.Time, choose func(*people.Person) error) error
	// PersonBySession returns who has the live session, or ErrNoSession.
	PersonBySession(ctx context.Context, tokenHash string, now time.Time) (*people.Person, error)
	// EndSession deletes the session, if there is one.
	EndSession(ctx context.Context, tokenHash string) error
}

// Service signs people up, in and out. Create one with NewService.
type Service struct {
	passwords  Passwords
	repository Repository
	lifetime   time.Duration
	now        func() time.Time
	newID      func() string
}

// NewService builds the service; a session lasts for lifetime.
func NewService(
	passwords Passwords, repository Repository, lifetime time.Duration, now func() time.Time, newID func() string,
) *Service {
	return &Service{passwords: passwords, repository: repository, lifetime: lifetime, now: now, newID: newID}
}

// SignUp asks for access. Someone already known is not an error, and
// nothing changes for them: saying so would tell strangers who has an
// account.
func (s *Service) SignUp(ctx context.Context, email, password string) error {
	if err := errors.Join(people.CheckEmail(email), people.CheckPassword(email, password)); err != nil {
		return fmt.Errorf("sign up: %w", err)
	}
	hash, err := s.passwords.Hash(ctx, password)
	if err != nil {
		return fmt.Errorf("sign up: %w", err)
	}
	person, err := people.SignUp(s.newID(), email, hash, s.now())
	if err != nil {
		return fmt.Errorf("sign up: %w", err)
	}
	if err := s.repository.SignUp(ctx, person); err != nil && !errors.Is(err, ErrAlreadyKnown) {
		return fmt.Errorf("sign up: %w", err)
	}
	return nil
}

// SignIn starts a session for the person with this email and password. It
// returns ErrRefused, or people.ErrWaiting if only an admin's yes is missing.
func (s *Service) SignIn(ctx context.Context, email, password string) (Session, error) {
	email = people.NormalizeEmail(email)
	hash, err := s.repository.PasswordHash(ctx, email)
	if err != nil {
		return Session{}, fmt.Errorf("sign in: %w", err)
	}
	right, err := s.passwords.Matches(ctx, hash, password)
	if err != nil {
		return Session{}, fmt.Errorf("sign in: %w", err)
	}
	now := s.now().UTC()
	session := Session{Token: rand.Text(), ExpiresAt: now.Add(s.lifetime)}
	err = s.repository.SignIn(ctx, Attempt{
		Email: email, CheckedHash: hash, RightPassword: right,
		Session: SavedSession{TokenHash: HashSecret(session.Token), CreatedAt: now, ExpiresAt: session.ExpiresAt},
	})
	switch {
	case errors.Is(err, ErrNobody), errors.Is(err, people.ErrWrongPassword), errors.Is(err, people.ErrLocked):
		return Session{}, fmt.Errorf("%w: %w", ErrRefused, err)
	case err != nil:
		return Session{}, fmt.Errorf("sign in: %w", err)
	}
	return session, nil
}

// ChoosePassword sets the password of whoever the link was made for, and
// signs them out everywhere.
func (s *Service) ChoosePassword(ctx context.Context, linkSecret, password string) error {
	if err := people.CheckPassword("", password); err != nil {
		return fmt.Errorf("choose password: %w", err)
	}
	hash, err := s.passwords.Hash(ctx, password)
	if err != nil {
		return fmt.Errorf("choose password: %w", err)
	}
	now := s.now()
	err = s.repository.ChoosePassword(ctx, HashSecret(linkSecret), now, func(person *people.Person) error {
		if err := people.CheckPassword(person.Email(), password); err != nil {
			return err //nolint:wrapcheck // wrapped below
		}
		return person.ChoosePassword(hash, now)
	})
	if err != nil {
		return fmt.Errorf("choose password: %w", err)
	}
	return nil
}

// Person returns who is signed in with a session, or ErrNoSession.
func (s *Service) Person(ctx context.Context, token string) (*people.Person, error) {
	if token == "" {
		return nil, ErrNoSession
	}
	person, err := s.repository.PersonBySession(ctx, HashSecret(token), s.now())
	if err != nil {
		return nil, fmt.Errorf("check session: %w", err)
	}
	return person, nil
}

// SignOut signs a session out; one that is already over is fine.
func (s *Service) SignOut(ctx context.Context, token string) error {
	if err := s.repository.EndSession(ctx, HashSecret(token)); err != nil {
		return fmt.Errorf("end session: %w", err)
	}
	return nil
}

// HashSecret is the form a session or a password link is stored in. Both
// are 130 random bits, so a plain hash cannot be guessed back.
func HashSecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}
