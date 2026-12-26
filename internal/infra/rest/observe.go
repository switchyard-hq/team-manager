package rest

import (
	"context"
	"net/http"
	"strings"
	"time"

	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

// RequestObserver is told about every request, for metrics.
type RequestObserver interface {
	RequestStarted(ctx context.Context)
	// RequestFinished reports the route pattern that served the request
	// ("unmatched" when none did), its method, status and duration.
	RequestFinished(ctx context.Context, route, method string, status int, elapsed time.Duration)
}

// GatewayObserver is told about the gateway's own work, for metrics.
type GatewayObserver interface {
	// Overhead is the time a served chat request spent outside the router
	// (key check, rate limit, budget, encoding): the gateway's cost.
	Overhead(ctx context.Context, overhead time.Duration)
	RateLimited(ctx context.Context, team string)
	RateLimiterFailed(ctx context.Context)
}

// Tracing starts a server span for every request, joining the caller's
// trace when the request carries one (W3C traceparent). Zero values trace
// nothing.
type Tracing struct {
	Tracer     trace.Tracer
	Propagator propagation.TextMapPropagator
}

// unmatched labels requests no route served.
const unmatched = "unmatched"

// observe traces every request and tells observer about it, and records
// when each one arrived for the handlers that measure overhead.
func observe(observer RequestObserver, tracing Tracing, next http.Handler) http.Handler {
	if tracing.Tracer == nil {
		tracing.Tracer = noop.NewTracerProvider().Tracer("")
	}
	if tracing.Propagator == nil {
		tracing.Propagator = propagation.NewCompositeTextMapPropagator()
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ctx := tracing.Propagator.Extract(r.Context(), propagation.HeaderCarrier(r.Header))
		ctx, span := tracing.Tracer.Start(ctx, r.Method, trace.WithSpanKind(trace.SpanKindServer),
			trace.WithAttributes(semconv.HTTPRequestMethodKey.String(r.Method)))
		defer span.End()
		r = r.WithContext(ctx)
		if observer != nil {
			observer.RequestStarted(ctx)
		}
		recorder := &statusWriter{ResponseWriter: w}
		next.ServeHTTP(recorder, r)
		route, status := unmatched, recorder.statusOrOK()
		if _, path, ok := strings.Cut(r.Pattern, " "); ok { // the mux set "METHOD /path"
			route = path
			span.SetName(r.Method + " " + route)
			span.SetAttributes(semconv.HTTPRoute(route))
		}
		span.SetAttributes(semconv.HTTPResponseStatusCode(status))
		if status >= http.StatusInternalServerError {
			span.SetStatus(codes.Error, http.StatusText(status))
		}
		if observer != nil {
			observer.RequestFinished(ctx, route, r.Method, status, time.Since(start))
		}
	})
}

// statusWriter records the status and keeps streaming working.
type statusWriter struct {
	http.ResponseWriter

	status int
}

func (s *statusWriter) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusWriter) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	return s.ResponseWriter.Write(b) //nolint:wrapcheck // the writer's own error, as net/http returns it
}

func (s *statusWriter) statusOrOK() int {
	if s.status == 0 {
		return http.StatusOK
	}
	return s.status
}
