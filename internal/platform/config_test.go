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
	var cfg sampleConfig
	require.NoError(t, LoadYAML(writeFile(t, "server:\n  addr: \":8080\"\nretries: 2\n"), &cfg))
	assert.Equal(t, ":8080", cfg.Server.Addr)
	assert.Equal(t, 2, cfg.Retries)
}

func TestLoadYAML_RejectsUnknownField(t *testing.T) {
	t.Parallel()
	var cfg sampleConfig
	assert.Error(t, LoadYAML(writeFile(t, "server:\n  adr: \":8080\"\n"), &cfg))
}

func TestLoadYAML_ErrorsOnMissingFile(t *testing.T) {
	t.Parallel()
	var cfg sampleConfig
	assert.Error(t, LoadYAML(filepath.Join(t.TempDir(), "nope.yaml"), &cfg))
}

func TestLoadYAML_EmptyFileIsValid(t *testing.T) {
	t.Parallel()
	var cfg sampleConfig
	assert.NoError(t, LoadYAML(writeFile(t, ""), &cfg))
}
