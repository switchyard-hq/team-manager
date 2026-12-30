package main

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRun_RejectsBadArguments(t *testing.T) {
	t.Parallel()
	logger := slog.New(slog.DiscardHandler)
	require.ErrorContains(t, run(t.Context(), []string{"-nope"}, logger), "parse flags")
	require.ErrorIs(t, run(t.Context(), []string{"extra"}, logger), errUnexpectedArgs)
	require.ErrorContains(t, run(t.Context(), []string{"-port", "-1"}, logger), "listen")
}

func TestServe_StopsCleanly(t *testing.T) {
	t.Parallel()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- serve(ctx, listener, http.NotFoundHandler()) }()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+listener.Addr().String(), nil)
	require.NoError(t, err)
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	_, _ = io.Copy(io.Discard, response.Body)
	require.NoError(t, response.Body.Close())
	assert.Equal(t, http.StatusNotFound, response.StatusCode)
	stop()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(shutdownTimeout):
		t.Fatal("serve did not stop")
	}
}
