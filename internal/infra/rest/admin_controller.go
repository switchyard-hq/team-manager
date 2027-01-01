package rest

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/switchyard-hq/go-service-kit/httpapi"

	"github.com/switchyard-hq/team-manager/internal/app/teamadmin"
	"github.com/switchyard-hq/team-manager/internal/domain/tenancy"
)

// maxAdminBodyBytes caps an admin request body.
const maxAdminBodyBytes = 64 << 10

// errLimitsTogether: an update gave rps or burst without the other.
var errLimitsTogether = errors.New("rps and burst must be given together")

// adminService runs the admin use cases; teamadmin.Service is one.
type adminService interface {
	CreateTeam(ctx context.Context, actor string, input teamadmin.NewTeam) (*tenancy.Team, error)
	UpdateTeam(ctx context.Context, actor, id string, changes teamadmin.TeamChanges) (*tenancy.Team, error)
	ArchiveTeam(ctx context.Context, actor, id string) (*tenancy.Team, error)
	Team(ctx context.Context, id string) (*tenancy.Team, error)
	Teams(ctx context.Context) ([]*tenancy.Team, error)
	IssueKey(ctx context.Context, actor, teamID, name string, expiresAt time.Time) (teamadmin.IssuedKey, error)
	RevokeKey(ctx context.Context, actor, id string) (*tenancy.APIKey, error)
	Keys(ctx context.Context, teamID string) ([]*tenancy.APIKey, error)
}

// AdminController handles the admin API: teams and their API keys. Every
// handler sits behind AdminAuth.
type AdminController struct {
	service adminService
	auth    *AdminAuth
	now     func() time.Time
	log     *slog.Logger
}

// NewAdminController returns the admin controller; now tells whether keys
// are active.
func NewAdminController(
	service adminService, auth *AdminAuth, now func() time.Time, log *slog.Logger,
) *AdminController {
	return &AdminController{service: service, auth: auth, now: now, log: log}
}

// listTeams answers GET /admin/v1/teams.
//
//	@Summary	List teams
//	@Tags		admin
//	@Produce	json
//	@Security	AdminToken
//	@Success	200	{object}	teamList
//	@Failure	401	{object}	errorBody	"not signed in, or wrong admin token"
//	@Failure	429	{object}	errorBody	"too many failed logins from this IP"
//	@Router		/admin/v1/teams [get]
func (c *AdminController) listTeams(w http.ResponseWriter, r *http.Request) {
	teams, err := c.service.Teams(r.Context())
	if err != nil {
		c.writeError(w, r, err)
		return
	}
	list := teamList{Data: make([]teamResponse, 0, len(teams))}
	for _, team := range teams {
		list.Data = append(list.Data, toTeamResponse(team))
	}
	httpapi.WriteJSON(w, http.StatusOK, list)
}

// createTeam answers POST /admin/v1/teams.
//
//	@Summary	Create a team
//	@Tags		admin
//	@Accept		json
//	@Produce	json
//	@Security	AdminToken
//	@Param		request	body		createTeamRequest	true	"the team"
//	@Success	201		{object}	teamResponse
//	@Failure	400		{object}	errorBody	"invalid team"
//	@Failure	401		{object}	errorBody	"not signed in, or wrong admin token"
//	@Failure	403		{object}	errorBody	"only an admin may do this"
//	@Failure	409		{object}	errorBody	"slug already taken"
//	@Failure	429		{object}	errorBody	"too many failed logins from this IP"
//	@Router		/admin/v1/teams [post]
func (c *AdminController) createTeam(w http.ResponseWriter, r *http.Request) {
	var body createTeamRequest
	if !decodeAdminBody(w, r, &body) {
		return
	}
	team, err := c.service.CreateTeam(r.Context(), callerOf(r.Context()).name(), teamadmin.NewTeam{
		Slug: body.Slug, Name: body.Name,
		Limits: tenancy.Limits{RPS: body.RPS, Burst: body.Burst}, BudgetMicros: body.BudgetMicros,
	})
	if err != nil {
		c.writeError(w, r, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusCreated, toTeamResponse(team))
}

// getTeam answers GET /admin/v1/teams/{id}.
//
//	@Summary	Get a team
//	@Tags		admin
//	@Produce	json
//	@Security	AdminToken
//	@Param		id	path		string	true	"team ID"
//	@Success	200	{object}	teamResponse
//	@Failure	401	{object}	errorBody	"not signed in, or wrong admin token"
//	@Failure	404	{object}	errorBody	"no such team"
//	@Failure	429	{object}	errorBody	"too many failed logins from this IP"
//	@Router		/admin/v1/teams/{id} [get]
func (c *AdminController) getTeam(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, teamadmin.ErrTeamNotFound)
	if !ok {
		return
	}
	team, err := c.service.Team(r.Context(), id)
	if err != nil {
		c.writeError(w, r, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, toTeamResponse(team))
}

// updateTeam answers PATCH /admin/v1/teams/{id}.
//
//	@Summary		Change a team's limits or budget
//	@Description	Fields left out stay as they are; rps and burst go together.
//	@Tags			admin
//	@Accept			json
//	@Produce		json
//	@Security		AdminToken
//	@Param			id		path		string				true	"team ID"
//	@Param			request	body		updateTeamRequest	true	"the changes"
//	@Success		200		{object}	teamResponse
//	@Failure		400		{object}	errorBody	"invalid change"
//	@Failure		401		{object}	errorBody	"not signed in, or wrong admin token"
//	@Failure		403		{object}	errorBody	"only an admin may do this"
//	@Failure		404		{object}	errorBody	"no such team"
//	@Failure		409		{object}	errorBody	"team is archived"
//	@Failure		429		{object}	errorBody	"too many failed logins from this IP"
//	@Router			/admin/v1/teams/{id} [patch]
func (c *AdminController) updateTeam(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, teamadmin.ErrTeamNotFound)
	if !ok {
		return
	}
	var body updateTeamRequest
	if !decodeAdminBody(w, r, &body) {
		return
	}
	changes, err := body.toChanges()
	if err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidRequest, err.Error())
		return
	}
	team, err := c.service.UpdateTeam(r.Context(), callerOf(r.Context()).name(), id, changes)
	if err != nil {
		c.writeError(w, r, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, toTeamResponse(team))
}

// archiveTeam answers POST /admin/v1/teams/{id}/archive.
//
//	@Summary	Archive a team
//	@Tags		admin
//	@Produce	json
//	@Security	AdminToken
//	@Param		id	path		string	true	"team ID"
//	@Success	200	{object}	teamResponse
//	@Failure	401	{object}	errorBody	"not signed in, or wrong admin token"
//	@Failure	403	{object}	errorBody	"only an admin may do this"
//	@Failure	404	{object}	errorBody	"no such team"
//	@Failure	409	{object}	errorBody	"team is already archived"
//	@Failure	429	{object}	errorBody	"too many failed logins from this IP"
//	@Router		/admin/v1/teams/{id}/archive [post]
func (c *AdminController) archiveTeam(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, teamadmin.ErrTeamNotFound)
	if !ok {
		return
	}
	team, err := c.service.ArchiveTeam(r.Context(), callerOf(r.Context()).name(), id)
	if err != nil {
		c.writeError(w, r, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, toTeamResponse(team))
}

// listKeys answers GET /admin/v1/teams/{id}/keys.
//
//	@Summary	List a team's API keys
//	@Tags		admin
//	@Produce	json
//	@Security	AdminToken
//	@Param		id	path		string	true	"team ID"
//	@Success	200	{object}	keyList
//	@Failure	401	{object}	errorBody	"not signed in, or wrong admin token"
//	@Failure	404	{object}	errorBody	"no such team"
//	@Failure	429	{object}	errorBody	"too many failed logins from this IP"
//	@Router		/admin/v1/teams/{id}/keys [get]
func (c *AdminController) listKeys(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, teamadmin.ErrTeamNotFound)
	if !ok {
		return
	}
	keys, err := c.service.Keys(r.Context(), id)
	if err != nil {
		c.writeError(w, r, err)
		return
	}
	now := c.now()
	list := keyList{Data: make([]keyResponse, 0, len(keys))}
	for _, key := range keys {
		list.Data = append(list.Data, toKeyResponse(key, now))
	}
	httpapi.WriteJSON(w, http.StatusOK, list)
}

// issueKey answers POST /admin/v1/teams/{id}/keys.
//
//	@Summary		Issue an API key
//	@Description	The answer holds the key itself; it is shown this once and never stored.
//	@Tags			admin
//	@Accept			json
//	@Produce		json
//	@Security		AdminToken
//	@Param			id		path		string			true	"team ID"
//	@Param			request	body		issueKeyRequest	true	"the key"
//	@Success		201		{object}	issuedKeyResponse
//	@Failure		400		{object}	errorBody	"invalid key"
//	@Failure		401		{object}	errorBody	"not signed in, or wrong admin token"
//	@Failure		403		{object}	errorBody	"only an admin may do this"
//	@Failure		404		{object}	errorBody	"no such team"
//	@Failure		409		{object}	errorBody	"team is archived"
//	@Failure		429		{object}	errorBody	"too many failed logins from this IP"
//	@Router			/admin/v1/teams/{id}/keys [post]
func (c *AdminController) issueKey(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, teamadmin.ErrTeamNotFound)
	if !ok {
		return
	}
	var body issueKeyRequest
	if !decodeAdminBody(w, r, &body) {
		return
	}
	var expiresAt time.Time
	if body.ExpiresAt != nil {
		expiresAt = *body.ExpiresAt
	}
	issued, err := c.service.IssueKey(r.Context(), callerOf(r.Context()).name(), id, body.Name, expiresAt)
	if err != nil {
		c.writeError(w, r, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusCreated, issuedKeyResponse{
		keyResponse: toKeyResponse(issued.Key, issued.Key.CreatedAt()), Key: issued.Plaintext,
	})
}

// revokeKey answers POST /admin/v1/keys/{id}/revoke.
//
//	@Summary	Revoke an API key
//	@Tags		admin
//	@Produce	json
//	@Security	AdminToken
//	@Param		id	path		string	true	"key ID"
//	@Success	200	{object}	keyResponse
//	@Failure	401	{object}	errorBody	"not signed in, or wrong admin token"
//	@Failure	403	{object}	errorBody	"only an admin may do this"
//	@Failure	404	{object}	errorBody	"no such key"
//	@Failure	409	{object}	errorBody	"key is already revoked"
//	@Failure	429	{object}	errorBody	"too many failed logins from this IP"
//	@Router		/admin/v1/keys/{id}/revoke [post]
func (c *AdminController) revokeKey(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, teamadmin.ErrKeyNotFound)
	if !ok {
		return
	}
	key, err := c.service.RevokeKey(r.Context(), callerOf(r.Context()).name(), id)
	if err != nil {
		c.writeError(w, r, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, toKeyResponse(key, c.now()))
}

// writeError maps a use-case error to its status; unknown errors are logged
// and answered 500 without detail.
func (c *AdminController) writeError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case isValidationError(err):
		writeError(w, http.StatusBadRequest, codeInvalidRequest, err.Error())
	case errors.Is(err, teamadmin.ErrTeamNotFound), errors.Is(err, teamadmin.ErrKeyNotFound):
		writeError(w, http.StatusNotFound, httpapi.CodeNotFound, err.Error())
	case errors.Is(err, teamadmin.ErrSlugTaken), errors.Is(err, tenancy.ErrTeamArchived),
		errors.Is(err, tenancy.ErrAlreadyRevoked):
		writeError(w, http.StatusConflict, codeConflict, err.Error())
	default:
		writeInternalError(w, r, c.log, "admin request failed", err)
	}
}

// isValidationError reports whether err is the caller's bad input.
func isValidationError(err error) bool {
	for _, invalid := range []error{
		tenancy.ErrInvalidSlug, tenancy.ErrInvalidName, tenancy.ErrInvalidRate, tenancy.ErrInvalidBurst,
		tenancy.ErrInvalidBudget, tenancy.ErrInvalidExpiry, teamadmin.ErrNoChanges,
	} {
		if errors.Is(err, invalid) {
			return true
		}
	}
	return false
}

// decodeAdminBody reads a JSON body into body, answering 400 when it can't.
func decodeAdminBody(w http.ResponseWriter, r *http.Request, body any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxAdminBodyBytes))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(body); err != nil {
		if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
			writeError(w, http.StatusRequestEntityTooLarge, codeRequestTooLarge, "request body is too large")
			return false
		}
		writeError(w, http.StatusBadRequest, codeInvalidRequest, "request body is not valid JSON: "+err.Error())
		return false
	}
	return true
}

// pathID returns the {id} path value. IDs are UUIDs, so anything else names
// nothing and is answered 404 with notFound.
func pathID(w http.ResponseWriter, r *http.Request, notFound error) (string, bool) {
	id := r.PathValue("id")
	if _, err := uuid.Parse(id); err != nil {
		writeError(w, http.StatusNotFound, httpapi.CodeNotFound, notFound.Error())
		return "", false
	}
	return id, true
}
