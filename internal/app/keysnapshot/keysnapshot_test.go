package keysnapshot_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/switchyard-hq/team-manager/internal/app/keysnapshot"
)

type fakeSource struct {
	credentials []keysnapshot.Credential
	err         error
}

func (f fakeSource) Credentials(context.Context) ([]keysnapshot.Credential, error) {
	return f.credentials, f.err
}

func TestReader_StampsTheSnapshot(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 23, 10, 0, 0, 0, time.FixedZone("PKT", 5*3600))
	credentials := []keysnapshot.Credential{{KeyID: "k1", KeyHash: "h1"}}
	reader := keysnapshot.NewReader(fakeSource{credentials: credentials}, func() time.Time { return at })

	snapshot, err := reader.Snapshot(t.Context())
	require.NoError(t, err)
	assert.Equal(t, at.UTC(), snapshot.GeneratedAt)
	assert.Equal(t, time.UTC, snapshot.GeneratedAt.Location())
	assert.Equal(t, credentials, snapshot.Credentials)
}

func TestReader_PassesTheSourceError(t *testing.T) {
	t.Parallel()
	errDown := errors.New("database down")
	reader := keysnapshot.NewReader(fakeSource{err: errDown}, time.Now)
	_, err := reader.Snapshot(t.Context())
	require.ErrorIs(t, err, errDown)
}
