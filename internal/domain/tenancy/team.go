// Package tenancy holds who may use the gateway: teams, with their rate
// limits and monthly budgets, and the API keys issued to them. Teams and
// keys are separate aggregates; a key refers to its team by ID. Every change
// records a domain event (events.go), which the app layer saves with the
// change and publishes.
package tenancy

import (
	"errors"
	"fmt"
	"regexp"
	"time"
)

const (
	// MaxRPS is the highest rate limit a team may have, in requests per second.
	MaxRPS = 10_000
	// MaxBurst is the largest burst a team may have, in requests.
	MaxBurst = 20_000
	// maxNameLength is the longest team name, in bytes.
	maxNameLength = 100
)

// Validation and state errors, wrapped with the field they concern.
var (
	ErrInvalidSlug   = errors.New("must be 3-40 characters: lowercase letters, digits and hyphens, starting with a letter")
	ErrInvalidName   = errors.New("must be 1-100 characters")
	ErrInvalidRate   = errors.New("must be between 1 and 10000")
	ErrInvalidBurst  = errors.New("must be at least rps and at most 20000")
	ErrInvalidBudget = errors.New("must not be negative")
	ErrMissingID     = errors.New("id is required")
	ErrTeamArchived  = errors.New("team is archived")
)

// slugPattern is a team slug: what the API and logs call the team.
var slugPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{2,39}$`)

// Limits is a team's rate limit: a token bucket refilled at RPS requests
// per second, holding at most Burst.
type Limits struct {
	RPS   int
	Burst int
}

// Team is a group of callers sharing rate limits and a monthly budget.
// Create one with NewTeam; load one with RehydrateTeam.
type Team struct {
	recorder

	id           string
	slug         string
	name         string
	limits       Limits
	budgetMicros int64
	createdAt    time.Time
	archivedAt   time.Time // zero while active
}

// TeamState is a team as stored, for RehydrateTeam.
type TeamState struct {
	ID           string
	Slug         string
	Name         string
	Limits       Limits
	BudgetMicros int64
	CreatedAt    time.Time
	ArchivedAt   time.Time // zero while active
}

// NewTeam creates a team and records TeamCreated. budgetMicros is the
// monthly budget in micro-dollars (1 USD = 1,000,000); 0 means none may be
// spent. It reports every invalid field.
func NewTeam(id, slug, name string, limits Limits, budgetMicros int64, now time.Time) (*Team, error) {
	var errs []error
	if id == "" {
		errs = append(errs, ErrMissingID)
	}
	if !slugPattern.MatchString(slug) {
		errs = append(errs, fmt.Errorf("slug: %w", ErrInvalidSlug))
	}
	if name == "" || len(name) > maxNameLength {
		errs = append(errs, fmt.Errorf("name: %w", ErrInvalidName))
	}
	errs = append(errs, limits.validate()...)
	if budgetMicros < 0 {
		errs = append(errs, fmt.Errorf("budget_micros: %w", ErrInvalidBudget))
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	team := &Team{
		id: id, slug: slug, name: name, limits: limits, budgetMicros: budgetMicros, createdAt: now.UTC(),
	}
	team.record(TeamCreated{
		TeamID: id, Slug: slug, Name: name, Limits: limits, BudgetMicros: budgetMicros, At: team.createdAt,
	})
	return team, nil
}

// RehydrateTeam restores a stored team. It records no event and runs no
// creation rules: the state was valid when it was saved.
func RehydrateTeam(state TeamState) *Team {
	return &Team{
		id: state.ID, slug: state.Slug, name: state.Name, limits: state.Limits,
		budgetMicros: state.BudgetMicros, createdAt: state.CreatedAt, archivedAt: state.ArchivedAt,
	}
}

// ID is the team's unique ID.
func (t *Team) ID() string { return t.id }

// Slug is the team's short name, unique across teams.
func (t *Team) Slug() string { return t.slug }

// Name is the team's display name.
func (t *Team) Name() string { return t.name }

// Limits is the team's rate limit.
func (t *Team) Limits() Limits { return t.limits }

// BudgetMicros is the team's monthly budget, in micro-dollars.
func (t *Team) BudgetMicros() int64 { return t.budgetMicros }

// CreatedAt is when the team was created, in UTC.
func (t *Team) CreatedAt() time.Time { return t.createdAt }

// ArchivedAt is when the team was archived; zero while it is active.
func (t *Team) ArchivedAt() time.Time { return t.archivedAt }

// Archived reports whether the team is archived.
func (t *Team) Archived() bool { return !t.archivedAt.IsZero() }

// State returns the team's state, for saving.
func (t *Team) State() TeamState {
	return TeamState{
		ID: t.id, Slug: t.slug, Name: t.name, Limits: t.limits, BudgetMicros: t.budgetMicros,
		CreatedAt: t.createdAt, ArchivedAt: t.archivedAt,
	}
}

// UpdateLimits sets new rate limits and records TeamLimitsChanged. An
// archived team cannot change.
func (t *Team) UpdateLimits(limits Limits, now time.Time) error {
	if t.Archived() {
		return ErrTeamArchived
	}
	if err := errors.Join(limits.validate()...); err != nil {
		return err
	}
	t.limits = limits
	t.record(TeamLimitsChanged{TeamID: t.id, Limits: limits, At: now.UTC()})
	return nil
}

// SetBudget sets a new monthly budget, in micro-dollars, and records
// TeamBudgetChanged. An archived team cannot change.
func (t *Team) SetBudget(budgetMicros int64, now time.Time) error {
	if t.Archived() {
		return ErrTeamArchived
	}
	if budgetMicros < 0 {
		return fmt.Errorf("budget_micros: %w", ErrInvalidBudget)
	}
	t.budgetMicros = budgetMicros
	t.record(TeamBudgetChanged{TeamID: t.id, BudgetMicros: budgetMicros, At: now.UTC()})
	return nil
}

// Archive archives the team and records TeamArchived. Archiving twice
// returns ErrTeamArchived.
func (t *Team) Archive(now time.Time) error {
	if t.Archived() {
		return ErrTeamArchived
	}
	t.archivedAt = now.UTC()
	t.record(TeamArchived{TeamID: t.id, At: t.archivedAt})
	return nil
}

// validate reports every invalid limit.
func (l Limits) validate() []error {
	var errs []error
	if l.RPS < 1 || l.RPS > MaxRPS {
		errs = append(errs, fmt.Errorf("rps: %w", ErrInvalidRate))
	}
	if l.Burst < l.RPS || l.Burst > MaxBurst {
		errs = append(errs, fmt.Errorf("burst: %w", ErrInvalidBurst))
	}
	return errs
}
