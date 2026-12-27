package rest

import (
	"bytes"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The snapshot and the service token are covered end to end
// (cmd/team-manager/key_snapshot_test.go); this covers a failing source.
func TestKeySnapshotController_FailureHidesTheCause(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	handler := newTeamManagerHandler(t, handlerOptions{snapshots: fakeSnapshots{err: errDatabaseDown}, logs: &logs})
	recorder := call(t, handler, "Bearer "+testServiceToken, http.MethodGet, "/internal/v1/key-snapshot")
	assert.Equal(t, http.StatusInternalServerError, recorder.Code)
	assert.NotContains(t, recorder.Body.String(), errDatabaseDown.Error())
	assert.Contains(t, logs.String(), errDatabaseDown.Error(), "the cause is logged for the operator")
}

func TestNewServiceAuth_RefusesAWeakToken(t *testing.T) {
	t.Parallel()
	_, err := NewServiceAuth("too-short")
	require.ErrorIs(t, err, ErrWeakServiceToken)
}
