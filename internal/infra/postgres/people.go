package postgres

import (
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
	personAddedAction   = "person.added"
	signedInAction      = "person.signed_in"
	signInRefusedAction = "person.sign_in_refused"
)

var (
	_ peopleadmin.Repository = (*Repository)(nil)
	_ signin.Repository      = (*Repository)(nil)
)

// AddPerson saves a new person; a used email is ErrEmailTaken.
func (r *Repository) AddPerson(ctx context.Context, person *people.Person, actor string) error {
	return r.inTx(ctx, func(query *queries.Queries) error {
		state := person.State()
		err := query.InsertPerson(ctx, queries.InsertPersonParams{
			ID: state.ID, Email: state.Email, Role: string(state.Role), AddedAt: state.AddedAt,
		})
		if isCode(err, uniqueViolation) {
			return peopleadmin.ErrEmailTaken
		}
		if err != nil {
			return fmt.Errorf("insert person %s: %w", state.ID, err)
		}
		return auditPerson(ctx, query, person, actor, personAddedAction, state.AddedAt)
	})
}

// UpdatePerson locks the person, applies change, saves and audits it. The
// sessions of someone it removes are ended.
func (r *Repository) UpdatePerson(
	ctx context.Context, id, actor, action string, when time.Time, change func(*people.Person) error,
) (*people.Person, error) {
	var person *people.Person
	err := r.inTx(ctx, func(query *queries.Queries) error {
		row, err := query.PersonForUpdate(ctx, id)
		if err != nil {
			return notFound(err, peopleadmin.ErrPersonNotFound, "load person "+id)
		}
		person = toPerson(row)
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
		return auditPerson(ctx, query, person, actor, action, when)
	})
	if err != nil {
		return nil, err
	}
	return person, nil
}

// People lists everyone who has access, by email.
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

// SignIn finds and locks the person account belongs to, has them accept it,
// and saves them with their new session. Sessions that have run out are
// cleared on the way.
func (r *Repository) SignIn(
	ctx context.Context, account people.SignedInAccount, session signin.SavedSession,
) (*people.Person, error) {
	var person *people.Person
	err := r.inTx(ctx, func(query *queries.Queries) error {
		row, err := query.PersonSigningInForUpdate(ctx, queries.PersonSigningInForUpdateParams{
			Issuer: account.Issuer, Subject: account.Subject, Email: people.NormalizeEmail(account.Email),
		})
		if err != nil {
			return notFound(err, signin.ErrNotAdded, "find who is signing in")
		}
		person = toPerson(row)
		if err := person.SignIn(account); err != nil {
			return err
		}
		if err := savePerson(ctx, query, person); err != nil {
			return err
		}
		if err := query.DeleteExpiredSessions(ctx, session.CreatedAt); err != nil {
			return fmt.Errorf("clear expired sessions: %w", err)
		}
		if err := query.InsertSession(ctx, queries.InsertSessionParams{
			TokenHash: session.TokenHash, PersonID: person.ID(),
			CreatedAt: session.CreatedAt, ExpiresAt: session.ExpiresAt,
		}); err != nil {
			return fmt.Errorf("insert session: %w", err)
		}
		return auditPerson(ctx, query, person, person.Email(), signedInAction, session.CreatedAt)
	})
	if err != nil {
		return nil, err
	}
	return person, nil
}

// RecordRefusedSignIn audits an account that may not use the console.
func (r *Repository) RecordRefusedSignIn(ctx context.Context, email, reason string, when time.Time) error {
	if err := queries.New(r.pool).InsertAuditEvent(ctx, queries.InsertAuditEventParams{
		Actor: email, Action: signInRefusedAction, Detail: &reason, OccurredAt: when,
	}); err != nil {
		return fmt.Errorf("audit refused sign-in: %w", err)
	}
	return nil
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
		ID: state.ID, Role: string(state.Role), RemovedAt: nullTime(state.RemovedAt),
		AccountIssuer: nullText(state.Account.Issuer), AccountSubject: nullText(state.Account.Subject),
	}); err != nil {
		return fmt.Errorf("update person %s: %w", state.ID, err)
	}
	return nil
}

// auditPerson records an action on person, with the role they have after it.
func auditPerson(
	ctx context.Context, query *queries.Queries, person *people.Person, actor, action string, when time.Time,
) error {
	id, role := person.ID(), string(person.Role())
	if err := query.InsertAuditEvent(ctx, queries.InsertAuditEventParams{
		Actor: actor, Action: action, SubjectID: &id, Detail: &role, OccurredAt: when,
	}); err != nil {
		return fmt.Errorf("audit %s: %w", action, err)
	}
	return nil
}

func toPerson(row queries.Person) *people.Person {
	return people.Rehydrate(people.State{
		ID: row.ID, Email: row.Email, Role: people.Role(row.Role),
		Account: people.CompanyAccount{Issuer: textOrEmpty(row.AccountIssuer), Subject: textOrEmpty(row.AccountSubject)},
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
