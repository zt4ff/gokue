package gokue_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zt4ff/gokue/v2"
)

func TestEnqueueBatchWait(t *testing.T) {
	q, err := gokue.NewQueue(gokue.WithWorkerCount(3), gokue.WithMaxRetries(0))
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close(context.Background())

	var ran atomic.Int64
	ok := fnJob(func(context.Context) error { ran.Add(1); return nil })
	g, err := q.EnqueueBatch(context.Background(), []gokue.Job{ok, ok, ok, ok})
	if err != nil {
		t.Fatal(err)
	}
	if g.Len() != 4 {
		t.Fatalf("Len = %d, want 4", g.Len())
	}
	if err := g.Wait(waitCtx(t)); err != nil {
		t.Fatalf("Wait = %v", err)
	}
	if ran.Load() != 4 {
		t.Fatalf("ran = %d, want 4", ran.Load())
	}

	errA, errB := errors.New("a failed"), errors.New("b failed")
	g, err = q.EnqueueBatch(context.Background(), []gokue.Job{
		ok,
		fnJob(func(context.Context) error { return errA }),
		fnJob(func(context.Context) error { return errB }),
	})
	if err != nil {
		t.Fatal(err)
	}
	err = g.Wait(waitCtx(t))
	if !errors.Is(err, errA) || !errors.Is(err, errB) {
		t.Fatalf("Wait = %v, want both errors joined", err)
	}
}

func TestEnqueueBatchStopsAtFirstRejected(t *testing.T) {
	q, release := blocked(t, gokue.WithQueueSize(2))
	ok := fnJob(func(context.Context) error { return nil })

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	g, err := q.EnqueueBatch(ctx, []gokue.Job{ok, ok, ok, ok})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("EnqueueBatch = %v, want DeadlineExceeded", err)
	}
	if g.Len() != 2 {
		t.Fatalf("accepted %d jobs, want 2", g.Len())
	}
	if _, err := q.EnqueueBatch(context.Background(), []gokue.Job{nil}); !errors.Is(err, gokue.ErrNilJob) {
		t.Fatalf("nil job: %v", err)
	}
	if err := g.Cancel(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := g.Wait(waitCtx(t)); !errors.Is(err, gokue.ErrCancelled) {
		t.Fatalf("Wait = %v, want ErrCancelled", err)
	}
	release()
}

func TestGroupMixesHandlesAndFutures(t *testing.T) {
	q, err := gokue.NewQueue(gokue.WithWorkerCount(2))
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close(context.Background())

	g := q.NewGroup()
	if _, err := g.Enqueue(context.Background(), fnJob(func(context.Context) error { return nil })); err != nil {
		t.Fatal(err)
	}
	if _, err := g.TryEnqueue(context.Background(), fnJob(func(context.Context) error { return nil })); err != nil {
		t.Fatal(err)
	}
	f, err := gokue.EnqueueTyped[int](context.Background(), q, square{4})
	if err != nil {
		t.Fatal(err)
	}
	g.Add(f.Handle(), nil)
	if len(g.Handles()) != 3 {
		t.Fatalf("Handles = %d, want 3", len(g.Handles()))
	}
	if err := g.Wait(waitCtx(t)); err != nil {
		t.Fatal(err)
	}
	if v, _ := f.Wait(waitCtx(t)); v != 16 {
		t.Fatalf("future = %d, want 16", v)
	}
	// Cancelling a finished group is harmless.
	if err := g.Cancel(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestGroupWaitContext(t *testing.T) {
	q, release := blocked(t)
	defer release()
	g := q.NewGroup()
	if _, err := g.Enqueue(context.Background(), fnJob(func(context.Context) error { return nil })); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if err := g.Wait(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Wait = %v, want DeadlineExceeded", err)
	}
	var nilQ *gokue.Queue
	if _, err := nilQ.EnqueueBatch(context.Background(), nil); !errors.Is(err, gokue.ErrNilQueue) {
		t.Fatalf("nil queue: %v", err)
	}
}
