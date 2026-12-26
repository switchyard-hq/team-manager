package rest

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestKeySnapshotController_ListsTheCredentials(t *testing.T) {
	t.Parallel()
	handler := newTeamManagerHandler(t, handlerOptions{})
	recorder := call(t, handler, "Bearer "+testServiceToken, http.MethodGet, "/internal/v1/key-snapshot")
	require.Equal(t, http.StatusOK, recorder.Code)
	assert.JSONEq(t, `{
		"generated_at": "2026-12-22T09:00:00Z",
		"credentials": [{
			"key_id": "`+keyID+`",
			"key_hash": "`+strings.Repeat("ab", 32)+`",
			"expires_at": null,
			"team": {"id": "`+teamID+`", "slug": "search", "rate_limit_rps": 0, "rate_limit_burst": 0,
				"budget_micros": 50000000}
		}]
	}`, recorder.Body.String())
}

func TestKeySnapshotController_FailureHidesTheCause(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	handler := newTeamManagerHandler(t, handlerOptions{snapshots: fakeSnapshots{err: errDatabaseDown}, logs: &logs})
	recorder := call(t, handler, "Bearer "+testServiceToken, http.MethodGet, "/internal/v1/key-snapshot")
	assert.Equal(t, http.StatusInternalServerError, recorder.Code)
	assert.NotContains(t, recorder.Body.String(), errDatabaseDown.Error())
	assert.Contains(t, logs.String(), errDatabaseDown.Error(), "the cause is logged for the operator")
}

func TestKeySnapshotController_RefusesAMissingOrWrongServiceToken(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	handler := newTeamManagerHandler(t, handlerOptions{logs: &logs})
	for name, authorization := range map[string]string{
		"missing":     "",
		"wrong":       "Bearer " + strings.Repeat("x", len(testServiceToken)),
		"admin token": "Bearer " + testAdminToken,
		"not bearer":  testServiceToken,
	} {
		recorder := call(t, handler, authorization, http.MethodGet, "/internal/v1/key-snapshot")
		assert.Equal(t, http.StatusUnauthorized, recorder.Code, name)
		var body errorBody
		require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &body), name)
		assert.Equal(t, codeInvalidServiceToken, body.Error.Code, name)
	}
	assert.NotContains(t, logs.String(), testServiceToken, "tokens are never logged")
}

func TestNewServiceAuth_RefusesAWeakToken(t *testing.T) {
	t.Parallel()
	_, err := NewServiceAuth("too-short")
	require.ErrorIs(t, err, ErrWeakServiceToken)
}
