// Package peopleadmin is the use case of saying who may use the console:
// admins add people by email, change their roles and remove them. Each change
// is saved with an audit entry naming the actor.
package peopleadmin

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/switchyard-hq/team-manager/internal/domain/people"
)

// Outcomes the repository reports and the service passes on.
var (
	ErrPersonNotFound = errors.New("person not found")
	ErrEmailTaken     = errors.New("someone with this email address is already added")
)

// The changes an audit entry can name.
const (
	RoleChanged = "person.role_changed"
	Removed     = "person.removed"
)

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
	// People returns everyone who has access, by email.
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

// AddPerson lets the person with this email sign in.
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

// ChangeRole gives a person another role, from their next request on.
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

// RemovePerson takes a person's access away and ends their sessions.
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

// People returns everyone who has access.
func (s *Service) People(ctx context.Context) ([]*people.Person, error) {
	found, err := s.repository.People(ctx)
	if err != nil {
		return nil, fmt.Errorf("list people: %w", err)
	}
	return found, nil
}
