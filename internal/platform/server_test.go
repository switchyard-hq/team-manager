package platform

import (
	"context"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	waitFor = 2 * time.Second
	tick    = 10 * time.Millisecond
)

type testServer struct {
	url    string
	cancel context.CancelFunc
	done   chan error
}

func startTestServer(t *testing.T, handler http.Handler, drainTimeout time.Duration) *testServer {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	server := &testServer{url: "http://" + listener.Addr().String(), cancel: cancel, done: make(chan error, 1)}
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: time.Second}
	go func() { server.done <- Serve(ctx, srv, listener, drainTimeout) }()
	t.Cleanup(cancel)
	return server
}

func (server *testServer) requireStopped(t *testing.T) {
	t.Helper()
	select {
	case err := <-server.done:
		require.NoError(t, err)
	case <-time.After(waitFor):
		require.Fail(t, "Serve did not return")
	}
}

// get reports whether a GET to url got any response.
func get(client *http.Client, url string) bool {
	resp, err := client.Get(url)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return true
}

func TestServe_ShutsDownOnCancel(t *testing.T) {
	t.Parallel()
	server := startTestServer(t, http.NotFoundHandler(), time.Second)
	server.cancel()
	server.requireStopped(t)
}

func TestServe_DrainsInFlightBeforeExit(t *testing.T) {
	t.Parallel()
	started, release := make(chan struct{}), make(chan struct{})
	server := startTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release
		_, _ = io.WriteString(w, "done")
	}), waitFor)
	body := make(chan string, 1)
	go func() {
		resp, err := http.Get(server.url)
		if err != nil {
			body <- err.Error()
			return
		}
		defer func() { _ = resp.Body.Close() }()
		data, _ := io.ReadAll(resp.Body)
		body <- string(data)
	}()
	<-started
	server.cancel()
	assert.Never(t, func() bool { return len(server.done) > 0 }, 100*time.Millisecond, tick,
		"Serve returned before the in-flight request finished")
	close(release)
	assert.Equal(t, "done", <-body)
	server.requireStopped(t)
}

func TestServe_CancelsLongHandlersAfterDrain(t *testing.T) {
	t.Parallel()
	started, cancelled := make(chan struct{}), make(chan struct{})
	server := startTestServer(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
		close(cancelled)
	}), 100*time.Millisecond)
	go get(http.DefaultClient, server.url)
	<-started
	server.cancel()
	assert.Eventually(t, func() bool {
		select {
		case <-cancelled:
			return true
		default:
			return false
		}
	}, waitFor, tick, "handler context was not cancelled after the drain timeout")
	server.requireStopped(t)
}

func TestServe_RefusesNewConnectionsDuringDrain(t *testing.T) {
	t.Parallel()
	started, release := make(chan struct{}), make(chan struct{})
	server := startTestServer(t, http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		select {
		case <-started:
		default:
			close(started)
		}
		<-release
	}), waitFor)
	go get(http.DefaultClient, server.url)
	<-started
	server.cancel()
	client := &http.Client{Timeout: 500 * time.Millisecond}
	assert.Eventually(t, func() bool { return !get(client, server.url) }, waitFor, tick,
		"new connections were accepted during drain")
	close(release)
	server.requireStopped(t)
}

func TestServe_NilHandlerUsesDefaultMux(t *testing.T) {
	t.Parallel()
	server := startTestServer(t, nil, time.Second)
	resp, err := http.Get(server.url + "/no-such-path")
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusNotFound, resp.StatusCode)
	server.cancel()
	server.requireStopped(t)
}

func TestServe_ErrorsOnClosedListener(t *testing.T) {
	t.Parallel()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	_ = listener.Close()
	srv := &http.Server{Handler: http.NotFoundHandler(), ReadHeaderTimeout: time.Second}
	assert.Error(t, Serve(context.Background(), srv, listener, time.Second))
}

func TestListenAndServe_ErrorsOnInvalidAddress(t *testing.T) {
	t.Parallel()
	srv := &http.Server{Addr: "256.0.0.1:99999", ReadHeaderTimeout: time.Second}
	err := ListenAndServe(context.Background(), srv, time.Second)
	require.Error(t, err)
	assert.NotErrorIs(t, err, http.ErrServerClosed)
}

func TestListenAndServe_ServesAndStops(t *testing.T) {
	t.Parallel()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := listener.Addr().String()
	require.NoError(t, listener.Close())

	ctx, cancel := context.WithCancel(context.Background())
	srv := &http.Server{Addr: addr, Handler: http.NotFoundHandler(), ReadHeaderTimeout: time.Second}
	done := make(chan error, 1)
	go func() { done <- ListenAndServe(ctx, srv, time.Second) }()
	assert.Eventually(t, func() bool { return get(http.DefaultClient, "http://"+addr) }, waitFor, tick,
		"ListenAndServe is serving")
	cancel()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(waitFor):
		require.Fail(t, "Run did not stop")
	}
}
