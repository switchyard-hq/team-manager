// Package peopleadmin is the use case of saying who may use the console:
// admins let in whoever signed up, add people themselves, change their roles,
// give them links to choose a password with, and remove them. Each change is
// saved with an audit entry naming the actor.
package peopleadmin

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"time"

	"github.com/switchyard-hq/team-manager/internal/app/signin"
	"github.com/switchyard-hq/team-manager/internal/domain/people"
)

// passwordLinkLifetime is how long a person has to use a password link.
const passwordLinkLifetime = 24 * time.Hour

// Outcomes the repository reports and the service passes on.
var (
	ErrPersonNotFound = errors.New("person not found")
	ErrEmailTaken     = errors.New("someone with this email address is already added")
)

// The changes an audit entry can name.
const (
	RoleChanged         = "person.role_changed"
	Removed             = "person.removed"
	PasswordLinkCreated = "person.password_link_created"
)

// PasswordLink is a new password link. Secret is shown once, to the admin
// who made it, to pass on to the person.
type PasswordLink struct {
	Secret    string
	ExpiresAt time.Time
}

// Repository stores people. Writes save an audit entry for actor in the
// same transaction as the change.
type Repository interface {
	// AddPerson saves a new person; a used email returns ErrEmailTaken.
	AddPerson(ctx context.Context, person *people.Person, actor string) error
	// UpdatePerson loads the person, applies change, saves the result and
	// audits it as action. A missing person returns ErrPersonNotFound.
	UpdatePerson(
		ctx context.Context, id, actor, action string, at time.Time, change func(*people.Person) error,
	) (*people.Person, error)
	// People returns everyone who has access or waits for it, by email.
	People(ctx context.Context) ([]*people.Person, error)
}

// Service runs the use cases. Create one with NewService.
type Service struct {
	repository Repository
	now        func() time.Time
	newID      func() string
}

// NewService builds the service; now is the clock and newID makes unique IDs.
func NewService(repository Repository, now func() time.Time, newID func() string) *Service {
	return &Service{repository: repository, now: now, newID: newID}
}

// AddPerson gives a person access before they ask; a password link lets them
// choose their password.
func (s *Service) AddPerson(ctx context.Context, actor, email, role string) (*people.Person, error) {
	person, err := people.NewPerson(s.newID(), email, role, s.now())
	if err != nil {
		return nil, fmt.Errorf("add person: %w", err)
	}
	if err := s.repository.AddPerson(ctx, person, actor); err != nil {
		return nil, fmt.Errorf("add person: %w", err)
	}
	return person, nil
}

// ChangeRole gives a person another role, from their next request on. It
// lets in someone who was waiting.
func (s *Service) ChangeRole(ctx context.Context, actor, id, role string) (*people.Person, error) {
	parsed, err := people.ParseRole(role)
	if err != nil {
		return nil, fmt.Errorf("change role: %w", err)
	}
	person, err := s.repository.UpdatePerson(ctx, id, actor, RoleChanged, s.now(), func(person *people.Person) error {
		return person.ChangeRole(parsed)
	})
	if err != nil {
		return nil, fmt.Errorf("change role of person %s: %w", id, err)
	}
	return person, nil
}

// RemovePerson takes a person's access away, ends their sessions and erases
// their personal data.
func (s *Service) RemovePerson(ctx context.Context, actor, id string) error {
	now := s.now()
	_, err := s.repository.UpdatePerson(ctx, id, actor, Removed, now, func(person *people.Person) error {
		return person.Remove(now)
	})
	if err != nil {
		return fmt.Errorf("remove person %s: %w", id, err)
	}
	return nil
}

// CreatePasswordLink makes a link with which the person can choose a
// password, once: their first one, or a new one if they forgot it.
func (s *Service) CreatePasswordLink(ctx context.Context, actor, id string) (PasswordLink, error) {
	now := s.now()
	link := PasswordLink{Secret: rand.Text(), ExpiresAt: now.UTC().Add(passwordLinkLifetime)}
	_, err := s.repository.UpdatePerson(ctx, id, actor, PasswordLinkCreated, now, func(person *people.Person) error {
		return person.OpenPasswordLink(people.PasswordLink{Hash: signin.HashSecret(link.Secret), ExpiresAt: link.ExpiresAt})
	})
	if err != nil {
		return PasswordLink{}, fmt.Errorf("create password link for person %s: %w", id, err)
	}
	return link, nil
}

// People returns everyone who has access or waits for it.
func (s *Service) People(ctx context.Context) ([]*people.Person, error) {
	found, err := s.repository.People(ctx)
	if err != nil {
		return nil, fmt.Errorf("list people: %w", err)
	}
	return found, nil
}
