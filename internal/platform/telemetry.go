package platform

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"go.opentelemetry.io/contrib/bridges/otelslog"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

// TelemetryEndpoints are the OTLP/HTTP URLs, path included, that traces
// and logs are sent to (Tempo: http://tempo:4318/v1/traces; Loki:
// http://loki:3100/otlp/v1/logs). An empty URL turns that signal off.
type TelemetryEndpoints struct {
	Traces string
	Logs   string
}

// Telemetry is the service's tracer provider and, when logs are exported,
// the log handler that sends them. Nothing here is global: the tracer
// provider is passed to what traces.
type Telemetry struct {
	// Tracer creates spans; a no-op provider when traces are off.
	Tracer trace.TracerProvider
	// Propagator carries trace context across HTTP and Kafka (W3C).
	Propagator propagation.TextMapPropagator
	// LogHandler exports log records; nil when logs are off.
	LogHandler slog.Handler

	shutdowns []func(context.Context) error
}

// SetupTelemetry builds the exporters for the endpoints given; with none,
// tracing is a no-op and LogHandler is nil. Shutdown flushes what is
// buffered.
func SetupTelemetry(ctx context.Context, service, version string, endpoints TelemetryEndpoints) (*Telemetry, error) {
	telemetry := &Telemetry{
		Tracer:     noop.NewTracerProvider(),
		Propagator: propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}),
	}
	if endpoints.Traces == "" && endpoints.Logs == "" {
		return telemetry, nil
	}
	serviceResource := resource.NewWithAttributes(semconv.SchemaURL,
		semconv.ServiceName(service), semconv.ServiceVersion(version))
	if endpoints.Traces != "" {
		exporter, err := otlptracehttp.New(ctx, otlptracehttp.WithEndpointURL(endpoints.Traces))
		if err != nil {
			return nil, fmt.Errorf("trace exporter: %w", err)
		}
		provider := sdktrace.NewTracerProvider(sdktrace.WithBatcher(exporter), sdktrace.WithResource(serviceResource))
		telemetry.Tracer = provider
		telemetry.shutdowns = append(telemetry.shutdowns, provider.Shutdown)
	}
	if endpoints.Logs != "" {
		exporter, err := otlploghttp.New(ctx, otlploghttp.WithEndpointURL(endpoints.Logs))
		if err != nil {
			return nil, errors.Join(fmt.Errorf("log exporter: %w", err), telemetry.Shutdown(ctx))
		}
		provider := sdklog.NewLoggerProvider(sdklog.WithProcessor(sdklog.NewBatchProcessor(exporter)),
			sdklog.WithResource(serviceResource))
		telemetry.LogHandler = otelslog.NewHandler(service, otelslog.WithLoggerProvider(provider))
		telemetry.shutdowns = append(telemetry.shutdowns, provider.Shutdown)
	}
	return telemetry, nil
}

// Shutdown sends what is buffered and stops the exporters.
func (t *Telemetry) Shutdown(ctx context.Context) error {
	var errs []error
	for _, shutdown := range t.shutdowns {
		if err := shutdown(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
