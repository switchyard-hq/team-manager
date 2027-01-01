// Package passwords hashes the passwords people sign in with, with Argon2id.
package passwords

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/argon2"
)

// The cost of one hash, as OWASP recommends for Argon2id: 19 MiB of memory,
// two passes, one lane. To raise it, change these: a stored hash names the
// cost it was made with, so earlier ones keep working.
const (
	memoryKiB  = 19 * 1024
	passes     = 2
	lanes      = 1
	saltLength = 16
	keyLength  = 32
)

// format is the PHC string a hash is stored as.
const format = "$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s"

// errMalformedHash means a stored hash was not made by this package.
var errMalformedHash = errors.New("malformed password hash")

// Hasher hashes and checks passwords one at a time: each needs 19 MiB, so
// many at once would outgrow the container. Create one with NewHasher.
type Hasher struct {
	turn chan struct{}
	// unmatchable is a hash no password matches, checked when there is no hash
	// to check, so that an unknown person takes as long as a known one.
	unmatchable string
}

// NewHasher returns a hasher.
func NewHasher() *Hasher {
	return &Hasher{turn: make(chan struct{}, 1), unmatchable: encode(make([]byte, saltLength), make([]byte, keyLength))}
}

// Hash returns the form password is stored in.
func (h *Hasher) Hash(ctx context.Context, password string) (string, error) {
	salt := make([]byte, saltLength)
	_, _ = rand.Read(salt) // never fails: crypto/rand ends the program instead
	if err := h.takeTurn(ctx); err != nil {
		return "", err
	}
	defer h.endTurn()
	return encode(salt, argon2.IDKey([]byte(password), salt, passes, memoryKiB, lanes, keyLength)), nil
}

// Matches reports whether password is the one hash was made from. An empty
// hash matches nothing.
func (h *Hasher) Matches(ctx context.Context, hash, password string) (bool, error) {
	if hash == "" {
		hash = h.unmatchable
	}
	var version, memory, time uint32
	var threads uint8
	fields := strings.Split(hash, "$")
	if len(fields) != strings.Count(format, "$")+1 {
		return false, errMalformedHash
	}
	_, err := fmt.Sscanf(fields[2]+" "+fields[3], "v=%d m=%d,t=%d,p=%d", &version, &memory, &time, &threads)
	if err != nil || version != argon2.Version {
		return false, errMalformedHash
	}
	salt, saltErr := base64.RawStdEncoding.DecodeString(fields[4])
	want, keyErr := base64.RawStdEncoding.DecodeString(fields[5])
	if saltErr != nil || keyErr != nil || len(want) != keyLength {
		return false, errMalformedHash
	}
	if err := h.takeTurn(ctx); err != nil {
		return false, err
	}
	defer h.endTurn()
	got := argon2.IDKey([]byte(password), salt, time, memory, threads, keyLength)
	return subtle.ConstantTimeCompare(got, want) == 1, nil
}

// takeTurn takes this caller's turn, or gives up when ctx ends.
func (h *Hasher) takeTurn(ctx context.Context) error {
	select {
	case h.turn <- struct{}{}:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("wait to hash a password: %w", ctx.Err())
	}
}

func (h *Hasher) endTurn() { <-h.turn }

func encode(salt, key []byte) string {
	text := base64.RawStdEncoding.EncodeToString
	return fmt.Sprintf(format, argon2.Version, memoryKiB, passes, lanes, text(salt), text(key))
}
