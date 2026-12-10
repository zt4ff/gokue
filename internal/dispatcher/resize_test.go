package dispatcher_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/zt4ff/gokue/v2/backend"
	"github.com/zt4ff/gokue/v2/config"
	"github.com/zt4ff/gokue/v2/internal/dispatcher"
	"github.com/zt4ff/gokue/v2/stats"
)

func TestResizeGrowRunsMoreJobsAtOnce(t *testing.T) {
	cfg := config.Default()
	cfg.WorkerCount = 1
	cfg.QueueSize = 8
	d := dispatcher.NewDispatcher(cfg, stats.NewCollector())
	defer d.Close(context.Background())

	release := make(chan struct{})
	block := jobFunc(func(context.Context) error { <-release; return nil })
	for i := 0; i < 3; i++ {
		if err := d.Submit(context.Background(), dispatcher.Task{Name: "block", Job: block}); err != nil {
			t.Fatal(err)
		}
	}
	mustWait(t, func() bool { return d.Stats().Running == 1 })

	if err := d.Resize(3); err != nil {
		t.Fatal(err)
	}
	if got := d.Workers(); got != 3 {
		t.Fatalf("Workers = %d, want 3", got)
	}
	mustWait(t, func() bool { return d.Stats().Running == 3 })
	close(release)
	mustWait(t, func() bool { return d.Stats().Processed == 3 })
}

func TestResizeShrinkWaitsForRunningJobs(t *testing.T) {
	cfg := config.Default()
	cfg.WorkerCount = 4
	cfg.QueueSize = 16
	d := dispatcher.NewDispatcher(cfg, stats.NewCollector())

	release := make(chan struct{})
	var done atomic.Int64
	block := jobFunc(func(context.Context) error { <-release; done.Add(1); return nil })
	for i := 0; i < 4; i++ {
		if err := d.Submit(context.Background(), dispatcher.Task{Name: "block", Job: block}); err != nil {
			t.Fatal(err)
		}
	}
	mustWait(t, func() bool { return d.Stats().Running == 4 })

	if err := d.Resize(1); err != nil {
		t.Fatal(err)
	}
	if got := d.Workers(); got != 1 {
		t.Fatalf("Workers = %d, want 1", got)
	}
	close(release)
	mustWait(t, func() bool { s := d.Stats(); return done.Load() == 4 && s.Running == 0 && s.IdleWorkers == 1 })

	// The remaining worker keeps serving the queue, one job at a time.
	var running, peak atomic.Int64
	job := jobFunc(func(context.Context) error {
		n := running.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		running.Add(-1)
		return nil
	})
	for i := 0; i < 5; i++ {
		if err := d.Submit(context.Background(), dispatcher.Task{Name: "job", Job: job}); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := d.Stats(); s.Processed != 9 || peak.Load() != 1 {
		t.Fatalf("processed %d, peak concurrency %d; want 9 and 1", s.Processed, peak.Load())
	}
}

func TestResizeConcurrent(t *testing.T) {
	cfg := config.Default()
	cfg.WorkerCount = 2
	cfg.QueueSize = 64
	d := dispatcher.NewDispatcher(cfg, stats.NewCollector())

	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				if err := d.Resize(1 + (g+i)%5); err != nil {
					t.Error(err)
					return
				}
				_ = d.Submit(context.Background(), dispatcher.Task{Name: "noop", Job: jobFunc(func(context.Context) error { return nil })})
			}
		}(g)
	}
	wg.Wait()
	if err := d.Resize(3); err != nil {
		t.Fatal(err)
	}
	mustWait(t, func() bool { return d.Stats().IdleWorkers == 3 })
	if err := d.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := d.Stats(); s.Processed != 200 {
		t.Fatalf("processed = %d, want 200", s.Processed)
	}
}

func TestResizeErrors(t *testing.T) {
	d := dispatcher.NewDispatcher(config.Default(), nil)
	if err := d.Resize(0); !errors.Is(err, dispatcher.ErrInvalidWorkerCount) {
		t.Fatalf("Resize(0) = %v, want ErrInvalidWorkerCount", err)
	}
	if err := d.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := d.Resize(2); !errors.Is(err, dispatcher.ErrClosed) {
		t.Fatalf("Resize after Close = %v, want ErrClosed", err)
	}
}

func TestResizePersistent(t *testing.T) {
	store := backend.NewMemoryStore()
	d := dispatcher.NewDispatcher(storeConfig(t, store), stats.NewCollector())
	if err := d.Resize(1); err != nil {
		t.Fatal(err)
	}
	mustWait(t, func() bool { return d.Stats().IdleWorkers == 1 })
	if err := d.Resize(3); err != nil {
		t.Fatal(err)
	}
	mustWait(t, func() bool { return d.Stats().IdleWorkers == 3 })
	if err := d.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
}
