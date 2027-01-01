//go:build e2e

package main_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"
)

// snapshotCredential is one credential of the key snapshot, as a gateway
// reads it.
type snapshotCredential struct {
	KeyID     string     `json:"key_id"`
	KeyHash   string     `json:"key_hash"`
	ExpiresAt *time.Time `json:"expires_at"`
	Team      struct {
		ID             string `json:"id"`
		Slug           string `json:"slug"`
		RateLimitRPS   int    `json:"rate_limit_rps"`
		RateLimitBurst int    `json:"rate_limit_burst"`
		BudgetMicros   int64  `json:"budget_micros"`
	} `json:"team"`
}

// keySnapshot reads the key snapshot of the service TestMain started, by key ID.
func keySnapshot(t *testing.T) map[string]snapshotCredential {
	t.Helper()
	answer := get(t, testServiceToken, serviceURL+"/internal/v1/key-snapshot")
	require.Equal(t, http.StatusOK, answer.code, answer.body)
	var snapshot struct {
		GeneratedAt time.Time            `json:"generated_at"`
		Credentials []snapshotCredential `json:"credentials"`
	}
	require.NoError(t, json.Unmarshal([]byte(answer.body), &snapshot))
	assert.WithinDuration(t, time.Now(), snapshot.GeneratedAt, time.Minute)
	byKey := make(map[string]snapshotCredential, len(snapshot.Credentials))
	for _, credential := range snapshot.Credentials {
		byKey[credential.KeyID] = credential
	}
	return byKey
}

// issueKey issues a key for teamID and returns its ID and plaintext.
func issueKey(t *testing.T, teamID, body string) (id, plaintext string) {
	t.Helper()
	issued := admin(t, http.MethodPost, "/admin/v1/teams/"+teamID+"/keys", body)
	require.Equal(t, http.StatusCreated, issued.code, issued.body)
	return issued.decoded(t)["id"].(string), issued.decoded(t)["key"].(string)
}

// TestKeySnapshot_ListsOnlyActiveKeysOfActiveTeams: a revoked key, and a
// key of an archived team, are left out; an active key comes with its
// hash and its team's limits and budget, so the gateway can enforce them.
func TestKeySnapshot_ListsOnlyActiveKeysOfActiveTeams(t *testing.T) {
	t.Parallel()
	teamID := createTeam(t, "Snapshot", `"rps":20,"burst":40,"budget_micros":300000000`)
	activeID, plaintext := issueKey(t, teamID, `{"name":"active"}`)
	revokedID, _ := issueKey(t, teamID, `{"name":"revoked"}`)
	require.Equal(t, http.StatusOK, admin(t, http.MethodPost, "/admin/v1/keys/"+revokedID+"/revoke", "").code)
	archivedTeamID := createTeam(t, "Archived", `"rps":1,"burst":1`)
	archivedKeyID, _ := issueKey(t, archivedTeamID, `{"name":"orphan"}`)
	require.Equal(t, http.StatusOK, admin(t, http.MethodPost, "/admin/v1/teams/"+archivedTeamID+"/archive", "").code)

	snapshot := keySnapshot(t)
	require.Contains(t, snapshot, activeID)
	assert.NotContains(t, snapshot, revokedID, "revoked keys are left out")
	assert.NotContains(t, snapshot, archivedKeyID, "keys of archived teams are left out")

	active := snapshot[activeID]
	sum := sha256.Sum256([]byte(plaintext))
	assert.Equal(t, hex.EncodeToString(sum[:]), active.KeyHash)
	assert.Nil(t, active.ExpiresAt, "the key never expires")
	assert.Equal(t, teamID, active.Team.ID)
	assert.Equal(t, []int{20, 40}, []int{active.Team.RateLimitRPS, active.Team.RateLimitBurst})
	assert.Equal(t, int64(300_000_000), active.Team.BudgetMicros)
}

// TestKeySnapshot_IncludesExpiry: a key issued with an expiry is listed
// with it, so the gateway refuses the key once it passes.
func TestKeySnapshot_IncludesExpiry(t *testing.T) {
	t.Parallel()
	teamID := createTeam(t, "Expiring", `"rps":5,"burst":5`)
	expires := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	keyID, _ := issueKey(t, teamID, `{"name":"temporary","expires_at":"`+expires.Format(time.RFC3339)+`"}`)

	credential := keySnapshot(t)[keyID]
	require.NotNil(t, credential.ExpiresAt)
	assert.True(t, expires.Equal(*credential.ExpiresAt), "%s, want %s", credential.ExpiresAt, expires)
}

// TestKeySnapshot_RefusesAMissingOrWrongServiceToken: only services holding
// the service token may read keys; the admin token does not open the
// internal API, and no token reaches the logs.
func TestKeySnapshot_RefusesAMissingOrWrongServiceToken(t *testing.T) {
	t.Parallel()
	port := freePort(t)
	var logs bytes.Buffer
	baseURL := startService(t, port, writeConfig(t, onPort(t, "test", port)), &logs)
	url := baseURL + "/internal/v1/key-snapshot"
	const wrongToken = "e2e-wrong-service-token-0123456789abcd" //nolint:gosec // a made-up token
	for name, token := range map[string]string{"none": "", "wrong": wrongToken, "admin": testAdminToken} {
		answer := get(t, token, url)
		assert.Equal(t, http.StatusUnauthorized, answer.code, name)
		assert.Contains(t, answer.body, `"code":"invalid_service_token"`, name)
	}
	assert.Equal(t, http.StatusOK, get(t, testServiceToken, url).code)
	for _, token := range []string{wrongToken, testServiceToken, testAdminToken} {
		assert.NotContains(t, logs.String(), token)
	}
}

// TestKeySnapshot_ResponseMatchesTheContract: each answer is what
// resources/contracts/http/team-manager-internal.v1.yaml promises, the
// contract llm-gateway's key loader is written against.
func TestKeySnapshot_ResponseMatchesTheContract(t *testing.T) {
	t.Parallel()
	teamID := createTeam(t, "Contract", `"rps":5,"burst":5,"budget_micros":1000`)
	issueKey(t, teamID, `{"name":"forever"}`)
	issueKey(t, teamID, `{"name":"temporary","expires_at":"`+time.Now().Add(time.Hour).UTC().Format(time.RFC3339)+`"}`)

	tests := map[string]struct {
		token, schema string
		status        int
	}{
		"snapshot": {testServiceToken, "KeySnapshot", http.StatusOK},
		"no token": {"", "ErrorResponse", http.StatusUnauthorized},
	}
	for name, testCase := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			answer := get(t, testCase.token, serviceURL+"/internal/v1/key-snapshot")
			require.Equal(t, testCase.status, answer.code, answer.body)
			body, err := jsonschema.UnmarshalJSON(strings.NewReader(answer.body))
			require.NoError(t, err)
			assert.NoError(t, contractSchema(t, testCase.schema).Validate(body), answer.body)
		})
	}
}

// contractSchema compiles one of the internal API contract's component
// schemas. OpenAPI 3.0 schemas are JSON Schema but for nullable, which
// withNullable rewrites into JSON Schema's own form.
func contractSchema(t *testing.T, name string) *jsonschema.Schema {
	t.Helper()
	const fileName = "team-manager-internal.v1.yaml"
	// An absolute URL, so the contract's $refs resolve the same on every OS.
	const location = "https://contracts.switchyard.local/http/" + fileName
	content, err := os.ReadFile(filepath.Join("..", "..", "resources", "contracts", "http", fileName))
	require.NoError(t, err)
	var document map[string]any
	require.NoError(t, yaml.Unmarshal(content, &document))
	compiler := jsonschema.NewCompiler()
	require.NoError(t, compiler.AddResource(location, withNullable(document)))
	schema, err := compiler.Compile(location + "#/components/schemas/" + name)
	require.NoError(t, err)
	return schema
}

// withNullable turns every OpenAPI `type: T, nullable: true` into JSON
// Schema's `type: [T, "null"]`, in place, and returns node.
func withNullable(node any) any {
	switch value := node.(type) {
	case map[string]any:
		if nullable, _ := value["nullable"].(bool); nullable {
			if typeName, ok := value["type"].(string); ok {
				value["type"] = []any{typeName, "null"}
			}
			delete(value, "nullable")
		}
		for _, child := range value {
			withNullable(child)
		}
	case []any:
		for _, child := range value {
			withNullable(child)
		}
	}
	return node
}
