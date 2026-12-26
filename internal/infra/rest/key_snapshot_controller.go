package rest

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/switchyard-hq/team-manager/internal/app/keysnapshot"
)

// snapshotReader reads the active keys; keysnapshot.Reader is one.
type snapshotReader interface {
	Snapshot(ctx context.Context) (keysnapshot.Snapshot, error)
}

// KeySnapshotController answers the internal key-snapshot API, which the
// gateways poll to keep their in-memory keys current
// (resources/contracts/http/team-manager-internal.v1.yaml).
type KeySnapshotController struct {
	reader snapshotReader
	auth   *ServiceAuth
	log    *slog.Logger
}

// NewKeySnapshotController returns the key-snapshot controller.
func NewKeySnapshotController(reader snapshotReader, auth *ServiceAuth, log *slog.Logger) *KeySnapshotController {
	return &KeySnapshotController{reader: reader, auth: auth, log: log}
}

// keySnapshot answers GET /internal/v1/key-snapshot.
//
//	@Summary		Every active API key with its team (internal)
//	@Description	For other Switchyard services only: the edge never routes /internal/.
//	@Description	Lists keys not revoked, of teams not archived; expired keys come with their expiry.
//	@Tags			internal
//	@Produce		json
//	@Security		ServiceToken
//	@Success		200	{object}	keySnapshotResponse
//	@Failure		401	{object}	errorBody	"missing or wrong service token"
//	@Router			/internal/v1/key-snapshot [get]
func (c *KeySnapshotController) keySnapshot(w http.ResponseWriter, r *http.Request) {
	snapshot, err := c.reader.Snapshot(r.Context())
	if err != nil {
		c.log.ErrorContext(r.Context(), "key snapshot request failed", slog.Any("error", err))
		writeError(w, http.StatusInternalServerError, codeInternal, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, toKeySnapshotResponse(snapshot))
}
