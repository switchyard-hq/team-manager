// Package people holds who may use the console: people who signed up or whom
// an admin added, each with a role once an admin lets them in, and the rules
// for signing in with a password.
package people

import (
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"time"
)

const (
	// maxEmailLength is the longest email address (RFC 5321), in bytes.
	maxEmailLength = 254
	// maxFailedSignIns wrong passwords in a row lock a person out for
	// lockDuration, so a password cannot be guessed.
	maxFailedSignIns = 10
	lockDuration     = 15 * time.Minute
	// removedName and their ID replace the email of a removed person.
	removedName = "removed person "
)

// Rules a change or a sign-in broke.
var (
	ErrInvalidEmail  = errors.New("must be an email address, like sara@example.com")
	ErrInvalidRole   = errors.New("must be member, approver or admin")
	ErrMissingID     = errors.New("id is required")
	ErrRemoved       = errors.New("person is already removed")
	ErrWrongPassword = errors.New("wrong password")
	ErrLocked        = errors.New("locked after too many wrong passwords")
	ErrWaiting       = errors.New("waiting for an admin to let them in")
	ErrLinkExpired   = errors.New("the password link has expired")
)

// Role is what a person may do.
type Role string

// The roles. Someone who signed up has none until an admin lets them in.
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

// Status is how far a person has come.
type Status string

// The statuses.
const (
	// Waiting signed up; an admin has not let them in yet.
	Waiting Status = "waiting"
	// Invited was added by an admin; they have not chosen a password yet.
	Invited Status = "invited"
	// Active can sign in.
	Active Status = "active"
)

// PasswordLink lets whoever has its secret choose the person's password,
// once. Only the secret's hash is kept.
type PasswordLink struct {
	Hash      string
	ExpiresAt time.Time
}

// Person may use the console, or asks to. Create one with NewPerson or
// SignUp; load one with Rehydrate.
type Person struct {
	state State
}

// State is a person as stored.
type State struct {
	ID            string
	Email         string
	Role          Role         // empty while waiting for an admin
	PasswordHash  string       // empty until they choose a password
	PasswordLink  PasswordLink // zero when none is open
	FailedSignIns int          // wrong passwords in a row
	LockedUntil   time.Time    // zero when not locked
	AddedAt       time.Time
	RemovedAt     time.Time // zero while they have access
}

// NewPerson adds a person as an admin does, with a role and no password
// yet. It reports every invalid field.
func NewPerson(id, email, role string, now time.Time) (*Person, error) {
	parsedRole, roleErr := ParseRole(role)
	person, err := newPerson(id, email, now)
	if err := errors.Join(err, roleErr); err != nil {
		return nil, err
	}
	person.state.Role = parsedRole
	return person, nil
}

// SignUp makes a person who waits for an admin to let them in.
func SignUp(id, email, passwordHash string, now time.Time) (*Person, error) {
	person, err := newPerson(id, email, now)
	if err != nil {
		return nil, err
	}
	person.state.PasswordHash = passwordHash
	return person, nil
}

func newPerson(id, email string, now time.Time) (*Person, error) {
	var idErr error
	if id == "" {
		idErr = ErrMissingID
	}
	if err := errors.Join(idErr, CheckEmail(email)); err != nil {
		return nil, err
	}
	return &Person{state: State{ID: id, Email: NormalizeEmail(email), AddedAt: now.UTC()}}, nil
}

// CheckEmail reports an address nobody could have.
func CheckEmail(email string) error {
	email = NormalizeEmail(email)
	if parsed, err := mail.ParseAddress(email); err != nil || parsed.Address != email || len(email) > maxEmailLength {
		return fmt.Errorf("email: %w", ErrInvalidEmail)
	}
	return nil
}

// NormalizeEmail is the form emails are stored and compared in.
func NormalizeEmail(email string) string { return strings.ToLower(strings.TrimSpace(email)) }

// Rehydrate restores a stored person.
func Rehydrate(state State) *Person { return &Person{state: state} }

// State returns the person's state, for saving.
func (p *Person) State() State { return p.state }

// ID is the person's unique ID.
func (p *Person) ID() string { return p.state.ID }

// Email names the person, in the console and the audit log. Someone removed
// has none: it says so, with their ID.
func (p *Person) Email() string { return p.state.Email }

// Role is what the person may do; empty while they wait for an admin.
func (p *Person) Role() Role { return p.state.Role }

// Status is how far the person has come.
func (p *Person) Status() Status {
	switch {
	case p.state.Role == "":
		return Waiting
	case p.state.PasswordHash == "":
		return Invited
	default:
		return Active
	}
}

// ChangeRole gives the person another role. Their first one lets them in.
func (p *Person) ChangeRole(role Role) error {
	if !p.state.RemovedAt.IsZero() {
		return ErrRemoved
	}
	p.state.Role = role
	return nil
}

// Remove takes the person's access away, or turns down who is waiting, and
// erases their personal data. What is left ties the audit log together.
func (p *Person) Remove(now time.Time) error {
	if !p.state.RemovedAt.IsZero() {
		return ErrRemoved
	}
	p.state = State{
		ID: p.state.ID, Email: removedName + p.state.ID, Role: p.state.Role,
		AddedAt: p.state.AddedAt, RemovedAt: now.UTC(),
	}
	return nil
}

// SignIn lets the person in, if the password they gave is right and an
// admin has accepted them. It counts wrong passwords, so save the person
// either way. While locked, the right password is refused too.
func (p *Person) SignIn(rightPassword bool, now time.Time) error {
	switch {
	case !p.state.RemovedAt.IsZero():
		return ErrRemoved
	case now.Before(p.state.LockedUntil):
		return ErrLocked
	case !rightPassword:
		p.state.FailedSignIns++
		if p.state.FailedSignIns >= maxFailedSignIns {
			p.state.FailedSignIns, p.state.LockedUntil = 0, now.UTC().Add(lockDuration)
		}
		return ErrWrongPassword
	}
	p.state.FailedSignIns, p.state.LockedUntil = 0, time.Time{}
	if p.state.Role == "" {
		return ErrWaiting
	}
	return nil
}

// OpenPasswordLink lets the person choose a password with link; an earlier
// link stops working. The password they have keeps working until they do.
func (p *Person) OpenPasswordLink(link PasswordLink) error {
	if !p.state.RemovedAt.IsZero() {
		return ErrRemoved
	}
	p.state.PasswordLink = link
	return nil
}

// ChoosePassword sets a password through the open link, which is then used
// up, and lifts a lock.
func (p *Person) ChoosePassword(passwordHash string, now time.Time) error {
	if !now.Before(p.state.PasswordLink.ExpiresAt) {
		return ErrLinkExpired
	}
	p.state.PasswordHash, p.state.PasswordLink = passwordHash, PasswordLink{}
	p.state.FailedSignIns, p.state.LockedUntil = 0, time.Time{}
	return nil
}
