package gokue_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zt4ff/gokue/v2"
	"github.com/zt4ff/gokue/v2/backend"
)

type fnJob func(context.Context) error

func (f fnJob) Process(ctx context.Context) error { return f(ctx) }

func eventually(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met before deadline")
		}
		time.Sleep(time.Millisecond)
	}
}

func waitCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// blocked returns a queue whose only worker runs a job until release is
// called.
func blocked(t *testing.T, opts ...gokue.Option) (*gokue.Queue, func()) {
	t.Helper()
	q, err := gokue.NewQueue(append([]gokue.Option{gokue.WithWorkerCount(1), gokue.WithQueueSize(4)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = q.CloseWithMode(context.Background(), gokue.ImmediateMode) })
	release := make(chan struct{})
	if err := q.Submit(context.Background(), fnJob(func(context.Context) error { <-release; return nil })); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return q.Stats().Running == 1 })
	var once sync.Once
	return q, func() { once.Do(func() { close(release) }) }
}

func TestEnqueueWait(t *testing.T) {
	q, err := gokue.NewQueue(gokue.WithMaxRetries(0))
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close(context.Background())

	ok, err := q.Enqueue(context.Background(), fnJob(func(context.Context) error { return nil }))
	if err != nil {
		t.Fatal(err)
	}
	boom := errors.New("boom")
	bad, err := q.TryEnqueue(context.Background(), fnJob(func(context.Context) error { return boom }))
	if err != nil {
		t.Fatal(err)
	}
	if ok.ID() == "" || ok.ID() == bad.ID() {
		t.Fatalf("IDs %q and %q should be set and distinct", ok.ID(), bad.ID())
	}
	if err := ok.Wait(waitCtx(t)); err != nil {
		t.Fatalf("Wait = %v, want nil", err)
	}
	if err := bad.Wait(waitCtx(t)); !errors.Is(err, boom) {
		t.Fatalf("Wait = %v, want boom", err)
	}
	if err := ok.Cancel(context.Background()); !errors.Is(err, gokue.ErrJobNotFound) {
		t.Fatalf("Cancel after finish = %v, want ErrJobNotFound", err)
	}
}

func TestEnqueueErrors(t *testing.T) {
	var nilQ *gokue.Queue
	if _, err := nilQ.Enqueue(context.Background(), fnJob(nil)); !errors.Is(err, gokue.ErrNilQueue) {
		t.Fatalf("nil queue: %v", err)
	}
	q, release := blocked(t, gokue.WithQueueSize(1))
	defer release()
	if _, err := q.Enqueue(context.Background(), nil); !errors.Is(err, gokue.ErrNilJob) {
		t.Fatalf("nil job: %v", err)
	}
	if _, err := q.TryEnqueue(context.Background(), fnJob(func(context.Context) error { return nil })); err != nil {
		t.Fatal(err)
	}
	if _, err := q.TryEnqueue(context.Background(), fnJob(func(context.Context) error { return nil })); !errors.Is(err, gokue.ErrQueueFull) {
		t.Fatalf("full queue: %v", err)
	}
	if err := q.Cancel(context.Background(), "unknown"); !errors.Is(err, gokue.ErrJobNotFound) {
		t.Fatalf("unknown id: %v", err)
	}
}

func TestCancelQueuedJob(t *testing.T) {
	q, release := blocked(t, gokue.WithQueueSize(2))
	var ran atomic.Bool
	h, err := q.Enqueue(context.Background(), fnJob(func(context.Context) error { ran.Store(true); return nil }))
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Cancel(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := h.Cancel(context.Background()); err != nil && !errors.Is(err, gokue.ErrJobNotFound) {
		t.Fatalf("second Cancel = %v", err)
	}
	if err := h.Wait(waitCtx(t)); !errors.Is(err, gokue.ErrCancelled) {
		t.Fatalf("Wait = %v, want ErrCancelled", err)
	}
	// The cancelled job gave its slot back while the worker is still busy.
	if s := q.Stats(); s.QueueDepth != 0 || s.Cancelled != 1 {
		t.Fatalf("stats = %+v, want depth 0 and 1 cancelled", s)
	}
	release()
	if err := q.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if ran.Load() {
		t.Fatal("cancelled job ran")
	}
}

func TestCancelDelayedJobFreesSlot(t *testing.T) {
	q, err := gokue.NewQueue(gokue.WithQueueSize(1))
	if err != nil {
		t.Fatal(err)
	}
	h, err := q.Enqueue(context.Background(), fnJob(func(context.Context) error { return nil }), gokue.Delay(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if err := q.TrySubmit(context.Background(), fnJob(func(context.Context) error { return nil })); !errors.Is(err, gokue.ErrQueueFull) {
		t.Fatalf("TrySubmit = %v, want ErrQueueFull", err)
	}
	if err := q.Cancel(context.Background(), h.ID()); err != nil {
		t.Fatal(err)
	}
	if err := h.Wait(waitCtx(t)); !errors.Is(err, gokue.ErrCancelled) {
		t.Fatalf("Wait = %v", err)
	}
	if s := q.Stats(); s.Scheduled != 0 {
		t.Fatalf("Scheduled = %d, want 0", s.Scheduled)
	}
	if err := q.TrySubmit(context.Background(), fnJob(func(context.Context) error { return nil })); err != nil {
		t.Fatalf("TrySubmit after cancel = %v", err)
	}
	// Nothing is left waiting, so Close returns at once.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := q.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestCancelRunningJobDoesNotRetry(t *testing.T) {
	q, err := gokue.NewQueue(gokue.WithMaxRetries(5), gokue.WithRetryDelay(time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close(context.Background())

	var attempts atomic.Int64
	started := make(chan struct{}, 1)
	var cause atomic.Value
	h, err := q.Enqueue(context.Background(), fnJob(func(ctx context.Context) error {
		attempts.Add(1)
		started <- struct{}{}
		<-ctx.Done()
		cause.Store(context.Cause(ctx))
		return ctx.Err()
	}))
	if err != nil {
		t.Fatal(err)
	}
	<-started
	if err := h.Cancel(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := h.Wait(waitCtx(t)); !errors.Is(err, gokue.ErrCancelled) {
		t.Fatalf("Wait = %v, want ErrCancelled", err)
	}
	if got := cause.Load(); got != gokue.ErrCancelled {
		t.Fatalf("context cause = %v, want ErrCancelled", got)
	}
	if n := attempts.Load(); n != 1 {
		t.Fatalf("attempts = %d, want 1", n)
	}
	s := q.Stats()
	if s.Cancelled != 1 || s.Failed != 0 || s.Retried != 0 {
		t.Fatalf("stats = %+v", s)
	}
	if js := q.JobStats()["fnJob"]; js.Cancelled != 1 {
		t.Fatalf("JobStats = %+v", js)
	}
}

func TestCancelDuringRetryBackoff(t *testing.T) {
	q, err := gokue.NewQueue(gokue.WithMaxRetries(3), gokue.WithRetryDelay(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	var attempts atomic.Int64
	h, err := q.Enqueue(context.Background(), fnJob(func(context.Context) error { attempts.Add(1); return errors.New("fail") }))
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return q.Stats().Scheduled == 1 })
	if err := h.Cancel(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := h.Wait(waitCtx(t)); !errors.Is(err, gokue.ErrCancelled) {
		t.Fatalf("Wait = %v", err)
	}
	if err := q.Close(waitCtx(t)); err != nil {
		t.Fatal(err)
	}
	if attempts.Load() != 1 {
		t.Fatalf("attempts = %d, want 1", attempts.Load())
	}
}

func TestCancelConcurrent(t *testing.T) {
	q, err := gokue.NewQueue(gokue.WithWorkerCount(4), gokue.WithQueueSize(256), gokue.WithMaxRetries(0))
	if err != nil {
		t.Fatal(err)
	}
	var handles []*gokue.Handle
	for i := 0; i < 200; i++ {
		h, err := q.Enqueue(context.Background(), fnJob(func(ctx context.Context) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Millisecond):
				return nil
			}
		}))
		if err != nil {
			t.Fatal(err)
		}
		handles = append(handles, h)
	}
	var wg sync.WaitGroup
	for i, h := range handles {
		if i%2 == 1 {
			continue
		}
		for c := 0; c < 3; c++ {
			wg.Add(1)
			go func(h *gokue.Handle) {
				defer wg.Done()
				if err := h.Cancel(context.Background()); err != nil && !errors.Is(err, gokue.ErrJobNotFound) {
					t.Error(err)
				}
			}(h)
		}
	}
	wg.Wait()
	for _, h := range handles {
		if err := h.Wait(waitCtx(t)); err != nil && !errors.Is(err, gokue.ErrCancelled) {
			t.Fatalf("Wait = %v", err)
		}
	}
	if err := q.Close(waitCtx(t)); err != nil {
		t.Fatal(err)
	}
	s := q.Stats()
	if s.Processed+s.Cancelled != 200 || s.Failed != 0 {
		t.Fatalf("stats = %+v, want processed+cancelled = 200", s)
	}
}

func TestEnqueueDroppedOnImmediateClose(t *testing.T) {
	q, release := blocked(t)
	h, err := q.Enqueue(context.Background(), fnJob(func(context.Context) error { return nil }))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- q.CloseWithMode(context.Background(), gokue.ImmediateMode) }()
	if err := h.Wait(waitCtx(t)); !errors.Is(err, gokue.ErrDropped) {
		t.Fatalf("Wait = %v, want ErrDropped", err)
	}
	release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// storedFn is a persistent job whose behaviour is looked up by Key.
type storedFn struct{ Key string }

var storedFns sync.Map

func (j storedFn) Process(ctx context.Context) error {
	if fn, ok := storedFns.Load(j.Key); ok {
		return fn.(func(context.Context) error)(ctx)
	}
	return nil
}

func storedQueue(t *testing.T, store backend.JobStore, opts ...gokue.Option) *gokue.Queue {
	t.Helper()
	codec := backend.NewCodec()
	if err := codec.Register("", storedFn{}); err != nil {
		t.Fatal(err)
	}
	q, err := gokue.NewQueue(append([]gokue.Option{
		gokue.WithStore(store, codec),
		gokue.WithPollInterval(5 * time.Millisecond),
		gokue.WithMaxRetries(0),
	}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = q.CloseWithMode(context.Background(), gokue.ImmediateMode) })
	return q
}

func TestPersistentEnqueueWaitAndCancel(t *testing.T) {
	store := backend.NewMemoryStore()
	q := storedQueue(t, store)
	ctx := context.Background()

	storedFns.Store(t.Name()+"ok", func(context.Context) error { return nil })
	h, err := q.Enqueue(ctx, storedFn{Key: t.Name() + "ok"})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Wait(waitCtx(t)); err != nil {
		t.Fatalf("Wait = %v", err)
	}
	if rec, err := store.Get(ctx, h.ID()); err != nil || rec.Status != backend.StatusSucceeded {
		t.Fatalf("record = %+v, %v", rec, err)
	}

	// A delayed record is cancelled in the store and never runs.
	var ran atomic.Bool
	storedFns.Store(t.Name()+"delayed", func(context.Context) error { ran.Store(true); return nil })
	d, err := q.Enqueue(ctx, storedFn{Key: t.Name() + "delayed"}, gokue.Delay(50*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	if err := q.Cancel(ctx, d.ID()); err != nil {
		t.Fatal(err)
	}
	if err := d.Wait(waitCtx(t)); !errors.Is(err, gokue.ErrCancelled) {
		t.Fatalf("Wait = %v", err)
	}
	time.Sleep(100 * time.Millisecond)
	if ran.Load() {
		t.Fatal("cancelled record ran")
	}
	if rec, _ := store.Get(ctx, d.ID()); rec.Status != backend.StatusCancelled {
		t.Fatalf("status = %s, want cancelled", rec.Status)
	}
	if err := q.Cancel(ctx, d.ID()); !errors.Is(err, gokue.ErrJobNotFound) {
		t.Fatalf("Cancel twice = %v", err)
	}

	// A running record is cancelled through its context.
	started := make(chan struct{})
	storedFns.Store(t.Name()+"running", func(ctx context.Context) error { close(started); <-ctx.Done(); return ctx.Err() })
	r, err := q.Enqueue(ctx, storedFn{Key: t.Name() + "running"})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	if err := r.Cancel(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.Wait(waitCtx(t)); !errors.Is(err, gokue.ErrCancelled) {
		t.Fatalf("Wait = %v", err)
	}
	eventually(t, func() bool {
		rec, _ := store.Get(ctx, r.ID())
		return rec.Status == backend.StatusCancelled
	})
	if s := q.Stats(); s.Cancelled != 2 {
		t.Fatalf("Cancelled = %d, want 2", s.Cancelled)
	}
}

// A job running in one process is cancelled from another sharing the store.
func TestPersistentCancelAcrossQueues(t *testing.T) {
	store := backend.NewMemoryStore()
	worker := storedQueue(t, store, gokue.WithLease(60*time.Millisecond))
	other := storedQueue(t, store, gokue.WithLease(60*time.Millisecond))
	ctx := context.Background()

	started := make(chan struct{})
	storedFns.Store(t.Name(), func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		return context.Cause(ctx)
	})
	_ = other.CloseWithMode(ctx, gokue.ImmediateMode) // only worker runs jobs
	h, err := worker.Enqueue(ctx, storedFn{Key: t.Name()})
	if err != nil {
		t.Fatal(err)
	}
	<-started

	// Cancel through the store directly, as another process would.
	canceller := storedQueue(t, store)
	if err := canceller.CloseWithMode(ctx, gokue.ImmediateMode); err != nil {
		t.Fatal(err)
	}
	if err := canceller.Cancel(ctx, h.ID()); err != nil {
		t.Fatal(err)
	}
	if err := h.Wait(waitCtx(t)); !errors.Is(err, gokue.ErrCancelled) {
		t.Fatalf("Wait = %v, want ErrCancelled", err)
	}
	// The worker notices at its next heartbeat and stops the attempt.
	eventually(t, func() bool { return worker.Stats().Cancelled == 1 })
}

// Wait notices outcomes written by another process.
func TestPersistentWaitSeesRemoteOutcome(t *testing.T) {
	store := backend.NewMemoryStore()
	q := storedQueue(t, store)
	ctx := context.Background()
	for _, status := range []backend.JobStatus{backend.StatusSucceeded, backend.StatusFailed} {
		h, err := q.Enqueue(ctx, storedFn{Key: "remote"}, gokue.Delay(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		rec, err := store.Get(ctx, h.ID())
		if err != nil {
			t.Fatal(err)
		}
		rec.Status, rec.LastError = status, "remote boom"
		if err := store.Update(ctx, rec); err != nil {
			t.Fatal(err)
		}
		err = h.Wait(waitCtx(t))
		var remote *gokue.RemoteError
		switch status {
		case backend.StatusSucceeded:
			if err != nil {
				t.Fatalf("Wait = %v, want nil", err)
			}
		case backend.StatusFailed:
			if !errors.As(err, &remote) || remote.Msg != "remote boom" || remote.ID != h.ID() {
				t.Fatalf("Wait = %v, want *RemoteError", err)
			}
		}
	}
}

func TestCancelJobHeldByLimit(t *testing.T) {
	q, err := gokue.NewQueue(gokue.WithWorkerCount(2), gokue.WithLimit("fnJob", gokue.Limit{Concurrency: 1}))
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	if err := q.Submit(context.Background(), fnJob(func(context.Context) error { <-release; return nil })); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return q.Stats().Running == 1 })
	h, err := q.Enqueue(context.Background(), fnJob(func(context.Context) error { return nil }))
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return q.Stats().QueueDepth == 1 })
	if err := h.Cancel(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := h.Wait(waitCtx(t)); !errors.Is(err, gokue.ErrCancelled) {
		t.Fatalf("Wait = %v", err)
	}
	if d := q.Stats().QueueDepth; d != 0 {
		t.Fatalf("QueueDepth = %d, want 0", d)
	}
	close(release)
	if err := q.Close(waitCtx(t)); err != nil {
		t.Fatal(err)
	}
}
