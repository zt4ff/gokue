package dispatcher_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zt4ff/gokue/v2/backend"
	"github.com/zt4ff/gokue/v2/config"
	"github.com/zt4ff/gokue/v2/internal/dispatcher"
	"github.com/zt4ff/gokue/v2/job"
	"github.com/zt4ff/gokue/v2/stats"
)

var errBoom = errors.New("boom")

// peakJob tracks the most concurrent runs of the job.
type peakJob struct {
	running, peak, done atomic.Int64
	hold                time.Duration
}

func (p *peakJob) job() jobFunc {
	return func(context.Context) error {
		n := p.running.Add(1)
		for {
			old := p.peak.Load()
			if n <= old || p.peak.CompareAndSwap(old, n) {
				break
			}
		}
		time.Sleep(p.hold)
		p.running.Add(-1)
		p.done.Add(1)
		return nil
	}
}

func TestLimitConcurrency(t *testing.T) {
	cfg := config.Default()
	cfg.WorkerCount = 6
	cfg.QueueSize = 32
	cfg.Limits = map[string]config.Limit{"email": {Concurrency: 2}}
	d := dispatcher.NewDispatcher(cfg, stats.NewCollector())

	email := &peakJob{hold: 20 * time.Millisecond}
	other := &peakJob{hold: 20 * time.Millisecond}
	for i := 0; i < 10; i++ {
		if err := d.Submit(context.Background(), dispatcher.Task{Name: "email", Job: email.job()}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 4; i++ {
		if err := d.Submit(context.Background(), dispatcher.Task{Name: "other", Job: other.job()}); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if email.done.Load() != 10 || other.done.Load() != 4 {
		t.Fatalf("done = %d email, %d other; want 10 and 4", email.done.Load(), other.done.Load())
	}
	if p := email.peak.Load(); p != 2 {
		t.Fatalf("email peak concurrency = %d, want 2", p)
	}
	if p := other.peak.Load(); p < 2 {
		t.Fatalf("other peak concurrency = %d; limited jobs should not hold back other names", p)
	}
}

func TestLimitConcurrencyCountsRetries(t *testing.T) {
	cfg := config.Default()
	cfg.WorkerCount = 4
	cfg.QueueSize = 8
	cfg.MaxRetries = 2
	cfg.RetryDelay = time.Millisecond
	cfg.BackoffStrategy = config.Constant
	cfg.Limits = map[string]config.Limit{"flaky": {Concurrency: 1}}
	d := dispatcher.NewDispatcher(cfg, stats.NewCollector())

	var running, peak, calls atomic.Int64
	newJob := func() jobFunc {
		var mine atomic.Int64
		return func(context.Context) error {
			n := running.Add(1)
			if n > peak.Load() {
				peak.Store(n)
			}
			time.Sleep(5 * time.Millisecond)
			running.Add(-1)
			calls.Add(1)
			if mine.Add(1) < 3 {
				return errBoom
			}
			return nil
		}
	}
	for i := 0; i < 3; i++ {
		if err := d.Submit(context.Background(), dispatcher.Task{Name: "flaky", Job: newJob()}); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if peak.Load() != 1 || calls.Load() != 9 {
		t.Fatalf("peak %d, calls %d; want 1 and 9", peak.Load(), calls.Load())
	}
}

func TestLimitRate(t *testing.T) {
	cfg := config.Default()
	cfg.WorkerCount = 4
	cfg.QueueSize = 16
	cfg.Limits = map[string]config.Limit{"api": {Rate: 50, Burst: 2}}
	d := dispatcher.NewDispatcher(cfg, stats.NewCollector())

	var starts []time.Time
	startCh := make(chan time.Time, 8)
	job := jobFunc(func(context.Context) error { startCh <- time.Now(); return nil })
	begin := time.Now()
	for i := 0; i < 7; i++ {
		if err := d.Submit(context.Background(), dispatcher.Task{Name: "api", Job: job}); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	close(startCh)
	for s := range startCh {
		starts = append(starts, s)
	}
	if len(starts) != 7 {
		t.Fatalf("ran %d jobs, want 7", len(starts))
	}
	// Burst 2 starts at once; the other 5 need a token each at 50/s.
	if elapsed := time.Since(begin); elapsed < 90*time.Millisecond {
		t.Fatalf("7 jobs at 50/s with burst 2 took %v, want >= 100ms", elapsed)
	}
}

func TestLimitPersistent(t *testing.T) {
	store := backend.NewMemoryStore()
	cfg := storeConfig(t, store)
	cfg.WorkerCount = 4
	cfg.Limits = map[string]config.Limit{job.NameOf(storedJob{}): {Concurrency: 1}}
	collector := stats.NewCollector()
	d := dispatcher.NewDispatcher(cfg, collector)

	var running, peak atomic.Int64
	j := behave(t.Name(), func(context.Context) error {
		n := running.Add(1)
		if n > peak.Load() {
			peak.Store(n)
		}
		time.Sleep(10 * time.Millisecond)
		running.Add(-1)
		return nil
	})
	for i := 0; i < 4; i++ {
		if err := d.Submit(context.Background(), dispatcher.Task{Job: j}); err != nil {
			t.Fatal(err)
		}
	}
	mustWait(t, func() bool { return collector.Snapshot().Processed == 4 })
	if err := d.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if peak.Load() != 1 {
		t.Fatalf("peak = %d, want 1", peak.Load())
	}
	recs, err := store.List(context.Background(), backend.ListFilter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		if r.Attempts != 1 {
			t.Fatalf("record %s has %d attempts, want 1: deferrals must not count", r.ID, r.Attempts)
		}
	}
}
