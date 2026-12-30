package rest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/switchyard-hq/team-manager/internal/app/signin"
	"github.com/switchyard-hq/team-manager/internal/platform"
)

const testAdminToken = "test-admin-token-0123456789abcdef"

// fakeAuditor records failed logins.
type fakeAuditor struct {
	mu  sync.Mutex
	ips []string
	err error
}

func (f *fakeAuditor) RecordAuthFailure(_ context.Context, clientIP string, _ time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ips = append(f.ips, clientIP)
	return f.err
}

// testClock is a settable clock.
type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func newTestAuth(t *testing.T, audit authAuditor, clock *testClock, logs *bytes.Buffer) *AdminAuth {
	t.Helper()
	logger := slog.New(slog.NewJSONHandler(logs, nil))
	sessions := &fakeSignIn{err: signin.ErrNoSession}
	auth, err := NewAdminAuth(platform.Secret(testAdminToken), sessions, 0, audit, clock.Now, logger)
	require.NoError(t, err)
	return auth
}

func callGuarded(t *testing.T, auth *AdminAuth, header string) *httptest.ResponseRecorder {
	t.Helper()
	handler := auth.guard(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/admin/v1/teams", nil)
	request.RemoteAddr = "203.0.113.7:51000"
	if header != "" {
		request.Header.Set("Authorization", header)
	}
	recorder := httptest.NewRecorder()
	handler(recorder, request)
	return recorder
}

func TestNewAdminAuth_WeakTokenRejected(t *testing.T) {
	t.Parallel()
	_, err := NewAdminAuth(platform.Secret("short"), nil, 0, &fakeAuditor{}, time.Now, slog.Default())
	require.ErrorIs(t, err, ErrWeakAdminToken)
}

func TestAdminAuth_RequiresTheToken(t *testing.T) {
	t.Parallel()
	audit := &fakeAuditor{}
	auth := newTestAuth(t, audit, &testClock{now: time.Now()}, &bytes.Buffer{})

	assert.Equal(t, http.StatusNoContent, callGuarded(t, auth, "Bearer "+testAdminToken).Code)
	for _, header := range []string{"", testAdminToken, "Bearer wrong", "Basic " + testAdminToken} {
		recorder := callGuarded(t, auth, header)
		assert.Equal(t, http.StatusUnauthorized, recorder.Code, header)
		assert.Contains(t, recorder.Header().Get("WWW-Authenticate"), "Bearer")
		assert.Contains(t, recorder.Body.String(), `"code":"unauthorized"`)
	}
	assert.Equal(t, []string{"203.0.113.7", "203.0.113.7", "203.0.113.7"}, audit.ips,
		"a request with no token at all guesses nothing")
}

func TestAdminAuth_LocksOutAfterFiveFailures(t *testing.T) {
	t.Parallel()
	clock := &testClock{now: time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)}
	auth := newTestAuth(t, &fakeAuditor{}, clock, &bytes.Buffer{})

	for range defaultMaxAuthFailures {
		require.Equal(t, http.StatusUnauthorized, callGuarded(t, auth, "Bearer wrong").Code)
	}
	clock.advance(20 * time.Second)
	locked := callGuarded(t, auth, "Bearer "+testAdminToken)
	assert.Equal(t, http.StatusTooManyRequests, locked.Code, "even the right token waits out the lockout")
	assert.Equal(t, "40", locked.Header().Get("Retry-After"))
	assert.Contains(t, locked.Body.String(), `"code":"too_many_attempts"`)

	clock.advance(40 * time.Second)
	assert.Equal(t, http.StatusNoContent, callGuarded(t, auth, "Bearer "+testAdminToken).Code)
}

func TestAdminAuth_FailuresOutsideTheWindowDoNotAddUp(t *testing.T) {
	t.Parallel()
	clock := &testClock{now: time.Now()}
	auth := newTestAuth(t, &fakeAuditor{}, clock, &bytes.Buffer{})
	for range defaultMaxAuthFailures - 1 {
		callGuarded(t, auth, "Bearer wrong")
	}
	clock.advance(authFailureWindow)
	callGuarded(t, auth, "Bearer wrong")
	assert.Equal(t, http.StatusNoContent, callGuarded(t, auth, "Bearer "+testAdminToken).Code)
}

func TestAdminAuth_AuditErrorIsLogged(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	auth := newTestAuth(t, &fakeAuditor{err: errors.New("database down")}, &testClock{now: time.Now()}, &logs)
	assert.Equal(t, http.StatusUnauthorized, callGuarded(t, auth, "Bearer wrong").Code)
	assert.Contains(t, logs.String(), "audit failed admin login")
	assert.NotContains(t, logs.String(), "wrong", "the token sent is never logged")
}

func TestAdminAuth_PrunesExpiredWindows(t *testing.T) {
	t.Parallel()
	clock := &testClock{now: time.Now()}
	auth := newTestAuth(t, &fakeAuditor{}, clock, &bytes.Buffer{})
	for i := range pruneFailuresOver {
		auth.fail(t.Context(), fmt.Sprintf("10.0.%d.%d", i/256, i%256), clock.Now())
	}
	clock.advance(authFailureWindow)
	auth.fail(t.Context(), "203.0.113.9", clock.Now())
	auth.mu.Lock()
	defer auth.mu.Unlock()
	assert.Len(t, auth.failed, 1)
}

func TestClientIP_FallsBackToRemoteAddr(t *testing.T) {
	t.Parallel()
	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	request.RemoteAddr = "not-a-host-port"
	request.Header.Set("X-Forwarded-For", "1.2.3.4")
	assert.Equal(t, "not-a-host-port", clientIP(request), "proxy headers are not trusted")
}
