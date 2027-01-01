package tenancy

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/big"
	"time"
)

const (
	// KeyPrefix starts every API key, so leaked keys are easy to spot (a
	// gitleaks rule matches it).
	KeyPrefix = "sk-sy-"
	// keyRandomBytes is how much randomness a key carries: 256 bits.
	keyRandomBytes = 32
	// displayPrefixLength is how many leading characters of a key are kept,
	// so people can tell keys apart without the key itself.
	displayPrefixLength = 10
	// base62Alphabet encodes the key's random bytes.
	base62Alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
)

// Key errors.
var (
	ErrAlreadyRevoked = errors.New("key is already revoked")
	ErrInvalidExpiry  = errors.New("must be in the future")
	ErrMissingTeam    = errors.New("team_id is required")
)

// APIKey is a key a team's callers send to the gateway. Only its SHA-256
// hash and a display prefix are stored; the key itself is shown once, when
// it is issued. Issue one with GenerateKey; load one with RehydrateKey.
type APIKey struct {
	recorder

	id        string
	teamID    string
	name      string
	hash      string
	prefix    string
	createdAt time.Time
	expiresAt time.Time // zero: never expires
	revokedAt time.Time // zero while not revoked
}

// KeyState is a key as stored, for RehydrateKey.
type KeyState struct {
	ID        string
	TeamID    string
	Name      string
	Hash      string
	Prefix    string
	CreatedAt time.Time
	ExpiresAt time.Time // zero: never expires
	RevokedAt time.Time // zero while not revoked
}

// GenerateKey issues a key for a team and records KeyIssued. It returns the
// key and its plaintext, which must be shown to the caller once and never
// stored. random supplies the key's bytes (crypto/rand.Reader outside
// tests). A zero expiresAt means the key never expires.
func GenerateKey(
	id, teamID, name string, now, expiresAt time.Time, random io.Reader,
) (*APIKey, string, error) {
	var errs []error
	if id == "" {
		errs = append(errs, ErrMissingID)
	}
	if teamID == "" {
		errs = append(errs, ErrMissingTeam)
	}
	if name == "" || len(name) > maxNameLength {
		errs = append(errs, fmt.Errorf("name: %w", ErrInvalidName))
	}
	if !expiresAt.IsZero() && !expiresAt.After(now) {
		errs = append(errs, fmt.Errorf("expires_at: %w", ErrInvalidExpiry))
	}
	if err := errors.Join(errs...); err != nil {
		return nil, "", err
	}
	secret := make([]byte, keyRandomBytes)
	if _, err := io.ReadFull(random, secret); err != nil {
		return nil, "", fmt.Errorf("generate key: %w", err)
	}
	plaintext := KeyPrefix + encodeBase62(secret)
	key := &APIKey{
		id: id, teamID: teamID, name: name, hash: HashKey(plaintext), prefix: plaintext[:displayPrefixLength],
		createdAt: now.UTC(),
	}
	var expiry *time.Time // nil in the event when the key never expires
	if !expiresAt.IsZero() {
		key.expiresAt = expiresAt.UTC()
		expiry = &key.expiresAt
	}
	key.record(KeyIssued{KeyID: id, TeamID: teamID, Name: name, Prefix: key.prefix, ExpiresAt: expiry, At: key.createdAt})
	return key, plaintext, nil
}

// HashKey is the stored form of a key: its SHA-256, hex encoded. Keys carry
// 256 random bits, so a fast hash is enough (no password hashing needed).
func HashKey(plaintext string) string {
	sum := sha256.Sum256([]byte(plaintext))
	return hex.EncodeToString(sum[:])
}

// RehydrateKey restores a stored key. It records no event.
func RehydrateKey(state KeyState) *APIKey {
	return &APIKey{
		id: state.ID, teamID: state.TeamID, name: state.Name, hash: state.Hash, prefix: state.Prefix,
		createdAt: state.CreatedAt, expiresAt: state.ExpiresAt, revokedAt: state.RevokedAt,
	}
}

// ID is the key's unique ID.
func (k *APIKey) ID() string { return k.id }

// TeamID is the ID of the team the key belongs to.
func (k *APIKey) TeamID() string { return k.teamID }

// Name is what the team calls the key, such as "ci".
func (k *APIKey) Name() string { return k.name }

// Hash is the key's SHA-256, hex encoded.
func (k *APIKey) Hash() string { return k.hash }

// Prefix is the key's first characters, safe to show.
func (k *APIKey) Prefix() string { return k.prefix }

// CreatedAt is when the key was issued, in UTC.
func (k *APIKey) CreatedAt() time.Time { return k.createdAt }

// ExpiresAt is when the key stops working; zero if it never does.
func (k *APIKey) ExpiresAt() time.Time { return k.expiresAt }

// RevokedAt is when the key was revoked; zero if it was not.
func (k *APIKey) RevokedAt() time.Time { return k.revokedAt }

// State returns the key's state, for saving.
func (k *APIKey) State() KeyState {
	return KeyState{
		ID: k.id, TeamID: k.teamID, Name: k.name, Hash: k.hash, Prefix: k.prefix,
		CreatedAt: k.createdAt, ExpiresAt: k.expiresAt, RevokedAt: k.revokedAt,
	}
}

// Active reports whether the key works at now: not revoked and not expired.
func (k *APIKey) Active(now time.Time) bool {
	if !k.revokedAt.IsZero() {
		return false
	}
	return k.expiresAt.IsZero() || now.Before(k.expiresAt)
}

// Revoke stops the key working and records KeyRevoked. Revoking twice
// returns ErrAlreadyRevoked.
func (k *APIKey) Revoke(now time.Time) error {
	if !k.revokedAt.IsZero() {
		return ErrAlreadyRevoked
	}
	k.revokedAt = now.UTC()
	k.record(KeyRevoked{KeyID: k.id, TeamID: k.teamID, At: k.revokedAt})
	return nil
}

// encodeBase62 encodes bytes with base62Alphabet, keeping leading zero bytes as
// leading '0's so every key has a predictable length.
func encodeBase62(data []byte) string {
	number := new(big.Int).SetBytes(data)
	base := big.NewInt(int64(len(base62Alphabet)))
	remainder := new(big.Int)
	var digits []byte
	for number.Sign() > 0 {
		number.DivMod(number, base, remainder)
		digits = append(digits, base62Alphabet[remainder.Int64()])
	}
	for _, b := range data {
		if b != 0 {
			break
		}
		digits = append(digits, base62Alphabet[0])
	}
	for i, j := 0, len(digits)-1; i < j; i, j = i+1, j-1 {
		digits[i], digits[j] = digits[j], digits[i]
	}
	return string(digits)
}
