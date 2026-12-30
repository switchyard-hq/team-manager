package passwords

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHasher(t *testing.T) {
	t.Parallel()
	hasher := NewHasher()
	first, err := hasher.Hash(t.Context(), "four words in a row")
	require.NoError(t, err)
	second, err := hasher.Hash(t.Context(), "four words in a row")
	require.NoError(t, err)
	assert.NotEqual(t, first, second, "each has its own salt")
	assert.True(t, strings.HasPrefix(first, "$argon2id$v=19$m=19456,t=2,p=1$"), first)

	for password, want := range map[string]bool{"four words in a row": true, "four words in a raw": false, "": false} {
		matches, err := hasher.Matches(t.Context(), first, password)
		require.NoError(t, err)
		assert.Equal(t, want, matches, password)
	}
	matches, err := hasher.Matches(t.Context(), "", "")
	require.NoError(t, err)
	assert.False(t, matches, "someone without a password")
}

func TestHasher_RefusesAMalformedHash(t *testing.T) {
	t.Parallel()
	for _, hash := range []string{
		"plain", "$argon2id$v=18$m=19456,t=2,p=1$AAAA$AAAA", "$argon2id$v=19$m=x$AAAA$AAAA",
		"$argon2id$v=19$m=19456,t=2,p=1$AAAA$AAAA",
	} {
		_, err := NewHasher().Matches(t.Context(), hash, "password")
		require.ErrorIs(t, err, errMalformedHash, hash)
	}
}

func TestHasher_GivesUpWaitingWhenTheCallerDoes(t *testing.T) {
	t.Parallel()
	hasher := NewHasher()
	hasher.turn <- struct{}{} // someone else's turn
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := hasher.Hash(ctx, "password")
	require.ErrorIs(t, err, context.Canceled)
	_, err = hasher.Matches(ctx, "", "password")
	require.ErrorIs(t, err, context.Canceled)
}
