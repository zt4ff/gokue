package gokue_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/zt4ff/gokue/v2"
)

func TestDefaultPriorityAndOverride(t *testing.T) {
	q, release := blocked(t, gokue.WithDefaultPriority(5))
	var (
		mu    sync.Mutex
		order []string
	)
	rec := func(name string) gokue.Job {
		return fnJob(func(context.Context) error {
			mu.Lock()
			order = append(order, name)
			mu.Unlock()
			return nil
		})
	}
	ctx := context.Background()
	for _, sub := range []struct {
		name string
		opts []gokue.SubmitOption
	}{
		{"low", []gokue.SubmitOption{gokue.Priority(1)}},
		{"default", nil},
		{"high", []gokue.SubmitOption{gokue.Priority(9)}},
	} {
		if err := q.Submit(ctx, rec(sub.name), sub.opts...); err != nil {
			t.Fatal(err)
		}
	}
	eventually(t, func() bool { return q.Stats().QueueDepth == 3 })
	release()
	if err := q.Close(waitCtx(t)); err != nil {
		t.Fatal(err)
	}
	want := []string{"high", "default", "low"}
	for i := range want {
		if i >= len(order) || order[i] != want[i] {
			t.Fatalf("order = %v, want %v", order, want)
		}
	}
}

func TestWithPriorityAgingValidation(t *testing.T) {
	if _, err := gokue.NewQueue(gokue.WithPriorityAging(-time.Second)); !errors.Is(err, gokue.ErrInvalidConfig) {
		t.Fatalf("NewQueue = %v, want ErrInvalidConfig", err)
	}
	q, err := gokue.NewQueue(gokue.WithPriorityAging(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if err := q.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
}
