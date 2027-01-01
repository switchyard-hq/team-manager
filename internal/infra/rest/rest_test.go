package rest

import (
	"bytes"
	"context"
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
	"github.com/switchyard-hq/go-service-kit/secret"

	"github.com/switchyard-hq/team-manager/internal/app/keysnapshot"
	"github.com/switchyard-hq/team-manager/internal/app/signin"
)

const testServiceToken = "test-service-token-0123456789abcdef"

var errDatabaseDown = errors.New("database down")

// fakeSnapshots answers with err, or one credential that never expires.
type fakeSnapshots struct{ err error }

func (f fakeSnapshots) Snapshot(context.Context) (keysnapshot.Snapshot, error) {
	return keysnapshot.Snapshot{GeneratedAt: adminNow, Credentials: []keysnapshot.Credential{{
		KeyID: keyID, KeyHash: strings.Repeat("ab", 32),
		Team: keysnapshot.Team{ID: teamID, Slug: "search", BudgetMicros: 50_000_000},
	}}}, f.err
}

// handlerOptions shape newTeamManagerHandler; the zero value is a healthy
// service.
type handlerOptions struct {
	admin         adminService
	snapshots     snapshotReader
	people        peopleService
	signIn        signInService
	signInOptions SignInOptions
	logs          *bytes.Buffer
}

// newTeamManagerHandler is team-manager's whole HTTP handler over fakes.
func newTeamManagerHandler(t *testing.T, options handlerOptions) http.Handler {
	t.Helper()
	if options.admin == nil {
		options.admin = &fakeAdmin{}
	}
	if options.snapshots == nil {
		options.snapshots = fakeSnapshots{}
	}
	if options.signIn == nil {
		options.signIn = &fakeSignIn{err: signin.ErrNoSession}
	}
	if options.logs == nil {
		options.logs = &bytes.Buffer{}
	}
	logger := slog.New(slog.NewJSONHandler(options.logs, nil))
	adminAuth, err := NewAdminAuth(secret.Value(testAdminToken), options.signIn, 0, &fakeAuditor{}, time.Now, logger)
	require.NoError(t, err)
	serviceAuth, err := httpapi.NewServiceAuth(secret.Value(testServiceToken))
	require.NoError(t, err)
	return NewHandler(logger, Controllers{
		Health:      NewHealthController(httpserver.NewHealth(nil)),
		Docs:        NewDocsController(),
		Admin:       NewAdminController(options.admin, adminAuth, func() time.Time { return adminNow }, logger),
		People:      NewPeopleController(options.people, adminAuth, logger),
		SignIn:      NewSignInController(options.signIn, options.signInOptions, adminAuth, serviceAuth, logger),
		KeySnapshot: NewKeySnapshotController(options.snapshots, serviceAuth, logger),
	})
}

// call gets path with authorization (none when empty).
func call(t *testing.T, handler http.Handler, authorization, path string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
	if authorization != "" {
		request.Header.Set("Authorization", authorization)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

func TestNewHandler_LogsRequestsButNotHealthChecks(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	handler := newTeamManagerHandler(t, handlerOptions{logs: &logs})

	call(t, handler, "", "/health")
	call(t, handler, "", "/ready")
	assert.Empty(t, logs.String(), "probes are not logged")

	call(t, handler, "", "/nope")
	assert.Contains(t, logs.String(), "/nope")
	assert.Contains(t, logs.String(), "request_id")
}

func TestNewHandler_RefusesInTheErrorShape(t *testing.T) {
	t.Parallel()
	handler := newTeamManagerHandler(t, handlerOptions{})
	tests := map[string]struct {
		method, path, code string
		status             int
	}{
		"unknown path": {http.MethodGet, "/nope", httpapi.CodeNotFound, http.StatusNotFound},
		"wrong method": {http.MethodDelete, "/health", httpapi.CodeMethodNotAllowed, http.StatusMethodNotAllowed},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, httptest.NewRequestWithContext(t.Context(), test.method, test.path, nil))
			assert.Equal(t, test.status, recorder.Code)
			assert.Contains(t, recorder.Body.String(), `"code":"`+test.code+`"`)
			assert.Equal(t, test.status == http.StatusMethodNotAllowed, recorder.Header().Get("Allow") != "")
		})
	}
}
