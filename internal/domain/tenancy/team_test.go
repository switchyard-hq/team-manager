package tenancy

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var testNow = time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC) //nolint:gochecknoglobals // a fixed clock for tests

func newTestTeam(t *testing.T) *Team {
	t.Helper()
	team, err := NewTeam("team-1", "support-assist", "Support Assist", Limits{RPS: 20, Burst: 40}, 300_000_000, testNow)
	require.NoError(t, err)
	return team
}

func TestNewTeam_RecordsTeamCreated(t *testing.T) {
	t.Parallel()
	team := newTestTeam(t)
	assert.Equal(t, "support-assist", team.Slug())
	assert.Equal(t, Limits{RPS: 20, Burst: 40}, team.Limits())
	assert.Equal(t, int64(300_000_000), team.BudgetMicros())
	assert.False(t, team.Archived())
	assert.Equal(t, []Event{TeamCreated{
		TeamID: "team-1", Slug: "support-assist", Name: "Support Assist",
		Limits: Limits{RPS: 20, Burst: 40}, BudgetMicros: 300_000_000, At: testNow,
	}}, team.PullEvents())
	assert.Empty(t, team.PullEvents(), "events are pulled once")
}

func TestNewTeam_Validation(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		id, slug, name string
		limits         Limits
		budget         int64
		want           []error
	}{
		"slug too short":   {"t", "ab", "n", Limits{1, 1}, 0, []error{ErrInvalidSlug}},
		"slug uppercase":   {"t", "Support", "n", Limits{1, 1}, 0, []error{ErrInvalidSlug}},
		"slug digit first": {"t", "1team", "n", Limits{1, 1}, 0, []error{ErrInvalidSlug}},
		"no name":          {"t", "team", "", Limits{1, 1}, 0, []error{ErrInvalidName}},
		"zero rps":         {"t", "team", "n", Limits{0, 1}, 0, []error{ErrInvalidRate}},
		"rps too high":     {"t", "team", "n", Limits{MaxRPS + 1, MaxBurst}, 0, []error{ErrInvalidRate}},
		"burst below rps":  {"t", "team", "n", Limits{10, 5}, 0, []error{ErrInvalidBurst}},
		"negative budget":  {"t", "team", "n", Limits{1, 1}, -1, []error{ErrInvalidBudget}},
		"no id":            {"", "team", "n", Limits{1, 1}, 0, []error{ErrMissingID}},
		"every problem": {
			"", "X", "",
			Limits{0, 0},
			-1,
			[]error{ErrMissingID, ErrInvalidSlug, ErrInvalidName, ErrInvalidRate, ErrInvalidBudget},
		},
	}
	for name, testCase := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			team, err := NewTeam(testCase.id, testCase.slug, testCase.name, testCase.limits, testCase.budget, testNow)
			require.Error(t, err)
			assert.Nil(t, team)
			for _, want := range testCase.want {
				assert.ErrorIs(t, err, want)
			}
		})
	}
}

func TestTeam_UpdateLimits(t *testing.T) {
	t.Parallel()
	team := newTestTeam(t)
	team.PullEvents()
	later := testNow.Add(time.Hour)

	require.NoError(t, team.UpdateLimits(Limits{RPS: 50, Burst: 100}, later))
	assert.Equal(t, Limits{RPS: 50, Burst: 100}, team.Limits())
	assert.Equal(t, []Event{TeamLimitsChanged{TeamID: "team-1", Limits: Limits{RPS: 50, Burst: 100}, At: later}},
		team.PullEvents())

	require.ErrorIs(t, team.UpdateLimits(Limits{RPS: 0, Burst: 0}, later), ErrInvalidRate)
	assert.Equal(t, Limits{RPS: 50, Burst: 100}, team.Limits(), "invalid limits change nothing")
	assert.Empty(t, team.PullEvents())
}

func TestTeam_SetBudget(t *testing.T) {
	t.Parallel()
	team := newTestTeam(t)
	team.PullEvents()

	require.NoError(t, team.SetBudget(0, testNow))
	assert.Equal(t, int64(0), team.BudgetMicros())
	assert.Equal(t, []Event{TeamBudgetChanged{TeamID: "team-1", BudgetMicros: 0, At: testNow}}, team.PullEvents())
	require.ErrorIs(t, team.SetBudget(-5, testNow), ErrInvalidBudget)
}

func TestTeam_ArchivedTeamCannotChange(t *testing.T) {
	t.Parallel()
	team := newTestTeam(t)
	team.PullEvents()

	require.NoError(t, team.Archive(testNow))
	assert.True(t, team.Archived())
	assert.Equal(t, testNow, team.ArchivedAt())
	assert.Equal(t, []Event{TeamArchived{TeamID: "team-1", At: testNow}}, team.PullEvents())

	require.ErrorIs(t, team.Archive(testNow), ErrTeamArchived)
	require.ErrorIs(t, team.UpdateLimits(Limits{RPS: 1, Burst: 1}, testNow), ErrTeamArchived)
	require.ErrorIs(t, team.SetBudget(1, testNow), ErrTeamArchived)
	assert.Empty(t, team.PullEvents())
}

func TestRehydrateTeam_RestoresStateWithoutEvents(t *testing.T) {
	t.Parallel()
	state := newTestTeam(t).State()
	state.ArchivedAt = testNow

	team := RehydrateTeam(state)
	assert.Equal(t, state, team.State())
	assert.True(t, team.Archived())
	assert.Empty(t, team.PullEvents())
}

func TestEvents_NameTheirTeam(t *testing.T) {
	t.Parallel()
	expiry := testNow.Add(time.Hour)
	events := map[string]Event{
		"team.created":        TeamCreated{TeamID: "t", At: testNow},
		"team.limits_changed": TeamLimitsChanged{TeamID: "t", At: testNow},
		"team.budget_changed": TeamBudgetChanged{TeamID: "t", At: testNow},
		"team.archived":       TeamArchived{TeamID: "t", At: testNow},
		"key.issued":          KeyIssued{KeyID: "k", TeamID: "t", ExpiresAt: &expiry, At: testNow},
		"key.revoked":         KeyRevoked{KeyID: "k", TeamID: "t", At: testNow},
	}
	for name, event := range events {
		assert.Equal(t, name, event.EventName())
		assert.Equal(t, "t", event.AggregateID(), name)
		assert.Equal(t, testNow, event.OccurredAt(), name)
	}
}
