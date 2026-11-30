package gokue_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/zt4ff/gokue/v2"
)

type ctxKey struct{}

func TestMiddlewareOrderAndAttempts(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	mw := func(tag string) gokue.Middleware {
		return func(next gokue.ProcessFunc) gokue.ProcessFunc {
			return func(ctx context.Context, a gokue.Attempt) error {
				mu.Lock()
				calls = append(calls, tag)
				mu.Unlock()
				return next(ctx, a)
			}
		}
	}
	var attempts []int
	record := func(next gokue.ProcessFunc) gokue.ProcessFunc {
		return func(ctx context.Context, a gokue.Attempt) error {
			mu.Lock()
			attempts = append(attempts, a.Number)
			mu.Unlock()
			if a.Name != "flaky" {
				t.Errorf("Attempt.Name = %q", a.Name)
			}
			return next(ctx, a)
		}
	}
	q, err := gokue.NewQueue(gokue.WithWorkerCount(1), gokue.WithMaxRetries(2), gokue.WithRetryDelay(0),
		gokue.WithMiddleware(mw("outer"), mw("inner")), gokue.WithMiddleware(record))
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	job := namedFuncJob{name: "flaky", fn: func(context.Context) error {
		n++
		if n < 3 {
			return errors.New("not yet")
		}
		return nil
	}}
	if err := q.Submit(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	if err := q.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := q.Stats().Processed; got != 1 {
		t.Fatalf("Processed = %d, want 1", got)
	}
	want := []string{"outer", "inner", "outer", "inner", "outer", "inner"}
	if len(calls) != len(want) {
		t.Fatalf("calls = %v, want %v", calls, want)
	}
	for i := range want {
		if calls[i] != want[i] {
			t.Fatalf("calls = %v, want %v", calls, want)
		}
	}
	if len(attempts) != 3 || attempts[0] != 1 || attempts[1] != 2 || attempts[2] != 3 {
		t.Fatalf("attempts = %v, want [1 2 3]", attempts)
	}
}

func TestMiddlewareSeesSubmitContextAndChangesOutcome(t *testing.T) {
	var seen any
	fail := errors.New("rejected by middleware")
	q, err := gokue.NewQueue(gokue.WithMaxRetries(0), gokue.WithMiddleware(func(next gokue.ProcessFunc) gokue.ProcessFunc {
		return func(ctx context.Context, a gokue.Attempt) error {
			seen = ctx.Value(ctxKey{})
			if err := next(ctx, a); err != nil {
				return err
			}
			return fail
		}
	}))
	if err != nil {
		t.Fatal(err)
	}
	var jobSeen any
	job := namedFuncJob{name: "j", fn: func(ctx context.Context) error {
		jobSeen = ctx.Value(ctxKey{})
		return nil
	}}
	ctx := context.WithValue(context.Background(), ctxKey{}, "trace-1")
	if err := q.Submit(ctx, job); err != nil {
		t.Fatal(err)
	}
	if err := q.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if seen != "trace-1" || jobSeen != "trace-1" {
		t.Fatalf("middleware saw %v, job saw %v; want trace-1", seen, jobSeen)
	}
	if s := q.Stats(); s.Failed != 1 || s.Processed != 0 {
		t.Fatalf("Failed=%d Processed=%d, want 1 and 0", s.Failed, s.Processed)
	}
}

func TestMiddlewarePanicFailsAttempt(t *testing.T) {
	var failure gokue.JobEvent
	q, err := gokue.NewQueue(gokue.WithWorkerCount(1), gokue.WithMaxRetries(0),
		gokue.WithOnFailure(func(e gokue.JobEvent) { failure = e }),
		gokue.WithMiddleware(func(gokue.ProcessFunc) gokue.ProcessFunc {
			return func(context.Context, gokue.Attempt) error { panic("bad middleware") }
		}))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := q.Submit(context.Background(), namedFuncJob{name: "p", fn: func(context.Context) error { return nil }}); err != nil {
			t.Fatal(err)
		}
	}
	if err := q.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	var pe *gokue.PanicError
	if !errors.As(failure.Err, &pe) {
		t.Fatalf("OnFailure err = %v, want *PanicError", failure.Err)
	}
	if got := q.Stats().Failed; got != 2 {
		t.Fatalf("Failed = %d, want 2 (worker must survive)", got)
	}
}
