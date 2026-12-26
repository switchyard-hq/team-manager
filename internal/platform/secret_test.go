package platform

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testSecretName = "SY_TEST_SECRET"

// env returns a getenv backed by vars, so tests can run in parallel.
func env(vars map[string]string) func(string) string {
	return func(key string) string { return vars[key] }
}

func writeSecretFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "secret")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func TestLoadSecret_ErrorsWhenUnset(t *testing.T) {
	t.Parallel()
	_, err := LoadSecret(env(nil), testSecretName)
	assert.ErrorIs(t, err, ErrMissingSecret)
}

func TestLoadSecret_ReadsEnvVar(t *testing.T) {
	t.Parallel()
	secret, err := LoadSecret(env(map[string]string{testSecretName: "s3cret"}), testSecretName)
	require.NoError(t, err)
	assert.Equal(t, "s3cret", secret.Reveal())
}

func TestLoadSecret_PrefersFileOverEnvVar(t *testing.T) {
	t.Parallel()
	getenv := env(map[string]string{testSecretName: "from-env", testSecretName + "_FILE": writeSecretFile(t, "abc\n")})
	secret, err := LoadSecret(getenv, testSecretName)
	require.NoError(t, err)
	assert.Equal(t, "abc", secret.Reveal())
}

func TestLoadSecret_ErrorsOnUnreadableFile(t *testing.T) {
	t.Parallel()
	getenv := env(map[string]string{testSecretName + "_FILE": filepath.Join(t.TempDir(), "missing")})
	_, err := LoadSecret(getenv, testSecretName)
	assert.Error(t, err)
}

func TestLoadSecret_ErrorsOnEmptyFile(t *testing.T) {
	t.Parallel()
	getenv := env(map[string]string{testSecretName + "_FILE": writeSecretFile(t, "  \n")})
	_, err := LoadSecret(getenv, testSecretName)
	assert.ErrorIs(t, err, ErrMissingSecret)
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	require.NoError(t, err)
	return strings.Trim(string(data), `"`)
}

func TestSecret_NeverPrintsValue(t *testing.T) {
	t.Parallel()
	secret := Secret("hunter2")
	outputs := []string{
		secret.String(), fmt.Sprintf("%v", secret), fmt.Sprintf("%+v", secret),
		fmt.Sprintf("%#v", secret), secret.LogValue().String(), mustJSON(t, secret),
	}
	for _, got := range outputs {
		assert.Equal(t, redacted, got)
	}
}
