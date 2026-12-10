package gokue_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/zt4ff/gokue/v2"
)

func TestRunAtOption(t *testing.T) {
	q, err := gokue.NewQueue(gokue.WithWorkerCount(1))
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close(context.Background())
	ctx := context.Background()
	ran := make(chan time.Time, 2)
	job := fnJob(func(context.Context) error { ran <- time.Now(); return nil })

	start := time.Now()
	// RunAt replaces an earlier Delay.
	if err := q.Submit(ctx, job, gokue.Delay(time.Hour), gokue.RunAt(start.Add(50*time.Millisecond))); err != nil {
		t.Fatal(err)
	}
	select {
	case at := <-ran:
		if d := at.Sub(start); d < 40*time.Millisecond {
			t.Fatalf("job ran after %v, want about 50ms", d)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("RunAt job did not run")
	}

	if err := q.Submit(ctx, job, gokue.RunAt(start.Add(-time.Minute))); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ran:
	case <-time.After(3 * time.Second):
		t.Fatal("job with a past RunAt did not run")
	}
}

func TestNilQueueMethods(t *testing.T) {
	var q *gokue.Queue
	ctx := context.Background()
	noop := fnJob(func(context.Context) error { return nil })
	if err := q.TrySubmit(ctx, noop); !errors.Is(err, gokue.ErrNilQueue) {
		t.Errorf("TrySubmit = %v, want ErrNilQueue", err)
	}
	if n := q.Workers(); n != 0 {
		t.Errorf("Workers = %d, want 0", n)
	}
	if err := q.Cancel(ctx, "x"); !errors.Is(err, gokue.ErrNilQueue) {
		t.Errorf("Cancel = %v, want ErrNilQueue", err)
	}
	if _, err := q.DeadJobs(ctx, 0); !errors.Is(err, gokue.ErrNilQueue) {
		t.Errorf("DeadJobs = %v, want ErrNilQueue", err)
	}
	if err := q.Replay(ctx, "x"); !errors.Is(err, gokue.ErrNilQueue) {
		t.Errorf("Replay = %v, want ErrNilQueue", err)
	}
}

func TestDeadJobsAndReplayNilContext(t *testing.T) {
	q, err := gokue.NewQueue()
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close(context.Background())
	var nilCtx context.Context
	if _, err := q.DeadJobs(nilCtx, 0); !errors.Is(err, gokue.ErrNilCtx) {
		t.Errorf("DeadJobs = %v, want ErrNilCtx", err)
	}
	if err := q.Replay(nilCtx, "x"); !errors.Is(err, gokue.ErrNilCtx) {
		t.Errorf("Replay = %v, want ErrNilCtx", err)
	}
}

func TestRecurringName(t *testing.T) {
	q, err := gokue.NewQueue()
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close(context.Background())
	every, err := gokue.Every(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	r, err := q.Recur("hourly", every, fnJob(func(context.Context) error { return nil }))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Stop()
	if got := r.Name(); got != "hourly" {
		t.Errorf("Name = %q, want hourly", got)
	}
}

func TestGroupTryEnqueueQueueFull(t *testing.T) {
	q, release := blocked(t)
	defer release()
	ctx := context.Background()
	noop := fnJob(func(context.Context) error { return nil })
	for i := 0; ; i++ {
		err := q.TrySubmit(ctx, noop)
		if errors.Is(err, gokue.ErrQueueFull) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if i > 100 {
			t.Fatal("queue never filled")
		}
	}
	g := q.NewGroup()
	if _, err := g.TryEnqueue(ctx, noop); !errors.Is(err, gokue.ErrQueueFull) {
		t.Fatalf("TryEnqueue = %v, want ErrQueueFull", err)
	}
	if g.Len() != 0 {
		t.Errorf("Len = %d after a rejected job, want 0", g.Len())
	}
}

type answerJob struct{}

func (*answerJob) Process(context.Context) (int, error) { return 42, nil }

func TestTypedJobNames(t *testing.T) {
	q, err := gokue.NewQueue()
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close(context.Background())
	ctx := waitCtx(t)

	f, err := gokue.EnqueueTyped[int](ctx, q, &answerJob{})
	if err != nil {
		t.Fatal(err)
	}
	if v, err := f.Wait(ctx); err != nil || v != 42 {
		t.Fatalf("pointer job Wait = %d, %v", v, err)
	}
	anon := struct{ gokue.TypedJob[int] }{gokue.TypedFunc[int](func(context.Context) (int, error) { return 1, nil })}
	g, err := gokue.EnqueueTyped[int](ctx, q, anon)
	if err != nil {
		t.Fatal(err)
	}
	if v, err := g.Wait(ctx); err != nil || v != 1 {
		t.Fatalf("anonymous job Wait = %d, %v", v, err)
	}
	eventually(t, func() bool {
		s := q.JobStats()
		return s["answerJob"].Processed == 1 && s["anonymous"].Processed == 1
	})
}

func TestParseCronInvalidValues(t *testing.T) {
	for _, expr := range []string{"x-5 * * * *", "1-y * * * *", "z * * * *", "z/5 * * * *"} {
		if _, err := gokue.ParseCron(expr); !errors.Is(err, gokue.ErrInvalidSchedule) {
			t.Errorf("ParseCron(%q) = %v, want ErrInvalidSchedule", expr, err)
		}
	}
}

func TestCancelJobsHeldByLimit(t *testing.T) {
	q, err := gokue.NewQueue(gokue.WithWorkerCount(2), gokue.WithLimit("fnJob", gokue.Limit{Concurrency: 1}))
	if err != nil {
		t.Fatal(err)
	}
	ctx := waitCtx(t)
	release := make(chan struct{})
	if err := q.Submit(ctx, fnJob(func(context.Context) error { <-release; return nil })); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return q.Stats().Running == 1 })

	noop := fnJob(func(context.Context) error { return nil })
	h2, err := q.Enqueue(ctx, noop)
	if err != nil {
		t.Fatal(err)
	}
	h3, err := q.Enqueue(ctx, noop)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond) // let the scheduler hold both behind the limit
	for _, h := range []*gokue.Handle{h2, h3} {
		if err := h.Cancel(ctx); err != nil {
			t.Fatal(err)
		}
		if err := h.Wait(ctx); !errors.Is(err, gokue.ErrCancelled) {
			t.Fatalf("Wait = %v, want ErrCancelled", err)
		}
	}
	close(release)
	if err := q.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if s := q.Stats(); s.Cancelled != 2 || s.Processed != 1 {
		t.Errorf("Stats = %+v, want 2 cancelled and 1 succeeded", s)
	}
}
