package platform

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"
)

// forceGrace is how long cancelled handlers get before connections close.
const forceGrace = 2 * time.Second

// ListenAndServe listens on srv.Addr and calls Serve.
func ListenAndServe(ctx context.Context, srv *http.Server, drainTimeout time.Duration) error {
	var listenConfig net.ListenConfig
	listener, err := listenConfig.Listen(ctx, "tcp", srv.Addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", srv.Addr, err)
	}
	return Serve(ctx, srv, listener, drainTimeout)
}

// Serve serves srv on listener until ctx is done, then stops accepting,
// gives in-flight requests drainTimeout, cancels the rest and closes. It owns
// srv (sets BaseContext, wraps Handler; nil means DefaultServeMux).
func Serve(ctx context.Context, srv *http.Server, listener net.Listener, drainTimeout time.Duration) error {
	baseCtx, cancelBase := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelBase()
	srv.BaseContext = func(net.Listener) context.Context { return baseCtx }

	var inflight sync.WaitGroup
	next := srv.Handler
	if next == nil {
		next = http.DefaultServeMux
	}
	srv.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		inflight.Add(1)
		defer inflight.Done()
		next.ServeHTTP(w, r)
	})

	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(listener) }()

	select {
	case err := <-serveErr:
		return fmt.Errorf("serve: %w", err)
	case <-ctx.Done():
	}
	return shutdown(ctx, srv, cancelBase, &inflight, drainTimeout, serveErr)
}

// shutdown drains under an uncancelled copy of ctx bounded by drainTimeout.
func shutdown(
	ctx context.Context,
	srv *http.Server,
	cancelBase context.CancelFunc,
	inflight *sync.WaitGroup,
	drainTimeout time.Duration,
	serveErr <-chan error,
) error {
	drainCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), drainTimeout)
	defer cancel()
	err := srv.Shutdown(drainCtx)
	if errors.Is(err, context.DeadlineExceeded) {
		cancelBase()
		waitWithTimeout(inflight, forceGrace)
		err = srv.Close()
	}
	if serr := <-serveErr; serr != nil && !errors.Is(serr, http.ErrServerClosed) {
		return fmt.Errorf("serve: %w", serr)
	}
	if err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	return nil
}

// waitWithTimeout waits for wg, but no longer than timeout.
func waitWithTimeout(wg *sync.WaitGroup, timeout time.Duration) {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(timeout):
	}
}
