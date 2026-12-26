// Package keysnapshot is the read model the gateways load their API keys
// from: every active key with its team, at one moment. It is a read side
// only, so it skips the tenancy aggregates and reads rows straight into
// these structs.
package keysnapshot

import (
	"context"
	"time"

	"github.com/switchyard-hq/team-manager/internal/domain/tenancy"
)

// Team is what a gateway needs to know about a key's team.
type Team struct {
	ID           string
	Slug         string
	Limits       tenancy.Limits
	BudgetMicros int64 // monthly budget; 0 means none
}

// Credential is an active key with its team.
type Credential struct {
	KeyID     string
	KeyHash   string     // tenancy.HashKey of the plaintext
	ExpiresAt *time.Time // nil: never
	Team      Team
}

// Snapshot is every active credential at GeneratedAt.
type Snapshot struct {
	GeneratedAt time.Time
	Credentials []Credential
}

// Source reads every active credential: keys not revoked, of teams not
// archived. postgres.Repository is one.
type Source interface {
	Credentials(ctx context.Context) ([]Credential, error)
}

// Reader builds snapshots from a Source.
type Reader struct {
	source Source
	now    func() time.Time
}

// NewReader returns a reader of source that stamps snapshots with now.
func NewReader(source Source, now func() time.Time) *Reader {
	return &Reader{source: source, now: now}
}

// Snapshot reads the active credentials. GeneratedAt is taken before the
// read, so a change committed during it is never older than the stamp.
func (r *Reader) Snapshot(ctx context.Context) (Snapshot, error) {
	generatedAt := r.now().UTC()
	credentials, err := r.source.Credentials(ctx)
	if err != nil {
		return Snapshot{}, err //nolint:wrapcheck // the source already says what failed
	}
	return Snapshot{GeneratedAt: generatedAt, Credentials: credentials}, nil
}
