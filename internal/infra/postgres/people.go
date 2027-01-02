package postgres

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/switchyard-hq/team-manager/internal/app/peopleadmin"
	"github.com/switchyard-hq/team-manager/internal/app/signin"
	"github.com/switchyard-hq/team-manager/internal/domain/people"
	"github.com/switchyard-hq/team-manager/internal/infra/postgres/queries"
)

// Audit actions about people that the use cases do not name themselves.
const (
	personAddedAction    = "person.added"
	signedUpAction       = "person.signed_up"
	signedInAction       = "person.signed_in"
	signInRefusedAction  = "person.sign_in_refused"
	passwordChosenAction = "person.password_chosen"
)

// maxWaiting is how many people may wait for an admin at once, so strangers
// cannot fill the table.
const maxWaiting = 100

var (
	_ peopleadmin.Repository = (*Repository)(nil)
	_ signin.Repository      = (*Repository)(nil)
)

// AddPerson saves a new person; a used email is ErrEmailTaken.
func (r *Repository) AddPerson(ctx context.Context, person *people.Person, actor string) error {
	return r.inTransaction(ctx, func(query *queries.Queries) error {
		if err := insertPerson(ctx, query, person, peopleadmin.ErrEmailTaken); err != nil {
			return err
		}
		return auditPerson(ctx, query, person, actor, personAddedAction, person.State().AddedAt)
	})
}

// SignUp saves a person who waits for an admin; a used email is
// ErrAlreadyKnown.
func (r *Repository) SignUp(ctx context.Context, person *people.Person) error {
	return r.inTransaction(ctx, func(query *queries.Queries) error {
		if err := insertPerson(ctx, query, person, signin.ErrAlreadyKnown); err != nil {
			return err
		}
		waiting, err := query.CountWaiting(ctx)
		if err != nil {
			return fmt.Errorf("count who is waiting: %w", err)
		}
		if waiting > maxWaiting {
			return signin.ErrTooManyWaiting
		}
		return auditPerson(ctx, query, person, person.Email(), signedUpAction, person.State().AddedAt)
	})
}

// insertPerson saves a new person; a used email is taken.
func insertPerson(ctx context.Context, query *queries.Queries, person *people.Person, taken error) error {
	state := person.State()
	err := query.InsertPerson(ctx, queries.InsertPersonParams{
		ID: state.ID, Email: state.Email, Role: nullText(string(state.Role)),
		PasswordHash: nullText(state.PasswordHash), AddedAt: state.AddedAt,
	})
	if isPostgresError(err, uniqueViolation) {
		return taken
	}
	if err != nil {
		return fmt.Errorf("insert person %s: %w", state.ID, err)
	}
	return nil
}

// UpdatePerson locks the person, applies change, saves and audits it. The
// sessions of someone it removes are ended, and the audit log stops naming
// them by their email.
func (r *Repository) UpdatePerson(
	ctx context.Context, id, actor, action string, when time.Time, change func(*people.Person) error,
) (*people.Person, error) {
	var person *people.Person
	err := r.inTransaction(ctx, func(query *queries.Queries) error {
		row, err := query.PersonForUpdate(ctx, id)
		if err != nil {
			return notFound(err, peopleadmin.ErrPersonNotFound, "load person "+id)
		}
		person = toPerson(row)
		nameBefore := person.Email()
		if err := change(person); err != nil {
			return err
		}
		if err := savePerson(ctx, query, person); err != nil {
			return err
		}
		if !person.State().RemovedAt.IsZero() {
			if err := query.DeleteSessionsOfPerson(ctx, id); err != nil {
				return fmt.Errorf("end sessions of person %s: %w", id, err)
			}
		}
		if err := auditPerson(ctx, query, person, actor, action, when); err != nil {
			return err
		}
		// Last, so that it covers the entry of an admin who removed themselves.
		return renameInAudit(ctx, query, person, nameBefore)
	})
	if err != nil {
		return nil, err
	}
	return person, nil
}

// renameInAudit has the audit log call the person by their name of now, if
// that changed.
func renameInAudit(ctx context.Context, query *queries.Queries, person *people.Person, nameBefore string) error {
	if person.Email() == nameBefore {
		return nil
	}
	renamed := queries.RenameAuditActorParams{NewName: person.Email(), OldName: nameBefore}
	if err := query.RenameAuditActor(ctx, renamed); err != nil {
		return fmt.Errorf("rename person %s in the audit log: %w", person.ID(), err)
	}
	return nil
}

// People lists everyone who has access or waits for it, by email.
func (r *Repository) People(ctx context.Context) ([]*people.Person, error) {
	rows, err := queries.New(r.pool).People(ctx)
	if err != nil {
		return nil, fmt.Errorf("list people: %w", err)
	}
	found := make([]*people.Person, 0, len(rows))
	for _, row := range rows {
		found = append(found, toPerson(row))
	}
	return found, nil
}

// PasswordHash is the hash of the person with this email; empty if there is
// no such person, or they have no password.
func (r *Repository) PasswordHash(ctx context.Context, email string) (string, error) {
	hash, err := queries.New(r.pool).PasswordHash(ctx, email)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("load password hash: %w", err)
	}
	return textOrEmpty(hash), nil
}

// SignIn locks the person, has them take the attempt and saves them, with
// their new session if it succeeds. An attempt while they are locked out is
// not audited: there may be many.
func (r *Repository) SignIn(ctx context.Context, attempt signin.Attempt) error {
	var refusal error
	err := r.inTransaction(ctx, func(query *queries.Queries) error {
		row, err := query.PersonByEmailForUpdate(ctx, attempt.Email)
		if err != nil {
			return notFound(err, signin.ErrNobody, "find who is signing in")
		}
		person, session := toPerson(row), attempt.Session
		// A password changed since it was checked was checked in vain.
		right := attempt.RightPassword && attempt.CheckedHash == person.State().PasswordHash
		if refusal = person.SignIn(right, session.CreatedAt); errors.Is(refusal, people.ErrLocked) {
			return nil
		}
		if err := savePerson(ctx, query, person); err != nil {
			return err
		}
		if refusal != nil {
			return audit(ctx, query, person, person.Email(), signInRefusedAction, refusal.Error(), session.CreatedAt)
		}
		if err := startSession(ctx, query, person.ID(), session); err != nil {
			return err
		}
		return auditPerson(ctx, query, person, person.Email(), signedInAction, session.CreatedAt)
	})
	return cmp.Or(err, refusal)
}

// startSession saves a session. Those that have run out are cleared on the
// way.
func startSession(ctx context.Context, query *queries.Queries, personID string, session signin.SavedSession) error {
	if err := query.DeleteExpiredSessions(ctx, session.CreatedAt); err != nil {
		return fmt.Errorf("clear expired sessions: %w", err)
	}
	if err := query.InsertSession(ctx, queries.InsertSessionParams{
		TokenHash: session.TokenHash, PersonID: personID, CreatedAt: session.CreatedAt, ExpiresAt: session.ExpiresAt,
	}); err != nil {
		return fmt.Errorf("insert session: %w", err)
	}
	return nil
}

// ChoosePassword locks the person the link was made for, applies choose,
// saves and audits it, and ends their sessions.
func (r *Repository) ChoosePassword(
	ctx context.Context, linkHash string, when time.Time, choose func(*people.Person) error,
) error {
	return r.inTransaction(ctx, func(query *queries.Queries) error {
		row, err := query.PersonByPasswordLinkForUpdate(ctx, &linkHash)
		if err != nil {
			return notFound(err, signin.ErrNoSuchLink, "find whose password link it is")
		}
		person := toPerson(row)
		if err := choose(person); err != nil {
			return err
		}
		if err := savePerson(ctx, query, person); err != nil {
			return err
		}
		if err := query.DeleteSessionsOfPerson(ctx, person.ID()); err != nil {
			return fmt.Errorf("end sessions of person %s: %w", person.ID(), err)
		}
		return auditPerson(ctx, query, person, person.Email(), passwordChosenAction, when)
	})
}

// PersonBySession returns who has the live session, or ErrNoSession.
func (r *Repository) PersonBySession(ctx context.Context, tokenHash string, now time.Time) (*people.Person, error) {
	row, err := queries.New(r.pool).PersonBySession(ctx, queries.PersonBySessionParams{TokenHash: tokenHash, Now: now})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, signin.ErrNoSession
	}
	if err != nil {
		return nil, fmt.Errorf("load session: %w", err)
	}
	return toPerson(row), nil
}

// EndSession deletes the session, if there is one.
func (r *Repository) EndSession(ctx context.Context, tokenHash string) error {
	if err := queries.New(r.pool).DeleteSession(ctx, tokenHash); err != nil {
		return fmt.Errorf("delete session: %w", err)
	}
	return nil
}

func savePerson(ctx context.Context, query *queries.Queries, person *people.Person) error {
	state := person.State()
	if err := query.UpdatePerson(ctx, queries.UpdatePersonParams{
		ID: state.ID, Email: state.Email, Role: nullText(string(state.Role)), RemovedAt: nullTime(state.RemovedAt),
		PasswordHash:     nullText(state.PasswordHash),
		PasswordLinkHash: nullText(state.PasswordLink.Hash), PasswordLinkExpiresAt: nullTime(state.PasswordLink.ExpiresAt),
		FailedSignIns: int32(state.FailedSignIns), //nolint:gosec // people caps it at 10
		LockedUntil:   nullTime(state.LockedUntil),
	}); err != nil {
		return fmt.Errorf("update person %s: %w", state.ID, err)
	}
	return nil
}

// auditPerson records an action on person, with the role they have after it.
func auditPerson(
	ctx context.Context, query *queries.Queries, person *people.Person, actor, action string, when time.Time,
) error {
	return audit(ctx, query, person, actor, action, string(person.Role()), when)
}

// audit records an action on person with a detail; empty means none.
func audit(
	ctx context.Context, query *queries.Queries, person *people.Person, actor, action, detail string, when time.Time,
) error {
	id := person.ID()
	if err := query.InsertAuditEvent(ctx, queries.InsertAuditEventParams{
		Actor: actor, Action: action, SubjectID: &id, Detail: nullText(detail), OccurredAt: when,
	}); err != nil {
		return fmt.Errorf("audit %s: %w", action, err)
	}
	return nil
}

func toPerson(row queries.Person) *people.Person {
	return people.Rehydrate(people.State{
		ID: row.ID, Email: row.Email, Role: people.Role(textOrEmpty(row.Role)),
		PasswordHash: textOrEmpty(row.PasswordHash),
		PasswordLink: people.PasswordLink{
			Hash: textOrEmpty(row.PasswordLinkHash), ExpiresAt: timeOrZero(row.PasswordLinkExpiresAt),
		},
		FailedSignIns: int(row.FailedSignIns), LockedUntil: timeOrZero(row.LockedUntil),
		AddedAt: row.AddedAt.UTC(), RemovedAt: timeOrZero(row.RemovedAt),
	})
}

// nullText maps an empty string to SQL NULL.
func nullText(text string) *string {
	if text == "" {
		return nil
	}
	return &text
}

// textOrEmpty maps SQL NULL to an empty string.
func textOrEmpty(text *string) string {
	if text == nil {
		return ""
	}
	return *text
}
