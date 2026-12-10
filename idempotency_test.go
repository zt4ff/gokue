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

func TestIdempotencyKeyInMemory(t *testing.T) {
	q, err := gokue.NewQueue(gokue.WithWorkerCount(2))
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close(context.Background())
	ctx := context.Background()

	var ran atomic.Int64
	job := fnJob(func(context.Context) error { ran.Add(1); return nil })
	if err := q.Submit(ctx, job, gokue.IdempotencyKey("order-1", 50*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if err := q.Submit(ctx, job, gokue.IdempotencyKey("order-1", 50*time.Millisecond)); !errors.Is(err, gokue.ErrDuplicate) {
		t.Fatalf("duplicate Submit = %v, want ErrDuplicate", err)
	}
	if err := q.TrySubmit(ctx, job, gokue.IdempotencyKey("order-1", time.Hour)); !errors.Is(err, gokue.ErrDuplicate) {
		t.Fatalf("duplicate TrySubmit = %v, want ErrDuplicate", err)
	}
	if err := q.Submit(ctx, job, gokue.IdempotencyKey("order-2", time.Hour)); err != nil {
		t.Fatalf("different key: %v", err)
	}
	eventually(t, func() bool { return ran.Load() == 2 })

	time.Sleep(60 * time.Millisecond)
	if err := q.Submit(ctx, job, gokue.IdempotencyKey("order-1", time.Hour)); err != nil {
		t.Fatalf("key after TTL: %v", err)
	}
	eventually(t, func() bool { return ran.Load() == 3 })
}

func TestIdempotencyKeyConcurrent(t *testing.T) {
	q, err := gokue.NewQueue(gokue.WithWorkerCount(4), gokue.WithQueueSize(256))
	if err != nil {
		t.Fatal(err)
	}
	var ran, accepted atomic.Int64
	job := fnJob(func(context.Context) error { ran.Add(1); return nil })
	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := q.Submit(context.Background(), job, gokue.IdempotencyKey("same", time.Hour))
			switch {
			case err == nil:
				accepted.Add(1)
			case !errors.Is(err, gokue.ErrDuplicate):
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if err := q.Close(waitCtx(t)); err != nil {
		t.Fatal(err)
	}
	if accepted.Load() != 1 || ran.Load() != 1 {
		t.Fatalf("accepted %d, ran %d; want 1 and 1", accepted.Load(), ran.Load())
	}
}

func TestIdempotencyDuplicateHandle(t *testing.T) {
	q, release := blocked(t)
	ctx := context.Background()
	first, err := q.Enqueue(ctx, fnJob(func(context.Context) error { return nil }), gokue.IdempotencyKey("k", time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	dup, err := q.Enqueue(ctx, fnJob(func(context.Context) error { return nil }), gokue.IdempotencyKey("k", time.Hour))
	if !errors.Is(err, gokue.ErrDuplicate) {
		t.Fatalf("Enqueue = %v, want ErrDuplicate", err)
	}
	if dup == nil || dup.ID() != first.ID() {
		t.Fatalf("duplicate handle should follow the first job")
	}
	release()
	if err := dup.Wait(waitCtx(t)); err != nil {
		t.Fatal(err)
	}
}

func TestIdempotencyKeyReleasedWhenRejected(t *testing.T) {
	q, release := blocked(t, gokue.WithQueueSize(1))
	defer release()
	ctx := context.Background()
	noop := fnJob(func(context.Context) error { return nil })
	if err := q.TrySubmit(ctx, noop); err != nil {
		t.Fatal(err)
	}
	if err := q.TrySubmit(ctx, noop, gokue.IdempotencyKey("k", time.Hour)); !errors.Is(err, gokue.ErrQueueFull) {
		t.Fatalf("TrySubmit = %v, want ErrQueueFull", err)
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Millisecond)
	defer cancel()
	if err := q.Submit(cctx, noop, gokue.IdempotencyKey("k", time.Hour)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Submit = %v, want DeadlineExceeded (not ErrDuplicate)", err)
	}
}

func TestIdempotencyKeyInvalidTTL(t *testing.T) {
	q, err := gokue.NewQueue()
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close(context.Background())
	err = q.Submit(context.Background(), fnJob(func(context.Context) error { return nil }), gokue.IdempotencyKey("k", 0))
	if !errors.Is(err, gokue.ErrInvalidTask) {
		t.Fatalf("Submit = %v, want ErrInvalidTask", err)
	}
}

func TestPersistentIdempotencyAcrossQueues(t *testing.T) {
	store := backend.NewMemoryStore()
	a := storedQueue(t, store)
	b := storedQueue(t, store)
	ctx := context.Background()

	release := make(chan struct{})
	var ran atomic.Int64
	storedFns.Store(t.Name(), func(context.Context) error {
		ran.Add(1)
		<-release
		return nil
	})
	key := gokue.IdempotencyKey("invoice-7", time.Millisecond)
	h, err := a.Enqueue(ctx, storedFn{Key: t.Name()}, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Submit(ctx, storedFn{Key: t.Name()}, key); !errors.Is(err, gokue.ErrDuplicate) {
		t.Fatalf("other queue Submit = %v, want ErrDuplicate", err)
	}
	dup, err := b.Enqueue(ctx, storedFn{Key: t.Name()}, key)
	if !errors.Is(err, gokue.ErrDuplicate) || dup == nil || dup.ID() != h.ID() {
		t.Fatalf("other queue Enqueue = %v, %v; want ErrDuplicate with the same ID", dup, err)
	}
	// Past the TTL, but the job is still unfinished: still a duplicate.
	eventually(t, func() bool { return ran.Load() == 1 })
	time.Sleep(5 * time.Millisecond)
	if err := a.Submit(ctx, storedFn{Key: t.Name()}, key); !errors.Is(err, gokue.ErrDuplicate) {
		t.Fatalf("Submit while running = %v, want ErrDuplicate", err)
	}

	close(release)
	if err := h.Wait(waitCtx(t)); err != nil {
		t.Fatal(err)
	}
	if err := dup.Wait(waitCtx(t)); err != nil {
		t.Fatal(err)
	}
	// Finished and past the TTL: the key can be used again.
	if err := b.Submit(ctx, storedFn{Key: t.Name()}, key); err != nil {
		t.Fatalf("Submit after TTL = %v", err)
	}
	eventually(t, func() bool { return ran.Load() == 2 })
}
