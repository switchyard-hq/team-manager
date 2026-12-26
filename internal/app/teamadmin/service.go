// Package teamadmin is team-manager's use case: operators create teams,
// change their limits and budgets, archive them, and issue and revoke their
// API keys. Each change goes through the tenancy aggregates, so their rules
// hold, and is saved by a repository together with the domain events it
// recorded and an audit entry naming the actor.
package teamadmin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/switchyard-hq/team-manager/internal/domain/tenancy"
)

// Outcomes the repositories report and the service passes on.
var (
	ErrTeamNotFound = errors.New("team not found")
	ErrKeyNotFound  = errors.New("api key not found")
	ErrSlugTaken    = errors.New("slug is already taken")
	ErrNoChanges    = errors.New("no changes given")
)

// TeamRepository stores teams. Writes save the team's recorded events and
// an audit entry for actor in the same transaction as the change.
type TeamRepository interface {
	// AddTeam saves a new team; a used slug returns ErrSlugTaken.
	AddTeam(ctx context.Context, team *tenancy.Team, actor string) error
	// UpdateTeam loads the team, applies change and saves the result in
	// one transaction. A missing team returns ErrTeamNotFound.
	UpdateTeam(ctx context.Context, id, actor string, change func(*tenancy.Team) error) (*tenancy.Team, error)
	// Team returns one team, or ErrTeamNotFound.
	Team(ctx context.Context, id string) (*tenancy.Team, error)
	// Teams returns every team, oldest first.
	Teams(ctx context.Context) ([]*tenancy.Team, error)
}

// KeyRepository stores API keys, with the same guarantees as TeamRepository.
type KeyRepository interface {
	// AddKey saves a new key.
	AddKey(ctx context.Context, key *tenancy.APIKey, actor string) error
	// UpdateKey loads the key, applies change and saves the result in one
	// transaction. A missing key returns ErrKeyNotFound.
	UpdateKey(ctx context.Context, id, actor string, change func(*tenancy.APIKey) error) (*tenancy.APIKey, error)
	// Keys returns a team's keys, oldest first.
	Keys(ctx context.Context, teamID string) ([]*tenancy.APIKey, error)
}

// Service runs the admin use cases. Create one with NewService.
type Service struct {
	teams  TeamRepository
	keys   KeyRepository
	now    func() time.Time
	newID  func() string
	random io.Reader
}

// NewTeam is what an operator gives to create a team.
type NewTeam struct {
	Slug         string
	Name         string
	Limits       tenancy.Limits
	BudgetMicros int64
}

// TeamChanges are the fields an update changes; nil fields stay as they are.
type TeamChanges struct {
	Limits       *tenancy.Limits
	BudgetMicros *int64
}

// IssuedKey is a new key and its plaintext, shown to the caller once.
type IssuedKey struct {
	Key       *tenancy.APIKey
	Plaintext string
}

// NewService builds the service. now is the clock, newID makes unique IDs
// and random supplies key bytes (crypto/rand.Reader outside tests).
func NewService(teams TeamRepository, keys KeyRepository, now func() time.Time, newID func() string,
	random io.Reader,
) *Service {
	return &Service{teams: teams, keys: keys, now: now, newID: newID, random: random}
}

// CreateTeam creates a team.
func (s *Service) CreateTeam(ctx context.Context, actor string, input NewTeam) (*tenancy.Team, error) {
	team, err := tenancy.NewTeam(s.newID(), input.Slug, input.Name, input.Limits, input.BudgetMicros, s.now())
	if err != nil {
		return nil, fmt.Errorf("create team: %w", err)
	}
	if err := s.teams.AddTeam(ctx, team, actor); err != nil {
		return nil, fmt.Errorf("create team %s: %w", input.Slug, err)
	}
	return team, nil
}

// UpdateTeam changes a team's limits, budget, or both.
func (s *Service) UpdateTeam(ctx context.Context, actor, id string, changes TeamChanges) (*tenancy.Team, error) {
	if changes.Limits == nil && changes.BudgetMicros == nil {
		return nil, ErrNoChanges
	}
	now := s.now()
	team, err := s.teams.UpdateTeam(ctx, id, actor, func(team *tenancy.Team) error {
		if changes.Limits != nil {
			if err := team.UpdateLimits(*changes.Limits, now); err != nil {
				return err
			}
		}
		if changes.BudgetMicros != nil {
			return team.SetBudget(*changes.BudgetMicros, now)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("update team %s: %w", id, err)
	}
	return team, nil
}

// ArchiveTeam archives a team; its keys stop working.
func (s *Service) ArchiveTeam(ctx context.Context, actor, id string) (*tenancy.Team, error) {
	now := s.now()
	team, err := s.teams.UpdateTeam(ctx, id, actor, func(team *tenancy.Team) error {
		return team.Archive(now)
	})
	if err != nil {
		return nil, fmt.Errorf("archive team %s: %w", id, err)
	}
	return team, nil
}

// Team returns one team.
func (s *Service) Team(ctx context.Context, id string) (*tenancy.Team, error) {
	team, err := s.teams.Team(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("team %s: %w", id, err)
	}
	return team, nil
}

// Teams returns every team.
func (s *Service) Teams(ctx context.Context) ([]*tenancy.Team, error) {
	teams, err := s.teams.Teams(ctx)
	if err != nil {
		return nil, fmt.Errorf("list teams: %w", err)
	}
	return teams, nil
}

// IssueKey issues a key to an active team. A zero expiresAt means the key
// never expires.
func (s *Service) IssueKey(ctx context.Context, actor, teamID, name string, expiresAt time.Time) (IssuedKey, error) {
	team, err := s.teams.Team(ctx, teamID)
	if err != nil {
		return IssuedKey{}, fmt.Errorf("issue key for team %s: %w", teamID, err)
	}
	if team.Archived() {
		return IssuedKey{}, fmt.Errorf("issue key for team %s: %w", teamID, tenancy.ErrTeamArchived)
	}
	key, plaintext, err := tenancy.GenerateKey(s.newID(), teamID, name, s.now(), expiresAt, s.random)
	if err != nil {
		return IssuedKey{}, fmt.Errorf("issue key for team %s: %w", teamID, err)
	}
	if err := s.keys.AddKey(ctx, key, actor); err != nil {
		return IssuedKey{}, fmt.Errorf("issue key for team %s: %w", teamID, err)
	}
	return IssuedKey{Key: key, Plaintext: plaintext}, nil
}

// RevokeKey revokes a key.
func (s *Service) RevokeKey(ctx context.Context, actor, id string) (*tenancy.APIKey, error) {
	now := s.now()
	key, err := s.keys.UpdateKey(ctx, id, actor, func(key *tenancy.APIKey) error {
		return key.Revoke(now)
	})
	if err != nil {
		return nil, fmt.Errorf("revoke key %s: %w", id, err)
	}
	return key, nil
}

// Keys returns a team's keys.
func (s *Service) Keys(ctx context.Context, teamID string) ([]*tenancy.APIKey, error) {
	if _, err := s.teams.Team(ctx, teamID); err != nil {
		return nil, fmt.Errorf("list keys of team %s: %w", teamID, err)
	}
	keys, err := s.keys.Keys(ctx, teamID)
	if err != nil {
		return nil, fmt.Errorf("list keys of team %s: %w", teamID, err)
	}
	return keys, nil
}
