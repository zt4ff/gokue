package prometheus_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	gokueprom "github.com/zt4ff/gokue/metrics/prometheus/v2"
	"github.com/zt4ff/gokue/v2"
	"github.com/zt4ff/gokue/v2/stats"
)

type fakeSource struct {
	s    stats.Snapshot
	jobs map[string]stats.JobSnapshot
}

func (f fakeSource) Stats() stats.Snapshot                  { return f.s }
func (f fakeSource) JobStats() map[string]stats.JobSnapshot { return f.jobs }

func TestCollectorExposesStats(t *testing.T) {
	src := fakeSource{
		s: stats.Snapshot{QueueDepth: 3, Scheduled: 2, Running: 1, IdleWorkers: 4},
		jobs: map[string]stats.JobSnapshot{
			"email": {Enqueued: 5, Processed: 3, Failed: 1, Retried: 2, Dropped: 1, RetryPredicatesFailed: 1,
				TotalDuration: 2 * time.Second, MaxDuration: 1500 * time.Millisecond},
		},
	}
	c := gokueprom.New(src, gokueprom.WithConstLabels(prometheus.Labels{"queue": "q1"}))
	want := `
# HELP gokue_jobs_enqueued_total Jobs accepted by Submit, TrySubmit or Run.
# TYPE gokue_jobs_enqueued_total counter
gokue_jobs_enqueued_total{job="email",queue="q1"} 5
# HELP gokue_jobs_failed_total Jobs that failed after their last attempt.
# TYPE gokue_jobs_failed_total counter
gokue_jobs_failed_total{job="email",queue="q1"} 1
# HELP gokue_job_duration_seconds_max Longest time from first attempt to final outcome of a finished job.
# TYPE gokue_job_duration_seconds_max gauge
gokue_job_duration_seconds_max{job="email",queue="q1"} 1.5
# HELP gokue_job_duration_seconds_total Total time from first attempt to final outcome of finished jobs, including retry backoff.
# TYPE gokue_job_duration_seconds_total counter
gokue_job_duration_seconds_total{job="email",queue="q1"} 2
# HELP gokue_queue_depth Jobs waiting in the queue.
# TYPE gokue_queue_depth gauge
gokue_queue_depth{queue="q1"} 3
# HELP gokue_workers_idle Workers not currently running a job.
# TYPE gokue_workers_idle gauge
gokue_workers_idle{queue="q1"} 4
`
	if err := testutil.CollectAndCompare(c, strings.NewReader(want),
		"gokue_jobs_enqueued_total", "gokue_jobs_failed_total", "gokue_job_duration_seconds_max",
		"gokue_job_duration_seconds_total", "gokue_queue_depth", "gokue_workers_idle"); err != nil {
		t.Fatal(err)
	}
	if n := testutil.CollectAndCount(c); n != 12 {
		t.Fatalf("collected %d metrics, want 12", n)
	}
	if problems, err := testutil.CollectAndLint(c); err != nil || len(problems) > 0 {
		t.Fatalf("lint: %v %v", problems, err)
	}
}

func TestCollectorNamespace(t *testing.T) {
	c := gokueprom.New(fakeSource{}, gokueprom.WithNamespace("app"))
	want := "# HELP app_queue_depth Jobs waiting in the queue.\n# TYPE app_queue_depth gauge\napp_queue_depth 0\n"
	if err := testutil.CollectAndCompare(c, strings.NewReader(want), "app_queue_depth"); err != nil {
		t.Fatal(err)
	}
}

type okJob struct{}

func (okJob) Process(context.Context) error { return nil }
func (okJob) Name() string                  { return "ok" }

type badJob struct{}

func (badJob) Process(context.Context) error { return errors.New("boom") }
func (badJob) Name() string                  { return "bad" }

func TestCollectorWithQueue(t *testing.T) {
	q, err := gokue.NewQueue(gokue.WithWorkerCount(2), gokue.WithMaxRetries(0))
	if err != nil {
		t.Fatal(err)
	}
	reg := prometheus.NewPedanticRegistry()
	reg.MustRegister(gokueprom.New(q))

	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if err := q.Submit(ctx, okJob{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := q.Submit(ctx, badJob{}); err != nil {
		t.Fatal(err)
	}
	if err := q.Close(ctx); err != nil {
		t.Fatal(err)
	}

	want := `
# HELP gokue_jobs_processed_total Jobs that finished successfully.
# TYPE gokue_jobs_processed_total counter
gokue_jobs_processed_total{job="bad"} 0
gokue_jobs_processed_total{job="ok"} 3
# HELP gokue_jobs_failed_total Jobs that failed after their last attempt.
# TYPE gokue_jobs_failed_total counter
gokue_jobs_failed_total{job="bad"} 1
gokue_jobs_failed_total{job="ok"} 0
`
	if err := testutil.GatherAndCompare(reg, strings.NewReader(want),
		"gokue_jobs_processed_total", "gokue_jobs_failed_total"); err != nil {
		t.Fatal(err)
	}
}
