//go:build e2e

package main_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kgo"
)

// published reads the tenancy topic until it has seen events of every type
// in want for the given team (the record key), and returns them by type.
func published(t *testing.T, teamID string, want ...string) map[string]map[string]any {
	t.Helper()
	consumer, err := kgo.NewClient(kgo.SeedBrokers(kafkaBroker), kgo.ConsumeTopics(tenancyTopic),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	require.NoError(t, err)
	defer consumer.Close()
	ctx, cancel := context.WithTimeout(t.Context(), eventWait)
	defer cancel()

	events := map[string]map[string]any{}
	for len(events) < len(want) {
		fetches := consumer.PollFetches(ctx)
		require.NoError(t, ctx.Err(), "events seen so far: %v", events)
		fetches.EachRecord(func(record *kgo.Record) {
			if string(record.Key) != teamID {
				return
			}
			var payload map[string]any
			require.NoError(t, json.Unmarshal(record.Value, &payload))
			require.Len(t, record.Headers, 1)
			assert.Equal(t, payload["type"], string(record.Headers[0].Value), "the header names the event")
			events[payload["type"].(string)] = payload
		})
	}
	for _, name := range want {
		require.Contains(t, events, name)
	}
	return events
}

// auditTrail lists the audit actions recorded for a team, oldest first.
func auditTrail(t *testing.T, pool *pgxpool.Pool, teamID string) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(),
		"SELECT action FROM audit_events WHERE team_id = $1 ORDER BY id", teamID)
	require.NoError(t, err)
	actions, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	return actions
}

// uniqueSlug returns a slug no other scenario uses.
func uniqueSlug(t *testing.T) string {
	t.Helper()
	return "e2e-" + uuid.NewString()[:8]
}

// createTeam creates a team with a unique slug and returns its ID.
func createTeam(t *testing.T, name, limits string) string {
	t.Helper()
	created := admin(t, http.MethodPost, "/admin/v1/teams",
		`{"slug":"`+uniqueSlug(t)+`","name":"`+name+`",`+limits+`}`)
	require.Equal(t, http.StatusCreated, created.code, created.body)
	return created.decoded(t)["id"].(string)
}

// TestTeams_Lifecycle is team-manager's golden flow: an operator creates a
// team, changes its limits, issues a key, revokes it and archives the team.
// Each step is checked in the API answer, in the database, and in the
// events published to Kafka.
func TestTeams_Lifecycle(t *testing.T) {
	t.Parallel()
	pool := openDatabase(t)
	slug := "e2e-" + uuid.NewString()[:8]

	created := admin(t, http.MethodPost, "/admin/v1/teams",
		`{"slug":"`+slug+`","name":"Support Assist","rps":20,"burst":40,"budget_micros":300000000}`)
	require.Equal(t, http.StatusCreated, created.code, created.body)
	teamID := created.decoded(t)["id"].(string)

	require.Equal(t, http.StatusOK, admin(t, http.MethodPatch, "/admin/v1/teams/"+teamID, `{"rps":50,"burst":100}`).code)
	require.Equal(t, http.StatusOK, admin(t, http.MethodPatch, "/admin/v1/teams/"+teamID, `{"budget_micros":0}`).code)

	issued := admin(t, http.MethodPost, "/admin/v1/teams/"+teamID+"/keys", `{"name":"ci"}`)
	require.Equal(t, http.StatusCreated, issued.code, issued.body)
	plaintext := issued.decoded(t)["key"].(string)
	keyID := issued.decoded(t)["id"].(string)

	require.Equal(t, http.StatusOK, admin(t, http.MethodPost, "/admin/v1/keys/"+keyID+"/revoke", "").code)
	archived := admin(t, http.MethodPost, "/admin/v1/teams/"+teamID+"/archive", "")
	require.Equal(t, http.StatusOK, archived.code)
	assert.NotEmpty(t, archived.decoded(t)["archived_at"])

	// The database holds the final state, the key only as its hash.
	var rps, burst int
	var budget int64
	var archivedAt *time.Time
	require.NoError(t, pool.QueryRow(t.Context(),
		"SELECT rate_limit_rps, rate_limit_burst, budget_micros, archived_at FROM teams WHERE id = $1", teamID).
		Scan(&rps, &burst, &budget, &archivedAt))
	assert.Equal(t, []int{50, 100}, []int{rps, burst})
	assert.Zero(t, budget, "no budget: a PATCH changes only the fields it names")
	assert.NotNil(t, archivedAt)
	var keyHash string
	var revokedAt *time.Time
	require.NoError(t, pool.QueryRow(t.Context(),
		"SELECT key_hash, revoked_at FROM api_keys WHERE id = $1", keyID).Scan(&keyHash, &revokedAt))
	sum := sha256.Sum256([]byte(plaintext))
	assert.Equal(t, hex.EncodeToString(sum[:]), keyHash)
	assert.NotNil(t, revokedAt)
	assert.Equal(t,
		[]string{"team.created", "team.limits_changed", "team.budget_changed", "key.issued", "key.revoked", "team.archived"},
		auditTrail(t, pool, teamID))

	// Every change was published, keyed by the team, and the outbox is drained.
	events := published(t, teamID,
		"team.created", "team.limits_changed", "team.budget_changed", "key.issued", "key.revoked", "team.archived")
	assert.Equal(t, slug, events["team.created"]["slug"])
	assert.InDelta(t, 50, events["team.limits_changed"]["rps"], 0)
	assert.Equal(t, keyID, events["key.issued"]["key_id"])
	assert.NotContains(t, fmt.Sprint(events), plaintext, "the key is never published")
	assert.NotContains(t, fmt.Sprint(events), keyHash, "nor its hash")
	assert.Eventually(t, func() bool {
		var waiting int
		err := pool.QueryRow(t.Context(),
			"SELECT count(*) FROM outbox_messages WHERE message_key = $1 AND published_at IS NULL", teamID).
			Scan(&waiting)
		return err == nil && waiting == 0
	}, waitFor, tick)
}

// TestTeams_ListAndReadBack: what the operator created is listed and read
// back as it was saved, with its keys.
func TestTeams_ListAndReadBack(t *testing.T) {
	t.Parallel()
	teamID := createTeam(t, "Read back", `"rps":5,"burst":10,"budget_micros":1000`)
	issued := admin(t, http.MethodPost, "/admin/v1/teams/"+teamID+"/keys", `{"name":"ci"}`)
	require.Equal(t, http.StatusCreated, issued.code, issued.body)

	team := admin(t, http.MethodGet, "/admin/v1/teams/"+teamID, "")
	require.Equal(t, http.StatusOK, team.code)
	assert.InDelta(t, 5, team.decoded(t)["rps"], 0)
	newerID := createTeam(t, "Newer", `"rps":5,"burst":10`)
	teams := admin(t, http.MethodGet, "/admin/v1/teams", "").body
	require.Contains(t, teams, teamID)
	assert.Greater(t, strings.Index(teams, newerID), strings.Index(teams, teamID), "in the order they were created")

	keys := admin(t, http.MethodGet, "/admin/v1/teams/"+teamID+"/keys", "")
	require.Equal(t, http.StatusOK, keys.code)
	assert.Contains(t, keys.body, issued.decoded(t)["id"])
	assert.NotContains(t, keys.body, issued.decoded(t)["key"], "the key is shown only when issued")
	assert.NotContains(t, keys.body+team.body+issued.body, "hash", "the key hash never leaves the service")
}

// TestTeams_RefuseBadRequests: bad input, an unknown team, a taken slug and
// a repeated archive or revoke are refused with their own status.
func TestTeams_RefuseBadRequests(t *testing.T) {
	t.Parallel()
	teamID := createTeam(t, "Refusals", `"rps":5,"burst":10`)
	slug := admin(t, http.MethodGet, "/admin/v1/teams/"+teamID, "").decoded(t)["slug"].(string)
	revokedID, _ := issueKey(t, teamID, `{"name":"revoked"}`)
	require.Equal(t, http.StatusOK, admin(t, http.MethodPost, "/admin/v1/keys/"+revokedID+"/revoke", "").code)
	require.Equal(t, http.StatusOK, admin(t, http.MethodPost, "/admin/v1/teams/"+teamID+"/archive", "").code)

	activeID := createTeam(t, "Active", `"rps":5,"burst":10`)

	tests := map[string]struct {
		method, path, body string
		want               int
	}{
		"bad slug":      {http.MethodPost, "/admin/v1/teams", `{"slug":"No Caps","name":"x","rps":1,"burst":1}`, 400},
		"not json":      {http.MethodPost, "/admin/v1/teams", `{`, 400},
		"unknown field": {http.MethodPost, "/admin/v1/teams", `{"slug":"ok-slug","extra":1}`, 400},
		"rps no burst":  {http.MethodPatch, "/admin/v1/teams/" + uuid.NewString(), `{"rps":5}`, 400},
		"bad expiry":    {http.MethodPost, "/admin/v1/teams/" + teamID + "/keys", `{"name":"a","expires_at":"soon"}`, 400},
		"past expiry": {
			http.MethodPost, "/admin/v1/teams/" + activeID + "/keys", `{"name":"a","expires_at":"2020-01-01T00:00:00Z"}`, 400,
		},
		"no changes":      {http.MethodPatch, "/admin/v1/teams/" + activeID, `{}`, 400},
		"archived twice":  {http.MethodPost, "/admin/v1/teams/" + teamID + "/archive", "", 409},
		"already revoked": {http.MethodPost, "/admin/v1/keys/" + revokedID + "/revoke", "", 409},
		"taken slug":      {http.MethodPost, "/admin/v1/teams", `{"slug":"` + slug + `","name":"x","rps":1,"burst":1}`, 409},
		"unknown team":    {http.MethodGet, "/admin/v1/teams/" + uuid.NewString(), "", 404},
		"not an id":       {http.MethodGet, "/admin/v1/teams/not-an-id", "", 404},
		"archived":        {http.MethodPost, "/admin/v1/teams/" + teamID + "/keys", `{"name":"late"}`, 409},
		"unknown key":     {http.MethodPost, "/admin/v1/keys/" + uuid.NewString() + "/revoke", "", 404},
	}
	for name, testCase := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := admin(t, testCase.method, testCase.path, testCase.body)
			assert.Equal(t, testCase.want, got.code, got.body)
		})
	}
}

// TestTeams_AdminRejectsABadTokenAndAuditsIt: a wrong admin token gets 401,
// changes nothing, and is recorded in the audit log.
func TestTeams_AdminRejectsABadTokenAndAuditsIt(t *testing.T) {
	t.Parallel()
	pool := openDatabase(t)
	var before int
	require.NoError(t, pool.QueryRow(t.Context(),
		"SELECT count(*) FROM audit_events WHERE action = 'admin.auth_failed'").Scan(&before))

	refused := send(t, "not-the-token", http.MethodPost, serviceURL+"/admin/v1/teams",
		`{"slug":"intruder","name":"x","rps":1,"burst":1}`)
	assert.Equal(t, http.StatusUnauthorized, refused.code)

	var after, intruders int
	require.NoError(t, pool.QueryRow(t.Context(),
		"SELECT count(*) FROM audit_events WHERE action = 'admin.auth_failed'").Scan(&after))
	require.NoError(t, pool.QueryRow(t.Context(),
		"SELECT count(*) FROM teams WHERE slug = 'intruder'").Scan(&intruders))
	assert.Equal(t, before+1, after)
	assert.Zero(t, intruders)
}
