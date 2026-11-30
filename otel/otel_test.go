package gokueotel_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	gokueotel "github.com/zt4ff/gokue/otel/v2"
	"github.com/zt4ff/gokue/v2"
	"github.com/zt4ff/gokue/v2/stats"
)

type funcJob struct {
	name string
	fn   func(context.Context) error
}

func (j funcJob) Name() string                      { return j.name }
func (j funcJob) Process(ctx context.Context) error { return j.fn(ctx) }

func TestMiddlewareSpanPerAttempt(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	q, err := gokue.NewQueue(gokue.WithWorkerCount(1), gokue.WithMaxRetries(1), gokue.WithRetryDelay(0),
		gokue.WithMiddleware(gokueotel.Middleware(gokueotel.WithTracerProvider(tp))))
	if err != nil {
		t.Fatal(err)
	}

	parentCtx, parent := tp.Tracer("test").Start(context.Background(), "request")
	var jobSpan trace.SpanContext
	n := 0
	job := funcJob{name: "email", fn: func(ctx context.Context) error {
		n++
		jobSpan = trace.SpanContextFromContext(ctx)
		if n == 1 {
			return errors.New("smtp down")
		}
		return nil
	}}
	if err := q.Submit(parentCtx, job); err != nil {
		t.Fatal(err)
	}
	parent.End()
	if err := q.Close(context.Background()); err != nil {
		t.Fatal(err)
	}

	var attempts []sdktrace.ReadOnlySpan
	for _, s := range rec.Ended() {
		if s.Name() == "process email" {
			attempts = append(attempts, s)
		}
	}
	if len(attempts) != 2 {
		t.Fatalf("got %d attempt spans, want 2", len(attempts))
	}
	for i, s := range attempts {
		if s.SpanKind() != trace.SpanKindConsumer {
			t.Errorf("span %d kind = %v", i, s.SpanKind())
		}
		if s.Parent().SpanID() != parent.SpanContext().SpanID() {
			t.Errorf("span %d is not a child of the submitting span", i)
		}
		attrs := attribute.NewSet(s.Attributes()...)
		if v, _ := attrs.Value(gokueotel.JobAttemptKey); v.AsInt64() != int64(i+1) {
			t.Errorf("span %d attempt = %v, want %d", i, v, i+1)
		}
		if v, _ := attrs.Value(gokueotel.JobNameKey); v.AsString() != "email" {
			t.Errorf("span %d job name = %v", i, v)
		}
	}
	if st := attempts[0].Status(); st.Code != codes.Error || st.Description != "smtp down" {
		t.Errorf("first attempt status = %+v, want Error smtp down", st)
	}
	if len(attempts[0].Events()) == 0 {
		t.Error("first attempt has no recorded error event")
	}
	if st := attempts[1].Status(); st.Code == codes.Error {
		t.Errorf("second attempt status = %+v, want not Error", st)
	}
	if jobSpan.SpanID() != attempts[1].SpanContext().SpanID() {
		t.Error("job context does not carry the attempt span")
	}
}

type fakeSource struct{}

func (fakeSource) Stats() stats.Snapshot {
	return stats.Snapshot{QueueDepth: 3, Scheduled: 2, Running: 1, IdleWorkers: 4}
}

func (fakeSource) JobStats() map[string]stats.JobSnapshot {
	return map[string]stats.JobSnapshot{
		"email": {Enqueued: 5, Processed: 3, Failed: 1, Retried: 2, Dropped: 1, RetryPredicatesFailed: 1,
			TotalDuration: 2 * time.Second, MaxDuration: 1500 * time.Millisecond},
	}
}

func TestRegisterMetrics(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	reg, err := gokueotel.RegisterMetrics(fakeSource{}, gokueotel.WithMeterProvider(mp))
	if err != nil {
		t.Fatal(err)
	}

	got := collect(t, reader)
	want := map[string]float64{
		"gokue.jobs.enqueued": 5, "gokue.jobs.processed": 3, "gokue.jobs.failed": 1,
		"gokue.jobs.retried": 2, "gokue.jobs.dropped": 1, "gokue.jobs.retry_predicate_failed": 1,
		"gokue.job.duration": 2, "gokue.job.duration.max": 1.5,
		"gokue.queue.depth": 3, "gokue.jobs.scheduled": 2, "gokue.jobs.running": 1, "gokue.workers.idle": 4,
	}
	if len(got) != len(want) {
		t.Fatalf("got %d metrics %v, want %d", len(got), got, len(want))
	}
	for name, v := range want {
		if got[name] != v {
			t.Errorf("%s = %v, want %v", name, got[name], v)
		}
	}

	if err := reg.Unregister(); err != nil {
		t.Fatal(err)
	}
	if got := collect(t, reader); len(got) != 0 {
		t.Fatalf("after Unregister got %v, want none", got)
	}
}

// collect returns each metric's value; per-job metrics must carry gokue.job.name=email.
func collect(t *testing.T, reader sdkmetric.Reader) map[string]float64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	out := map[string]float64{}
	check := func(name string, attrs attribute.Set) {
		if v, ok := attrs.Value(gokueotel.JobNameKey); ok && v.AsString() != "email" {
			t.Errorf("%s job name = %v", name, v)
		}
	}
	for _, sm := range rm.ScopeMetrics {
		if sm.Scope.Name != gokueotel.ScopeName {
			t.Errorf("scope = %q", sm.Scope.Name)
		}
		for _, m := range sm.Metrics {
			switch d := m.Data.(type) {
			case metricdata.Sum[int64]:
				for _, p := range d.DataPoints {
					check(m.Name, p.Attributes)
					out[m.Name] = float64(p.Value)
				}
			case metricdata.Sum[float64]:
				for _, p := range d.DataPoints {
					check(m.Name, p.Attributes)
					out[m.Name] = p.Value
				}
			case metricdata.Gauge[int64]:
				for _, p := range d.DataPoints {
					check(m.Name, p.Attributes)
					out[m.Name] = float64(p.Value)
				}
			case metricdata.Gauge[float64]:
				for _, p := range d.DataPoints {
					check(m.Name, p.Attributes)
					out[m.Name] = p.Value
				}
			default:
				t.Errorf("%s: unexpected data %T", m.Name, m.Data)
			}
		}
	}
	return out
}
