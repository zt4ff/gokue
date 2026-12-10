package gokue

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zt4ff/gokue/v2/backend"
)

// fakeClock fires After channels only when Advance moves past them.
type fakeClock struct {
	mu      sync.Mutex
	now     time.Time
	waiters []fakeWaiter
}

type fakeWaiter struct {
	at time.Time
	ch chan time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 1, 30, 10, 0, 30, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := make(chan time.Time, 1)
	c.waiters = append(c.waiters, fakeWaiter{at: c.now.Add(d), ch: ch})
	return ch
}

func (c *fakeClock) pending() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.waiters)
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	kept := c.waiters[:0]
	for _, w := range c.waiters {
		if w.at.After(c.now) {
			kept = append(kept, w)
			continue
		}
		w.ch <- c.now
	}
	c.waiters = kept
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met before deadline")
		}
		time.Sleep(time.Millisecond)
	}
}

var recurRuns sync.Map // test name -> *atomic.Int64

type recurJob struct{ Test string }

func (j recurJob) Process(context.Context) error {
	v, _ := recurRuns.LoadOrStore(j.Test, new(atomic.Int64))
	v.(*atomic.Int64).Add(1)
	return nil
}

func runs(name string) int64 {
	v, _ := recurRuns.LoadOrStore(name, new(atomic.Int64))
	return v.(*atomic.Int64).Load()
}

func TestRecurFakeClock(t *testing.T) {
	recurRuns.Delete(t.Name())
	q, err := NewQueue()
	if err != nil {
		t.Fatal(err)
	}
	clk := newFakeClock()
	q.clock = clk
	every, _ := Every(time.Minute)
	r, err := q.Recur("tick", every, recurJob{Test: t.Name()})
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 1, 30, 10, 1, 0, 0, time.UTC); !r.Next().Equal(want) {
		t.Fatalf("Next = %v, want %v", r.Next(), want)
	}
	if _, err := q.Recur("tick", every, recurJob{}); !errors.Is(err, ErrRecurringExists) {
		t.Fatalf("duplicate name: %v", err)
	}
	for i := int64(1); i <= 3; i++ {
		waitFor(t, func() bool { return clk.pending() == 1 })
		clk.Advance(time.Minute)
		waitFor(t, func() bool { return runs(t.Name()) == i })
	}
	// A late wake-up skips the runs it missed.
	waitFor(t, func() bool { return clk.pending() == 1 })
	clk.Advance(5 * time.Minute)
	waitFor(t, func() bool { return runs(t.Name()) == 4 })
	waitFor(t, func() bool { return clk.pending() == 1 })
	if want := time.Date(2026, 1, 30, 10, 9, 0, 0, time.UTC); !r.Next().Equal(want) {
		t.Fatalf("Next after late wake-up = %v, want %v", r.Next(), want)
	}

	r.Stop()
	r.Stop()
	if !r.Next().IsZero() {
		t.Fatal("Next should be zero once stopped")
	}
	// The name is free again once stopped.
	r2, err := q.Recur("tick", every, recurJob{Test: t.Name()})
	if err != nil {
		t.Fatal(err)
	}
	if err := q.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !r2.Next().IsZero() {
		t.Fatal("Close should stop recurring jobs")
	}
	if _, err := q.Recur("after-close", every, recurJob{}); !errors.Is(err, ErrClosed) {
		t.Fatalf("Recur after Close = %v", err)
	}
}

func TestRecurPersistentRunsOncePerTick(t *testing.T) {
	recurRuns.Delete(t.Name())
	store := backend.NewMemoryStore()
	clk := newFakeClock()
	every, _ := Every(time.Minute)
	var queues []*Queue
	for i := 0; i < 3; i++ {
		codec := backend.NewCodec()
		if err := codec.Register("", recurJob{}); err != nil {
			t.Fatal(err)
		}
		q, err := NewQueue(WithStore(store, codec), WithPollInterval(5*time.Millisecond))
		if err != nil {
			t.Fatal(err)
		}
		q.clock = clk
		if _, err := q.Recur("report", every, recurJob{Test: t.Name()}); err != nil {
			t.Fatal(err)
		}
		queues = append(queues, q)
	}
	for i := int64(1); i <= 3; i++ {
		waitFor(t, func() bool { return clk.pending() == 3 })
		clk.Advance(time.Minute)
		waitFor(t, func() bool { return runs(t.Name()) >= i })
	}
	for _, q := range queues {
		if err := q.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if got := runs(t.Name()); got != 3 {
		t.Fatalf("runs = %d, want 3 (one per tick across 3 processes)", got)
	}
}

func TestRecurErrors(t *testing.T) {
	var nilQ *Queue
	every, _ := Every(time.Second)
	if _, err := nilQ.Recur("x", every, recurJob{}); !errors.Is(err, ErrNilQueue) {
		t.Fatal(err)
	}
	q, err := NewQueue()
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close(context.Background())
	if _, err := q.Recur("", every, recurJob{}); !errors.Is(err, ErrInvalidTask) {
		t.Fatal(err)
	}
	if _, err := q.Recur("x", nil, recurJob{}); !errors.Is(err, ErrInvalidSchedule) {
		t.Fatal(err)
	}
	if _, err := q.Recur("x", every, nil); !errors.Is(err, ErrNilJob) {
		t.Fatal(err)
	}
	never, _ := ParseCron("0 0 30 2 *")
	r, err := q.Recur("never", never, recurJob{})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return r.Next().IsZero() })
}
