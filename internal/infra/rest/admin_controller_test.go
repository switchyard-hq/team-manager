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
	"github.com/switchyard-hq/go-service-kit/httpapi"
	"github.com/switchyard-hq/go-service-kit/httpserver"

	"github.com/switchyard-hq/team-manager/internal/app/teamadmin"
	"github.com/switchyard-hq/team-manager/internal/domain/tenancy"
)

const (
	teamID   = "0193f1c2-7b1e-7cc0-9a3e-1f2d3c4b5a69"
	keyID    = "0193f1c2-8c2f-7dd1-8b4f-2e3d4c5b6a70"
	teamPath = "/admin/v1/teams/" + teamID
)

var adminNow = time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC) //nolint:gochecknoglobals // a fixed clock

// fakeAdmin answers every use case with err, or with a fixed team and key.
type fakeAdmin struct{ err error }

func (f *fakeAdmin) CreateTeam(context.Context, string, teamadmin.NewTeam) (*tenancy.Team, error) {
	return f.team(), f.err
}

func (f *fakeAdmin) UpdateTeam(context.Context, string, string, teamadmin.TeamChanges) (*tenancy.Team, error) {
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

// Request handling and the admin token are covered end to end
// (cmd/team-manager/teams_test.go); these tests cover how each use-case
// error is answered.

func adminCall(t *testing.T, handler http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+testAdminToken)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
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
		"team not found":  {teamadmin.ErrTeamNotFound, http.StatusNotFound, httpapi.CodeNotFound},
		"slug taken":      {teamadmin.ErrSlugTaken, http.StatusConflict, codeConflict},
		"archived":        {tenancy.ErrTeamArchived, http.StatusConflict, codeConflict},
		"already revoked": {tenancy.ErrAlreadyRevoked, http.StatusConflict, codeConflict},
		"unexpected":      {errors.New("database down"), http.StatusInternalServerError, httpapi.CodeInternal},
	}
	for name, testCase := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var logs bytes.Buffer
			handler := newAdminHandler(t, &fakeAdmin{err: testCase.err}, &logs)
			recorder := adminCall(t, handler, http.MethodGet, "/admin/v1/teams", "")
			assert.Equal(t, testCase.want, recorder.Code)
			var body errorBody
			require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &body))
			assert.Equal(t, testCase.code, body.Error.Code)
			if testCase.want == http.StatusInternalServerError {
				assert.Equal(t, "internal error", body.Error.Message, "no detail leaks")
				assert.Contains(t, logs.String(), "database down")
			}
		})
	}
}

func TestNewHandler_LeavesAdminOutWhenOff(t *testing.T) {
	t.Parallel()
	handler := NewHandler(slog.Default(), Controllers{
		Health: NewHealthController(httpserver.NewHealth(nil)), Docs: NewDocsController(),
	})
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/admin/v1/teams", nil))
	assert.Equal(t, http.StatusNotFound, recorder.Code)
}
