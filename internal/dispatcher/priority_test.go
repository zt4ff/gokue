package dispatcher_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/zt4ff/gokue/v2/config"
	"github.com/zt4ff/gokue/v2/internal/dispatcher"
	"github.com/zt4ff/gokue/v2/stats"
)

// blockWorker occupies the dispatcher's single worker until the returned
// function is called, so later submissions queue up.
func blockWorker(t *testing.T, d *dispatcher.Dispatcher) func() {
	t.Helper()
	release := make(chan struct{})
	if err := d.Submit(context.Background(), dispatcher.Task{Name: "block", Job: jobFunc(func(context.Context) error { <-release; return nil })}); err != nil {
		t.Fatal(err)
	}
	mustWait(t, func() bool { return d.Stats().Running == 1 })
	return func() { close(release) }
}

type orderRecorder struct {
	mu    sync.Mutex
	order []string
}

func (r *orderRecorder) job(name string) jobFunc {
	return func(context.Context) error {
		r.mu.Lock()
		r.order = append(r.order, name)
		r.mu.Unlock()
		return nil
	}
}

func (r *orderRecorder) get() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.order...)
}

func TestPriorityOrder(t *testing.T) {
	cfg := config.Default()
	cfg.WorkerCount = 1
	cfg.QueueSize = 16
	d := dispatcher.NewDispatcher(cfg, stats.NewCollector())
	release := blockWorker(t, d)

	var rec orderRecorder
	for _, sub := range []struct {
		name     string
		priority int
	}{{"low1", -1}, {"mid1", 0}, {"high1", 5}, {"mid2", 0}, {"high2", 5}, {"low2", -1}, {"top", 10}} {
		if err := d.Submit(context.Background(), dispatcher.Task{Name: sub.name, Job: rec.job(sub.name), Priority: sub.priority}); err != nil {
			t.Fatal(err)
		}
	}
	if got := d.Stats().QueueDepth; got != 7 {
		t.Fatalf("QueueDepth = %d, want 7", got)
	}
	release()
	if err := d.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := []string{"top", "high1", "high2", "mid1", "mid2", "low1", "low2"}
	got := rec.get()
	if len(got) != len(want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("order = %v, want %v", got, want)
		}
	}
}

func TestPriorityAppliesToDelayedJobs(t *testing.T) {
	cfg := config.Default()
	cfg.WorkerCount = 1
	cfg.QueueSize = 16
	d := dispatcher.NewDispatcher(cfg, stats.NewCollector())
	release := blockWorker(t, d)

	var rec orderRecorder
	delay := 20 * time.Millisecond
	if err := d.Submit(context.Background(), dispatcher.Task{Name: "low", Job: rec.job("low")}); err != nil {
		t.Fatal(err)
	}
	if err := d.Submit(context.Background(), dispatcher.Task{Name: "high", Job: rec.job("high"), Delay: &delay, Priority: 1}); err != nil {
		t.Fatal(err)
	}
	mustWait(t, func() bool { s := d.Stats(); return s.Scheduled == 0 && s.QueueDepth == 2 })
	release()
	if err := d.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := rec.get(); len(got) != 2 || got[0] != "high" {
		t.Fatalf("order = %v, want high first", got)
	}
}

func TestPriorityAging(t *testing.T) {
	cfg := config.Default()
	cfg.WorkerCount = 1
	cfg.QueueSize = 16
	cfg.PriorityAging = 10 * time.Millisecond
	d := dispatcher.NewDispatcher(cfg, stats.NewCollector())
	release := blockWorker(t, d)

	var rec orderRecorder
	submit := func(name string, priority int) {
		t.Helper()
		if err := d.Submit(context.Background(), dispatcher.Task{Name: name, Job: rec.job(name), Priority: priority}); err != nil {
			t.Fatal(err)
		}
	}
	submit("old-low", 0)
	time.Sleep(50 * time.Millisecond)
	submit("new-mid", 2)     // has waited less than old-low's 5 agings
	submit("new-high", 100)  // far ahead
	submit("extreme", 1<<62) // saturates instead of overflowing
	release()
	if err := d.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := []string{"extreme", "new-high", "old-low", "new-mid"}
	got := rec.get()
	for i := range want {
		if i >= len(got) || got[i] != want[i] {
			t.Fatalf("order = %v, want %v", got, want)
		}
	}
}
