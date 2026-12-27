package platform

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type sampleConfig struct {
	Server struct {
		Addr string `yaml:"addr"`
	} `yaml:"server"`
	Retries int `yaml:"retries"`
}

func writeFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func TestLoadYAML_DecodesFile(t *testing.T) {
	t.Parallel()
	var loaded sampleConfig
	require.NoError(t, LoadYAML(writeFile(t, "server:\n  addr: \":8080\"\nretries: 2\n"), &loaded))
	assert.Equal(t, ":8080", loaded.Server.Addr)
	assert.Equal(t, 2, loaded.Retries)
}

func TestLoadYAML_RejectsUnknownField(t *testing.T) {
	t.Parallel()
	var loaded sampleConfig
	assert.Error(t, LoadYAML(writeFile(t, "server:\n  adr: \":8080\"\n"), &loaded))
}

func TestLoadYAML_ErrorsOnMissingFile(t *testing.T) {
	t.Parallel()
	var loaded sampleConfig
	assert.Error(t, LoadYAML(filepath.Join(t.TempDir(), "nope.yaml"), &loaded))
}

func TestLoadYAML_EmptyFileIsValid(t *testing.T) {
	t.Parallel()
	var loaded sampleConfig
	assert.NoError(t, LoadYAML(writeFile(t, ""), &loaded))
}
