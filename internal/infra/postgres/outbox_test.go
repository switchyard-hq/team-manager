//go:build integration

package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/switchyard-hq/team-manager/internal/domain/tenancy"
)

func TestOutbox_RelayPublishesInOrderAndMarks(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	repository := NewRepository(pool)
	team := newTeam(t, "alpha")
	require.NoError(t, repository.AddTeam(t.Context(), team, "admin"))
	expiry := testNow.Add(time.Hour)
	key := newKey(t, team.ID(), expiry)
	require.NoError(t, repository.AddKey(t.Context(), key, "admin"))
	outbox := NewOutbox(pool, func() time.Time { return testNow })

	var got []OutboxMessage
	published, err := outbox.Relay(t.Context(), 10, func(_ context.Context, messages []OutboxMessage) error {
		got = messages
		return nil
	})
	require.NoError(t, err)
	assert.Equal(t, 2, published)
	require.Len(t, got, 2)
	assert.Equal(t, "team.created", got[0].EventType)
	assert.Equal(t, "key.issued", got[1].EventType)
	for _, message := range got {
		assert.Equal(t, TenancyTopic, message.Topic)
		assert.Equal(t, team.ID(), message.Key)
		assert.Equal(t, testNow, message.OccurredAt)
	}

	var issued map[string]any
	require.NoError(t, json.Unmarshal(got[1].Payload, &issued))
	assert.Equal(t, "key.issued", issued["type"])
	assert.Equal(t, key.ID(), issued["key_id"])
	assert.Equal(t, key.Prefix(), issued["prefix"])
	assert.Equal(t, expiry.Format(time.RFC3339), issued["expires_at"])
	assert.NotContains(t, string(got[1].Payload), key.Hash(), "the hash never leaves the database")

	published, err = outbox.Relay(t.Context(), 10, func(context.Context, []OutboxMessage) error {
		t.Error("nothing is left to publish")
		return nil
	})
	require.NoError(t, err)
	assert.Zero(t, published)
}

func TestOutbox_FailedPublishIsRetried(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	require.NoError(t, NewRepository(pool).AddTeam(t.Context(), newTeam(t, "alpha"), "admin"))
	outbox := NewOutbox(pool, time.Now)

	brokerDown := errors.New("broker down")
	_, err := outbox.Relay(t.Context(), 10, func(context.Context, []OutboxMessage) error { return brokerDown })
	require.ErrorIs(t, err, brokerDown)

	published, err := outbox.Relay(t.Context(), 10, func(context.Context, []OutboxMessage) error { return nil })
	require.NoError(t, err)
	assert.Equal(t, 1, published, "the message is still queued")
}

func TestOutbox_RelayTakesAtMostLimit(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	repository := NewRepository(pool)
	for _, slug := range []string{"alpha", "bravo", "charlie"} {
		require.NoError(t, repository.AddTeam(t.Context(), newTeam(t, slug), "admin"))
	}
	outbox := NewOutbox(pool, time.Now)
	noop := func(context.Context, []OutboxMessage) error { return nil }

	published, err := outbox.Relay(t.Context(), 2, noop)
	require.NoError(t, err)
	assert.Equal(t, 2, published)
	published, err = outbox.Relay(t.Context(), 2, noop)
	require.NoError(t, err)
	assert.Equal(t, 1, published)
}

func TestEncodeEvent_EveryEvent(t *testing.T) {
	t.Parallel()
	budget := int64(7)
	events := map[tenancy.Event]string{
		tenancy.TeamCreated{TeamID: "t", Slug: "s", BudgetMicros: budget}:                `"budget_micros":7`,
		tenancy.TeamLimitsChanged{TeamID: "t", Limits: tenancy.Limits{RPS: 3, Burst: 4}}: `"rps":3,"burst":4`,
		tenancy.TeamBudgetChanged{TeamID: "t", BudgetMicros: 0}:                          `"budget_micros":0`,
		tenancy.TeamArchived{TeamID: "t"}:                                                `"type":"team.archived"`,
		tenancy.KeyRevoked{TeamID: "t", KeyID: "k"}:                                      `"key_id":"k"`,
	}
	for event, want := range events {
		body, _, err := encodeEvent(event)
		require.NoError(t, err)
		assert.Contains(t, string(body), want, event.EventName())
	}
	_, subject, err := encodeEvent(tenancy.KeyRevoked{TeamID: "t", KeyID: "k"})
	require.NoError(t, err)
	assert.Equal(t, "k", subject)
}

func TestEncodeEvent_MatchesTheSchema(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "resources", "contracts", "events", "tenancy-event.v1.json"))
	require.NoError(t, err)
	document, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	require.NoError(t, err)
	compiler := jsonschema.NewCompiler()
	compiler.AssertFormat()
	require.NoError(t, compiler.AddResource("tenancy-event.v1.json", document))
	schema, err := compiler.Compile("tenancy-event.v1.json")
	require.NoError(t, err)

	teamID, keyID, expiry := uuid.NewString(), uuid.NewString(), testNow.Add(time.Hour)
	limits := tenancy.Limits{RPS: 20, Burst: 40}
	for _, event := range []tenancy.Event{
		tenancy.TeamCreated{TeamID: teamID, Slug: "alpha", Name: "Alpha", Limits: limits, BudgetMicros: 0, At: testNow},
		tenancy.TeamLimitsChanged{TeamID: teamID, Limits: limits, At: testNow},
		tenancy.TeamBudgetChanged{TeamID: teamID, BudgetMicros: 0, At: testNow},
		tenancy.TeamArchived{TeamID: teamID, At: testNow},
		tenancy.KeyIssued{KeyID: keyID, TeamID: teamID, Name: "ci", Prefix: "sk-sy-abcd", ExpiresAt: &expiry, At: testNow},
		tenancy.KeyIssued{KeyID: keyID, TeamID: teamID, Name: "ci", Prefix: "sk-sy-abcd", At: testNow},
		tenancy.KeyRevoked{KeyID: keyID, TeamID: teamID, At: testNow},
	} {
		body, _, err := encodeEvent(event)
		require.NoError(t, err)
		value, err := jsonschema.UnmarshalJSON(bytes.NewReader(body))
		require.NoError(t, err)
		assert.NoError(t, schema.Validate(value), event.EventName())
	}
}
