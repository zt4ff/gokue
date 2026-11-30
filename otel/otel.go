// Package gokueotel adds OpenTelemetry tracing and metrics to gokue queues.
//
// Middleware starts a span for every job attempt:
//
//	q, err := gokue.NewQueue(gokue.WithMiddleware(gokueotel.Middleware()))
//
// RegisterMetrics exports the queue's Stats and JobStats as observable
// instruments, read on each collection:
//
//	reg, err := gokueotel.RegisterMetrics(q)
//	defer reg.Unregister()
//
// Both use the global providers unless WithTracerProvider or
// WithMeterProvider is passed.
package gokueotel

import (
	"context"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/zt4ff/gokue/v2"
	"github.com/zt4ff/gokue/v2/stats"
)

// ScopeName is the instrumentation scope of the tracer and meter.
const ScopeName = "github.com/zt4ff/gokue/otel/v2"

// Attribute keys set on spans and metrics.
const (
	JobNameKey    = attribute.Key("gokue.job.name")
	JobAttemptKey = attribute.Key("gokue.job.attempt")
)

// Option configures Middleware and RegisterMetrics.
type Option func(*options)

type options struct {
	tp trace.TracerProvider
	mp metric.MeterProvider
}

// WithTracerProvider sets the tracer provider. The default is otel.GetTracerProvider().
func WithTracerProvider(tp trace.TracerProvider) Option { return func(o *options) { o.tp = tp } }

// WithMeterProvider sets the meter provider. The default is otel.GetMeterProvider().
func WithMeterProvider(mp metric.MeterProvider) Option { return func(o *options) { o.mp = mp } }

func newOptions(opts []Option) options {
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	if o.tp == nil {
		o.tp = otel.GetTracerProvider()
	}
	if o.mp == nil {
		o.mp = otel.GetMeterProvider()
	}
	return o
}

// Middleware returns a gokue.Middleware that runs each attempt in a consumer
// span named "process <job name>". The span is a child of any span in the
// job's context: for in-memory queues that is the context passed to Submit.
// A failed attempt records the error and sets the span status to Error. The
// span's context is passed to the job, so spans the job starts nest under it.
func Middleware(opts ...Option) gokue.Middleware {
	tracer := newOptions(opts).tp.Tracer(ScopeName)
	return func(next gokue.ProcessFunc) gokue.ProcessFunc {
		return func(ctx context.Context, a gokue.Attempt) error {
			ctx, span := tracer.Start(ctx, "process "+a.Name,
				trace.WithSpanKind(trace.SpanKindConsumer),
				trace.WithAttributes(
					attribute.String("messaging.system", "gokue"),
					attribute.String("messaging.operation.type", "process"),
					JobNameKey.String(a.Name),
					JobAttemptKey.Int(a.Number),
				))
			defer span.End()
			err := next(ctx, a)
			if err != nil {
				span.RecordError(err)
				span.SetStatus(codes.Error, err.Error())
			}
			return err
		}
	}
}

// Source is the part of *gokue.Queue that RegisterMetrics reads.
type Source interface {
	Stats() stats.Snapshot
	JobStats() map[string]stats.JobSnapshot
}

// RegisterMetrics registers observable instruments that report src's
// statistics. Counters carry the gokue.job.name attribute; sum them for
// queue totals. Call Unregister on the result when the queue is closed.
func RegisterMetrics(src Source, opts ...Option) (metric.Registration, error) {
	m := newOptions(opts).mp.Meter(ScopeName)

	var (
		counters []metric.Int64ObservableCounter
		gauges   []metric.Int64ObservableGauge
		errs     []error
	)
	counter := func(name, desc string) metric.Int64ObservableCounter {
		c, err := m.Int64ObservableCounter(name, metric.WithDescription(desc), metric.WithUnit("{job}"))
		errs = append(errs, err)
		counters = append(counters, c)
		return c
	}
	gauge := func(name, desc string) metric.Int64ObservableGauge {
		g, err := m.Int64ObservableGauge(name, metric.WithDescription(desc), metric.WithUnit("{job}"))
		errs = append(errs, err)
		gauges = append(gauges, g)
		return g
	}
	enqueued := counter("gokue.jobs.enqueued", "Jobs accepted by Submit, TrySubmit or Run.")
	processed := counter("gokue.jobs.processed", "Jobs that finished successfully.")
	failed := counter("gokue.jobs.failed", "Jobs that failed after their last attempt.")
	retried := counter("gokue.jobs.retried", "Retry attempts scheduled.")
	dropped := counter("gokue.jobs.dropped", "Jobs rejected or abandoned without running to completion.")
	predicate := counter("gokue.jobs.retry_predicate_failed", "Failures not retried because the retry predicate returned false.")
	durTotal, err := m.Float64ObservableCounter("gokue.job.duration", metric.WithUnit("s"),
		metric.WithDescription("Total time from first attempt to final outcome of finished jobs, including retry backoff."))
	errs = append(errs, err)
	durMax, err := m.Float64ObservableGauge("gokue.job.duration.max", metric.WithUnit("s"),
		metric.WithDescription("Longest time from first attempt to final outcome of a finished job."))
	errs = append(errs, err)
	depth := gauge("gokue.queue.depth", "Jobs waiting in the queue.")
	scheduled := gauge("gokue.jobs.scheduled", "In-memory jobs waiting for their run time (delayed jobs and retry backoff).")
	running := gauge("gokue.jobs.running", "Jobs currently executing.")
	idle, err := m.Int64ObservableGauge("gokue.workers.idle", metric.WithUnit("{worker}"),
		metric.WithDescription("Workers not currently running a job."))
	errs = append(errs, err)
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}

	instruments := []metric.Observable{durTotal, durMax, idle}
	for _, c := range counters {
		instruments = append(instruments, c)
	}
	for _, g := range gauges {
		instruments = append(instruments, g)
	}
	return m.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		s := src.Stats()
		o.ObserveInt64(depth, int64(s.QueueDepth))
		o.ObserveInt64(scheduled, int64(s.Scheduled))
		o.ObserveInt64(running, int64(s.Running))
		o.ObserveInt64(idle, int64(s.IdleWorkers))
		for name, j := range src.JobStats() {
			attrs := metric.WithAttributeSet(attribute.NewSet(JobNameKey.String(name)))
			o.ObserveInt64(enqueued, int64(j.Enqueued), attrs)
			o.ObserveInt64(processed, int64(j.Processed), attrs)
			o.ObserveInt64(failed, int64(j.Failed), attrs)
			o.ObserveInt64(retried, int64(j.Retried), attrs)
			o.ObserveInt64(dropped, int64(j.Dropped), attrs)
			o.ObserveInt64(predicate, int64(j.RetryPredicatesFailed), attrs)
			o.ObserveFloat64(durTotal, j.TotalDuration.Seconds(), attrs)
			o.ObserveFloat64(durMax, j.MaxDuration.Seconds(), attrs)
		}
		return nil
	}, instruments...)
}
