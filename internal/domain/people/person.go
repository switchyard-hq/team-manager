// Package people holds who may use the console: people an admin added by
// email, each with a role. A person is tied to a company account the first
// time they sign in with it, and from then on only that account is theirs.
package people

import (
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"time"
)

// maxEmailLength is the longest email address (RFC 5321), in bytes.
const maxEmailLength = 254

// Rules a change or a sign-in broke.
var (
	ErrInvalidEmail    = errors.New("must be an email address, like sara@example.com")
	ErrInvalidRole     = errors.New("must be member, approver or admin")
	ErrMissingID       = errors.New("id is required")
	ErrRemoved         = errors.New("person is already removed")
	ErrEmailUnverified = errors.New("the company login has not verified this email address")
	ErrOtherAccount    = errors.New("this person signs in with another company account")
)

// Role is what a person may do.
type Role string

// The roles.
const (
	// Member may look at everything the console shows.
	Member Role = "member"
	// Approver may look, like a member; approving an agent's work comes with
	// the agents.
	Approver Role = "approver"
	// Admin may also change everything.
	Admin Role = "admin"
)

// ParseRole reads a role's name.
func ParseRole(name string) (Role, error) {
	switch role := Role(name); role {
	case Member, Approver, Admin:
		return role, nil
	default:
		return "", fmt.Errorf("role: %w", ErrInvalidRole)
	}
}

// CanChange reports whether the role may change anything, not only look.
func (r Role) CanChange() bool { return r == Admin }

// CompanyAccount is an account at the company login. Subject is the login's
// own ID for it: unlike an email address, it never changes or moves to
// someone else.
type CompanyAccount struct {
	Issuer  string
	Subject string
}

// SignedInAccount is what the company login says about who just signed in.
type SignedInAccount struct {
	CompanyAccount

	Email         string
	EmailVerified bool
}

// Person may use the console. Create one with NewPerson; load one with
// Rehydrate.
type Person struct {
	state State
}

// State is a person as stored.
type State struct {
	ID        string
	Email     string
	Role      Role
	Account   CompanyAccount // zero until the first sign-in
	AddedAt   time.Time
	RemovedAt time.Time // zero while they have access
}

// NewPerson adds a person. It reports every invalid field.
func NewPerson(id, email, role string, now time.Time) (*Person, error) {
	var errs []error
	if id == "" {
		errs = append(errs, ErrMissingID)
	}
	email = NormalizeEmail(email)
	if parsed, err := mail.ParseAddress(email); err != nil || parsed.Address != email || len(email) > maxEmailLength {
		errs = append(errs, fmt.Errorf("email: %w", ErrInvalidEmail))
	}
	parsedRole, err := ParseRole(role)
	if err := errors.Join(append(errs, err)...); err != nil {
		return nil, err
	}
	return &Person{state: State{ID: id, Email: email, Role: parsedRole, AddedAt: now.UTC()}}, nil
}

// NormalizeEmail is the form emails are stored and compared in.
func NormalizeEmail(email string) string { return strings.ToLower(strings.TrimSpace(email)) }

// Rehydrate restores a stored person.
func Rehydrate(state State) *Person { return &Person{state: state} }

// State returns the person's state, for saving.
func (p *Person) State() State { return p.state }

// ID is the person's unique ID.
func (p *Person) ID() string { return p.state.ID }

// Email names the person, in the console and the audit log.
func (p *Person) Email() string { return p.state.Email }

// Role is what the person may do.
func (p *Person) Role() Role { return p.state.Role }

// ChangeRole gives the person another role.
func (p *Person) ChangeRole(role Role) error {
	if !p.state.RemovedAt.IsZero() {
		return ErrRemoved
	}
	p.state.Role = role
	return nil
}

// Remove takes the person's access away.
func (p *Person) Remove(now time.Time) error {
	if !p.state.RemovedAt.IsZero() {
		return ErrRemoved
	}
	p.state.RemovedAt = now.UTC()
	return nil
}

// SignIn accepts account as the person's. The first sign-in is matched by
// email, so the company login must have verified that; it ties the person to
// the account, and no other account is accepted after that, even one that
// got the same email address later.
func (p *Person) SignIn(account SignedInAccount) error {
	switch {
	case !p.state.RemovedAt.IsZero():
		return ErrRemoved
	case p.state.Account == account.CompanyAccount:
		return nil
	case p.state.Account != CompanyAccount{}:
		return ErrOtherAccount
	case !account.EmailVerified || NormalizeEmail(account.Email) != p.state.Email:
		return ErrEmailUnverified
	}
	p.state.Account = account.CompanyAccount
	return nil
}
