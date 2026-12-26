package tenancy

import (
	"bytes"
	"crypto/rand"
	"io"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGenerateKey_FormatAndHash(t *testing.T) {
	t.Parallel()
	key, plaintext, err := GenerateKey("key-1", "team-1", "ci", testNow, time.Time{}, rand.Reader)
	require.NoError(t, err)

	assert.Regexp(t, `^sk-sy-[0-9A-Za-z]{40,}$`, plaintext)
	assert.Equal(t, HashKey(plaintext), key.Hash())
	assert.Len(t, key.Hash(), 64, "hex SHA-256")
	assert.NotContains(t, key.Hash(), plaintext)
	assert.Equal(t, plaintext[:10], key.Prefix())
	assert.True(t, key.ExpiresAt().IsZero())
	assert.Equal(t, []Event{KeyIssued{
		KeyID: "key-1", TeamID: "team-1", Name: "ci", Prefix: key.Prefix(), At: testNow,
	}}, key.PullEvents())
}

func TestGenerateKey_KeysDiffer(t *testing.T) {
	t.Parallel()
	_, first, err := GenerateKey("k1", "t", "a", testNow, time.Time{}, rand.Reader)
	require.NoError(t, err)
	_, second, err := GenerateKey("k2", "t", "a", testNow, time.Time{}, rand.Reader)
	require.NoError(t, err)
	assert.NotEqual(t, first, second)
}

func TestGenerateKey_KeepsLeadingZeroBytes(t *testing.T) {
	t.Parallel()
	zeros := bytes.NewReader(make([]byte, keyRandomBytes))
	_, plaintext, err := GenerateKey("k", "t", "a", testNow, time.Time{}, zeros)
	require.NoError(t, err)
	assert.Equal(t, KeyPrefix+string(bytes.Repeat([]byte{'0'}, keyRandomBytes)), plaintext)
}

func TestGenerateKey_Validation(t *testing.T) {
	t.Parallel()
	past := testNow.Add(-time.Minute)
	_, _, err := GenerateKey("", "", "", testNow, past, rand.Reader)
	for _, want := range []error{ErrMissingID, ErrMissingTeam, ErrInvalidName, ErrInvalidExpiry} {
		require.ErrorIs(t, err, want)
	}
}

func TestGenerateKey_RandomnessFailure(t *testing.T) {
	t.Parallel()
	_, _, err := GenerateKey("k", "t", "a", testNow, time.Time{}, bytes.NewReader(nil))
	require.ErrorIs(t, err, io.EOF)
}

func TestAPIKey_ActiveUntilExpiry(t *testing.T) {
	t.Parallel()
	expiry := testNow.Add(time.Hour)
	key, _, err := GenerateKey("k", "t", "a", testNow, expiry, rand.Reader)
	require.NoError(t, err)
	assert.Equal(t, &expiry, key.PullEvents()[0].(KeyIssued).ExpiresAt)

	assert.True(t, key.Active(testNow))
	assert.True(t, key.Active(expiry.Add(-time.Nanosecond)))
	assert.False(t, key.Active(expiry))
}

func TestAPIKey_RevokeTwice(t *testing.T) {
	t.Parallel()
	key, _, err := GenerateKey("k", "t", "a", testNow, time.Time{}, rand.Reader)
	require.NoError(t, err)
	key.PullEvents()

	require.NoError(t, key.Revoke(testNow))
	assert.False(t, key.Active(testNow))
	assert.Equal(t, testNow, key.RevokedAt())
	assert.Equal(t, []Event{KeyRevoked{KeyID: "k", TeamID: "t", At: testNow}}, key.PullEvents())

	require.ErrorIs(t, key.Revoke(testNow), ErrAlreadyRevoked)
	assert.Empty(t, key.PullEvents())
}

func TestRehydrateKey_RestoresStateWithoutEvents(t *testing.T) {
	t.Parallel()
	key, _, err := GenerateKey("k", "t", "a", testNow, time.Time{}, rand.Reader)
	require.NoError(t, err)
	state := key.State()

	restored := RehydrateKey(state)
	assert.Equal(t, state, restored.State())
	assert.Equal(t, "k", restored.ID())
	assert.Equal(t, "t", restored.TeamID())
	assert.Equal(t, "a", restored.Name())
	assert.Equal(t, testNow, restored.CreatedAt())
	assert.Empty(t, restored.PullEvents())
}
