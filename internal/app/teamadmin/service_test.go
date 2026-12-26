package teamadmin

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/switchyard-hq/team-manager/internal/domain/tenancy"
)

var testNow = time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC) //nolint:gochecknoglobals // a fixed clock for tests

// memoryStore keeps teams and keys in maps, like a repository: updates work
// on a copy and are saved only when the change succeeds, and each write
// keeps the events it saved and the actor.
type memoryStore struct {
	teams  map[string]tenancy.TeamState
	keys   map[string]tenancy.KeyState
	order  []string
	events []tenancy.Event
	actors []string
	err    error // returned by every call when set
}

func newMemoryStore() *memoryStore {
	return &memoryStore{teams: map[string]tenancy.TeamState{}, keys: map[string]tenancy.KeyState{}}
}

func (m *memoryStore) AddTeam(_ context.Context, team *tenancy.Team, actor string) error {
	if m.err != nil {
		return m.err
	}
	for _, existing := range m.teams {
		if existing.Slug == team.Slug() {
			return ErrSlugTaken
		}
	}
	m.teams[team.ID()] = team.State()
	m.order = append(m.order, team.ID())
	m.saved(team.PullEvents(), actor)
	return nil
}

func (m *memoryStore) UpdateTeam(
	_ context.Context, id, actor string, change func(*tenancy.Team) error,
) (*tenancy.Team, error) {
	state, ok := m.teams[id]
	if !ok {
		return nil, ErrTeamNotFound
	}
	team := tenancy.RehydrateTeam(state)
	if err := change(team); err != nil {
		return nil, err
	}
	m.teams[id] = team.State()
	m.saved(team.PullEvents(), actor)
	return team, nil
}

func (m *memoryStore) Team(_ context.Context, id string) (*tenancy.Team, error) {
	if m.err != nil {
		return nil, m.err
	}
	state, ok := m.teams[id]
	if !ok {
		return nil, ErrTeamNotFound
	}
	return tenancy.RehydrateTeam(state), nil
}

func (m *memoryStore) Teams(context.Context) ([]*tenancy.Team, error) {
	if m.err != nil {
		return nil, m.err
	}
	teams := make([]*tenancy.Team, 0, len(m.order))
	for _, id := range m.order {
		teams = append(teams, tenancy.RehydrateTeam(m.teams[id]))
	}
	return teams, nil
}

func (m *memoryStore) AddKey(_ context.Context, key *tenancy.APIKey, actor string) error {
	if m.err != nil {
		return m.err
	}
	m.keys[key.ID()] = key.State()
	m.saved(key.PullEvents(), actor)
	return nil
}

func (m *memoryStore) UpdateKey(
	_ context.Context, id, actor string, change func(*tenancy.APIKey) error,
) (*tenancy.APIKey, error) {
	state, ok := m.keys[id]
	if !ok {
		return nil, ErrKeyNotFound
	}
	key := tenancy.RehydrateKey(state)
	if err := change(key); err != nil {
		return nil, err
	}
	m.keys[id] = key.State()
	m.saved(key.PullEvents(), actor)
	return key, nil
}

func (m *memoryStore) Keys(_ context.Context, teamID string) ([]*tenancy.APIKey, error) {
	var keys []*tenancy.APIKey
	for _, state := range m.keys {
		if state.TeamID == teamID {
			keys = append(keys, tenancy.RehydrateKey(state))
		}
	}
	return keys, nil
}

func (m *memoryStore) saved(events []tenancy.Event, actor string) {
	m.events = append(m.events, events...)
	m.actors = append(m.actors, actor)
}

func (m *memoryStore) eventNames() []string {
	names := make([]string, 0, len(m.events))
	for _, event := range m.events {
		names = append(names, event.EventName())
	}
	return names
}

func newTestService(store *memoryStore) *Service {
	next := 0
	newID := func() string {
		next++
		return fmt.Sprintf("id-%d", next)
	}
	return NewService(store, store, func() time.Time { return testNow }, newID, rand.Reader)
}

var supportTeam = NewTeam{ //nolint:gochecknoglobals // shared test input
	Slug: "support-assist", Name: "Support Assist", Limits: tenancy.Limits{RPS: 20, Burst: 40}, BudgetMicros: 300_000_000,
}

func TestService_CreateTeam(t *testing.T) {
	t.Parallel()
	store := newMemoryStore()
	service := newTestService(store)

	team, err := service.CreateTeam(t.Context(), "admin", supportTeam)
	require.NoError(t, err)
	assert.Equal(t, "id-1", team.ID())
	assert.Equal(t, testNow, team.CreatedAt())
	assert.Equal(t, []string{"team.created"}, store.eventNames())
	assert.Equal(t, []string{"admin"}, store.actors)

	_, err = service.CreateTeam(t.Context(), "admin", supportTeam)
	require.ErrorIs(t, err, ErrSlugTaken)

	_, err = service.CreateTeam(t.Context(), "admin", NewTeam{Slug: "X"})
	require.ErrorIs(t, err, tenancy.ErrInvalidSlug)
	require.ErrorIs(t, err, tenancy.ErrInvalidName)
}

func TestService_UpdateTeam(t *testing.T) {
	t.Parallel()
	store := newMemoryStore()
	service := newTestService(store)
	team, err := service.CreateTeam(t.Context(), "admin", supportTeam)
	require.NoError(t, err)

	limits := tenancy.Limits{RPS: 50, Burst: 100}
	budget := int64(0)
	updated, err := service.UpdateTeam(t.Context(), "ops", team.ID(), TeamChanges{Limits: &limits, BudgetMicros: &budget})
	require.NoError(t, err)
	assert.Equal(t, limits, updated.Limits())
	assert.Equal(t, int64(0), updated.BudgetMicros())
	assert.Equal(t, []string{"team.created", "team.limits_changed", "team.budget_changed"}, store.eventNames())

	_, err = service.UpdateTeam(t.Context(), "ops", team.ID(), TeamChanges{})
	require.ErrorIs(t, err, ErrNoChanges)
	_, err = service.UpdateTeam(t.Context(), "ops", "missing", TeamChanges{Limits: &limits})
	require.ErrorIs(t, err, ErrTeamNotFound)

	bad := tenancy.Limits{RPS: 0, Burst: 0}
	_, err = service.UpdateTeam(t.Context(), "ops", team.ID(), TeamChanges{Limits: &bad, BudgetMicros: &budget})
	require.ErrorIs(t, err, tenancy.ErrInvalidRate)
	stored, err := service.Team(t.Context(), team.ID())
	require.NoError(t, err)
	assert.Equal(t, limits, stored.Limits(), "a failed change saves nothing")
}

func TestService_ArchivedTeamGetsNoKeys(t *testing.T) {
	t.Parallel()
	store := newMemoryStore()
	service := newTestService(store)
	team, err := service.CreateTeam(t.Context(), "admin", supportTeam)
	require.NoError(t, err)

	archived, err := service.ArchiveTeam(t.Context(), "admin", team.ID())
	require.NoError(t, err)
	assert.True(t, archived.Archived())

	_, err = service.ArchiveTeam(t.Context(), "admin", team.ID())
	require.ErrorIs(t, err, tenancy.ErrTeamArchived)
	_, err = service.IssueKey(t.Context(), "admin", team.ID(), "ci", time.Time{})
	require.ErrorIs(t, err, tenancy.ErrTeamArchived)
}

func TestService_IssueAndRevokeKey(t *testing.T) {
	t.Parallel()
	store := newMemoryStore()
	service := newTestService(store)
	team, err := service.CreateTeam(t.Context(), "admin", supportTeam)
	require.NoError(t, err)

	issued, err := service.IssueKey(t.Context(), "admin", team.ID(), "ci", time.Time{})
	require.NoError(t, err)
	assert.Equal(t, tenancy.HashKey(issued.Plaintext), issued.Key.Hash())
	assert.Equal(t, team.ID(), issued.Key.TeamID())

	keys, err := service.Keys(t.Context(), team.ID())
	require.NoError(t, err)
	require.Len(t, keys, 1)
	assert.Equal(t, issued.Key.ID(), keys[0].ID())

	revoked, err := service.RevokeKey(t.Context(), "admin", issued.Key.ID())
	require.NoError(t, err)
	assert.False(t, revoked.Active(testNow))
	_, err = service.RevokeKey(t.Context(), "admin", issued.Key.ID())
	require.ErrorIs(t, err, tenancy.ErrAlreadyRevoked)
	_, err = service.RevokeKey(t.Context(), "admin", "missing")
	require.ErrorIs(t, err, ErrKeyNotFound)
	assert.Equal(t, []string{"team.created", "key.issued", "key.revoked"}, store.eventNames())
}

func TestService_IssueKeyErrors(t *testing.T) {
	t.Parallel()
	store := newMemoryStore()
	service := newTestService(store)
	_, err := service.IssueKey(t.Context(), "admin", "missing", "ci", time.Time{})
	require.ErrorIs(t, err, ErrTeamNotFound)
	_, err = service.Keys(t.Context(), "missing")
	require.ErrorIs(t, err, ErrTeamNotFound)

	team, err := service.CreateTeam(t.Context(), "admin", supportTeam)
	require.NoError(t, err)
	_, err = service.IssueKey(t.Context(), "admin", team.ID(), "ci", testNow.Add(-time.Hour))
	require.ErrorIs(t, err, tenancy.ErrInvalidExpiry)

	broken := NewService(store, store, func() time.Time { return testNow }, func() string { return "k" },
		bytes.NewReader(nil))
	_, err = broken.IssueKey(t.Context(), "admin", team.ID(), "ci", time.Time{})
	require.Error(t, err)

	store.err = errors.New("database down")
	_, err = service.Teams(t.Context())
	require.ErrorIs(t, err, store.err)
	_, err = service.Team(t.Context(), team.ID())
	require.ErrorIs(t, err, store.err)
}

func TestService_TeamsInCreationOrder(t *testing.T) {
	t.Parallel()
	service := newTestService(newMemoryStore())
	for _, slug := range []string{"alpha", "bravo"} {
		_, err := service.CreateTeam(t.Context(), "admin", NewTeam{
			Slug: slug, Name: slug, Limits: tenancy.Limits{RPS: 1, Burst: 1},
		})
		require.NoError(t, err)
	}
	teams, err := service.Teams(t.Context())
	require.NoError(t, err)
	require.Len(t, teams, 2)
	assert.Equal(t, "alpha", teams[0].Slug())
	assert.Equal(t, "bravo", teams[1].Slug())
}
