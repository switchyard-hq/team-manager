// Command mock-company-login serves the mock company login
// (internal/mock/companylogin) on its own, so a whole Switchyard stack can
// sign people in with no account at Google or Microsoft. It believes any
// email address: it is test infrastructure, not part of the product.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/switchyard-hq/team-manager/internal/mock/companylogin"
)

const (
	defaultPort       = 8091
	readHeaderTimeout = 5 * time.Second
	shutdownTimeout   = 5 * time.Second
)

var errUnexpectedArgs = errors.New("unexpected arguments")

// options are the command line flags.
type options struct {
	port                            int
	issuer, browserURL, redirectURL string
}

func main() {
	os.Exit(exitCode())
}

// exitCode runs the mock until SIGINT or SIGTERM: 0 after a clean stop.
func exitCode() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(ctx, os.Args[1:], logger); err != nil {
		logger.Error("mock-company-login stopped", slog.Any("error", err))
		return 1
	}
	return 0
}

// run parses args, listens on the port they name and serves until ctx ends.
func run(ctx context.Context, args []string, logger *slog.Logger) error {
	opts, err := parseOptions(args, io.Discard)
	if err != nil {
		return err
	}
	provider, err := companylogin.NewProvider(opts.issuer, opts.browserURL, opts.redirectURL)
	if err != nil {
		return fmt.Errorf("make the provider: %w", err)
	}
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", ":"+strconv.Itoa(opts.port))
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	logger.Info("listening", slog.String("addr", listener.Addr().String()))
	return serve(ctx, listener, provider.Handler())
}

// parseOptions reads the flags; usage and flag errors go to output.
func parseOptions(args []string, output io.Writer) (options, error) {
	flags := flag.NewFlagSet("mock-company-login", flag.ContinueOnError)
	flags.SetOutput(output)
	opts := options{}
	local := "http://localhost:" + strconv.Itoa(defaultPort)
	flags.IntVar(&opts.port, "port", defaultPort, "the port to serve on")
	flags.StringVar(&opts.issuer, "issuer", local, "the URL services reach it at, which names it")
	flags.StringVar(&opts.browserURL, "browser-url", local, "the URL browsers reach it at")
	flags.StringVar(&opts.redirectURL, "redirect-url", "http://localhost:8080/admin/v1/sign-in/callback",
		"the one address it sends people back to")
	if err := flags.Parse(args); err != nil {
		return options{}, fmt.Errorf("parse flags: %w", err)
	}
	if flags.NArg() > 0 {
		return options{}, fmt.Errorf("%w: %v", errUnexpectedArgs, flags.Args())
	}
	return opts, nil
}

// serve answers on listener until ctx ends, then shuts down gracefully.
func serve(ctx context.Context, listener net.Listener, handler http.Handler) error {
	server := &http.Server{Handler: handler, ReadHeaderTimeout: readHeaderTimeout}
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	select {
	case err := <-served:
		return fmt.Errorf("serve: %w", err)
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shut down: %w", err)
	}
	return nil
}
