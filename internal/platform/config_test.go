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

func TestLoadYAML_EmptyFileIsValid(t *testing.T) {
	t.Parallel()
	var loaded sampleConfig
	assert.NoError(t, LoadYAML(writeFile(t, ""), &loaded))
}
