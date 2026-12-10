package gokue_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zt4ff/gokue/v2"
)

type limitedJob struct {
	running, peak *atomic.Int64
}

func (limitedJob) Name() string { return "limited" }

func (j limitedJob) Process(context.Context) error {
	n := j.running.Add(1)
	for {
		p := j.peak.Load()
		if n <= p || j.peak.CompareAndSwap(p, n) {
			break
		}
	}
	time.Sleep(5 * time.Millisecond)
	j.running.Add(-1)
	return nil
}

func TestWithLimit(t *testing.T) {
	q, err := gokue.NewQueue(
		gokue.WithWorkerCount(8),
		gokue.WithLimit("limited", gokue.Limit{Concurrency: 1}),
		gokue.WithLimit("limited", gokue.Limit{Concurrency: 3}), // replaces the first
	)
	if err != nil {
		t.Fatal(err)
	}
	var running, peak atomic.Int64
	for i := 0; i < 12; i++ {
		if err := q.Submit(context.Background(), limitedJob{&running, &peak}); err != nil {
			t.Fatal(err)
		}
	}
	if err := q.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if p := peak.Load(); p > 3 {
		t.Fatalf("peak concurrency = %d, want <= 3", p)
	}
	if got := q.Stats().Processed; got != 12 {
		t.Fatalf("processed = %d, want 12", got)
	}
}

func TestWithLimitInvalid(t *testing.T) {
	_, err := gokue.NewQueue(gokue.WithLimit("x", gokue.Limit{}))
	if !errors.Is(err, gokue.ErrInvalidConfig) {
		t.Fatalf("NewQueue = %v, want ErrInvalidConfig", err)
	}
}
