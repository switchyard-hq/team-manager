package rest

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/switchyard-hq/team-manager/internal/app/teamadmin"
	"github.com/switchyard-hq/team-manager/internal/domain/tenancy"
	"github.com/switchyard-hq/team-manager/internal/platform"
)

const (
	teamID   = "0193f1c2-7b1e-7cc0-9a3e-1f2d3c4b5a69"
	keyID    = "0193f1c2-8c2f-7dd1-8b4f-2e3d4c5b6a70"
	teamPath = "/admin/v1/teams/" + teamID
)

var adminNow = time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC) //nolint:gochecknoglobals // a fixed clock

// fakeAdmin answers every use case with err, or with a fixed team and key.
type fakeAdmin struct {
	err     error
	changes teamadmin.TeamChanges
}

func (f *fakeAdmin) CreateTeam(context.Context, string, teamadmin.NewTeam) (*tenancy.Team, error) {
	return f.team(), f.err
}

func (f *fakeAdmin) UpdateTeam(_ context.Context, _, _ string, changes teamadmin.TeamChanges) (*tenancy.Team, error) {
	f.changes = changes
	return f.team(), f.err
}

func (f *fakeAdmin) ArchiveTeam(context.Context, string, string) (*tenancy.Team, error) {
	team := f.team()
	_ = team.Archive(adminNow)
	return team, f.err
}

func (f *fakeAdmin) Team(context.Context, string) (*tenancy.Team, error) { return f.team(), f.err }

func (f *fakeAdmin) Teams(context.Context) ([]*tenancy.Team, error) {
	return []*tenancy.Team{f.team()}, f.err
}

func (f *fakeAdmin) IssueKey(context.Context, string, string, string, time.Time) (teamadmin.IssuedKey, error) {
	key, plaintext := f.key()
	return teamadmin.IssuedKey{Key: key, Plaintext: plaintext}, f.err
}

func (f *fakeAdmin) RevokeKey(context.Context, string, string) (*tenancy.APIKey, error) {
	key, _ := f.key()
	_ = key.Revoke(adminNow)
	return key, f.err
}

func (f *fakeAdmin) Keys(context.Context, string) ([]*tenancy.APIKey, error) {
	key, _ := f.key()
	return []*tenancy.APIKey{key}, f.err
}

func (f *fakeAdmin) team() *tenancy.Team {
	team, _ := tenancy.NewTeam(teamID, "support-assist", "Support Assist", tenancy.Limits{RPS: 20, Burst: 40}, 7, adminNow)
	return team
}

func (f *fakeAdmin) key() (*tenancy.APIKey, string) {
	key, plaintext, _ := tenancy.GenerateKey(keyID, teamID, "ci", adminNow, time.Time{}, rand.Reader)
	return key, plaintext
}

func newAdminHandler(t *testing.T, service adminService, logs *bytes.Buffer) http.Handler {
	t.Helper()
	return newTeamManagerHandler(t, handlerOptions{admin: service, logs: logs})
}

func adminCall(t *testing.T, handler http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+testAdminToken)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

func TestAdminController_Endpoints(t *testing.T) {
	t.Parallel()
	handler := newAdminHandler(t, &fakeAdmin{}, &bytes.Buffer{})
	tests := map[string]struct {
		method, path, body string
		want               int
		contains           string
	}{
		"list teams": {http.MethodGet, "/admin/v1/teams", "", http.StatusOK, `"slug":"support-assist"`},
		"create team": {
			http.MethodPost, "/admin/v1/teams", `{"slug":"a-b","name":"n","rps":1,"burst":1}`, http.StatusCreated,
			`"budget_micros":7`,
		},
		"get team":    {http.MethodGet, teamPath, "", http.StatusOK, `"rps":20`},
		"update team": {http.MethodPatch, teamPath, `{"budget_micros":5}`, http.StatusOK, `"id":"` + teamID},
		"archive team": {
			http.MethodPost, teamPath + "/archive", "", http.StatusOK, `"archived_at":"2026-12-22T09:00:00Z"`,
		},
		"list keys":  {http.MethodGet, teamPath + "/keys", "", http.StatusOK, `"active":true`},
		"issue key":  {http.MethodPost, teamPath + "/keys", `{"name":"ci"}`, http.StatusCreated, `"key":"sk-sy-`},
		"revoke key": {http.MethodPost, "/admin/v1/keys/" + keyID + "/revoke", "", http.StatusOK, `"active":false`},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			recorder := adminCall(t, handler, tc.method, tc.path, tc.body)
			assert.Equal(t, tc.want, recorder.Code, recorder.Body.String())
			assert.Contains(t, recorder.Body.String(), tc.contains)
			assert.NotContains(t, recorder.Body.String(), "hash", "the key hash never leaves the service")
		})
	}
}

func TestAdminController_ErrorStatuses(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		err  error
		want int
		code string
	}{
		"validation":      {tenancy.ErrInvalidSlug, http.StatusBadRequest, codeInvalidRequest},
		"no changes":      {teamadmin.ErrNoChanges, http.StatusBadRequest, codeInvalidRequest},
		"team not found":  {teamadmin.ErrTeamNotFound, http.StatusNotFound, codeNotFound},
		"slug taken":      {teamadmin.ErrSlugTaken, http.StatusConflict, codeConflict},
		"archived":        {tenancy.ErrTeamArchived, http.StatusConflict, codeConflict},
		"already revoked": {tenancy.ErrAlreadyRevoked, http.StatusConflict, codeConflict},
		"unexpected":      {errors.New("database down"), http.StatusInternalServerError, codeInternal},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var logs bytes.Buffer
			handler := newAdminHandler(t, &fakeAdmin{err: tc.err}, &logs)
			recorder := adminCall(t, handler, http.MethodGet, "/admin/v1/teams", "")
			assert.Equal(t, tc.want, recorder.Code)
			var body errorBody
			require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &body))
			assert.Equal(t, tc.code, body.Error.Code)
			if tc.want == http.StatusInternalServerError {
				assert.Equal(t, "internal error", body.Error.Message, "no detail leaks")
				assert.Contains(t, logs.String(), "database down")
			}
		})
	}
}

func TestAdminController_BadInput(t *testing.T) {
	t.Parallel()
	handler := newAdminHandler(t, &fakeAdmin{}, &bytes.Buffer{})
	tests := map[string]struct {
		method, path, body string
		want               int
	}{
		"not json":          {http.MethodPost, "/admin/v1/teams", `{`, http.StatusBadRequest},
		"unknown field":     {http.MethodPost, "/admin/v1/teams", `{"slug":"a","color":"red"}`, http.StatusBadRequest},
		"rps without burst": {http.MethodPatch, teamPath, `{"rps":5}`, http.StatusBadRequest},
		"id not a uuid":     {http.MethodGet, "/admin/v1/teams/nope", "", http.StatusNotFound},
		"key id not uuid":   {http.MethodPost, "/admin/v1/keys/nope/revoke", "", http.StatusNotFound},
		"bad expiry":        {http.MethodPost, teamPath + "/keys", `{"name":"a","expires_at":"soon"}`, http.StatusBadRequest},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, adminCall(t, handler, tc.method, tc.path, tc.body).Code)
		})
	}
}

func TestAdminController_UpdatePassesOnlyGivenFields(t *testing.T) {
	t.Parallel()
	service := &fakeAdmin{}
	handler := newAdminHandler(t, service, &bytes.Buffer{})
	require.Equal(t, http.StatusOK,
		adminCall(t, handler, http.MethodPatch, "/admin/v1/teams/"+teamID, `{"rps":5,"burst":10}`).Code)
	assert.Equal(t, &tenancy.Limits{RPS: 5, Burst: 10}, service.changes.Limits)
	assert.Nil(t, service.changes.BudgetMicros)
}

func TestAdminController_RoutesNeedTheToken(t *testing.T) {
	t.Parallel()
	handler := newAdminHandler(t, &fakeAdmin{}, &bytes.Buffer{})
	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/admin/v1/teams", nil)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	assert.Equal(t, http.StatusUnauthorized, recorder.Code)
}

func TestNewHandler_LeavesAdminOutWhenOff(t *testing.T) {
	t.Parallel()
	handler := NewHandler(slog.Default(), Controllers{
		Health: NewHealthController(platform.NewHealth(nil)), Docs: NewDocsController(),
	})
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/admin/v1/teams", nil))
	assert.Equal(t, http.StatusNotFound, recorder.Code)
}
