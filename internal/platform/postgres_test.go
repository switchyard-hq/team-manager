package platform

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOpenPostgres_BadDSNHidesThePassword(t *testing.T) {
	t.Parallel()
	_, err := OpenPostgres(t.Context(), Secret("postgres://user:hunter2@host:notaport/db"), PostgresPool{MaxConns: 1})
	require.ErrorIs(t, err, errBadDSN)
	assert.NotContains(t, err.Error(), "hunter2")
}
