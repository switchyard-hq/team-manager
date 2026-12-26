package platform

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
)

// redacted is printed wherever a secret value would otherwise appear.
const redacted = "[REDACTED]"

// ErrMissingSecret reports that a required secret is not set or is empty.
var ErrMissingSecret = errors.New("missing secret")

// Secret is a credential that prints as [REDACTED]; Reveal returns the value.
type Secret string

// Reveal returns the secret value.
func (s Secret) Reveal() string { return string(s) }

// String implements fmt.Stringer and hides the value.
func (s Secret) String() string { return redacted }

// GoString implements fmt.GoStringer and hides the value.
func (s Secret) GoString() string { return redacted }

// LogValue implements slog.LogValuer and hides the value.
func (s Secret) LogValue() slog.Value { return slog.StringValue(redacted) }

// MarshalJSON hides the value when a struct holding a Secret is encoded,
// e.g. a config logged with slog's JSON handler.
func (s Secret) MarshalJSON() ([]byte, error) { return []byte(`"` + redacted + `"`), nil }

// LoadSecret reads envName, or the file named by <envName>_FILE (Docker
// secrets), trimmed; empty is an error. Pass os.Getenv as getenv.
func LoadSecret(getenv func(string) string, envName string) (Secret, error) {
	if path := getenv(envName + "_FILE"); path != "" {
		data, err := os.ReadFile(path) //nolint:gosec // path is set by the operator's Compose file
		if err != nil {
			return "", fmt.Errorf("read secret %s from file: %w", envName, err)
		}
		return requireNonEmpty(envName, string(data))
	}
	return requireNonEmpty(envName, getenv(envName))
}

func requireNonEmpty(name, value string) (Secret, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", fmt.Errorf("%s: %w", name, ErrMissingSecret)
	}
	return Secret(value), nil
}
