package gokue_test

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/zt4ff/gokue/v2"
	"github.com/zt4ff/gokue/v2/backend"
)

type square struct{ n int }

func (s square) Process(context.Context) (int, error) { return s.n * s.n, nil }

type report struct{}

func (report) Name() string { return "monthly-report" }

func (report) Process(context.Context) (string, error) { return "ok", nil }

func TestEnqueueTyped(t *testing.T) {
	q, err := gokue.NewQueue(gokue.WithWorkerCount(4))
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close(context.Background())

	var futures []*gokue.Future[int]
	for i := 0; i < 10; i++ {
		f, err := gokue.EnqueueTyped[int](context.Background(), q, square{i})
		if err != nil {
			t.Fatal(err)
		}
		futures = append(futures, f)
	}
	for i, f := range futures {
		got, err := f.Wait(waitCtx(t))
		if err != nil || got != i*i {
			t.Fatalf("future %d = %d, %v; want %d", i, got, err, i*i)
		}
	}

	f, err := gokue.TryEnqueueTyped[string](context.Background(), q, report{})
	if err != nil {
		t.Fatal(err)
	}
	if s, err := f.Wait(waitCtx(t)); s != "ok" || err != nil {
		t.Fatalf("report = %q, %v", s, err)
	}
	stats := q.JobStats()
	if stats["square"].Processed != 10 || stats["monthly-report"].Processed != 1 {
		t.Fatalf("JobStats = %+v, want names square and monthly-report", stats)
	}
}

func TestEnqueueTypedRetriesAndErrors(t *testing.T) {
	q, err := gokue.NewQueue(gokue.WithMaxRetries(2), gokue.WithRetryDelay(time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close(context.Background())

	attempts := 0
	flaky := gokue.TypedFunc[string](func(context.Context) (string, error) {
		attempts++
		if attempts < 3 {
			return "partial", errors.New("not yet")
		}
		return "attempt " + strconv.Itoa(attempts), nil
	})
	f, err := gokue.EnqueueTyped[string](context.Background(), q, flaky)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := f.Wait(waitCtx(t)); got != "attempt 3" || err != nil {
		t.Fatalf("Wait = %q, %v; want the successful attempt's value", got, err)
	}

	boom := errors.New("boom")
	f, err = gokue.EnqueueTyped[string](context.Background(), q, gokue.TypedFunc[string](func(context.Context) (string, error) {
		return "ignored", boom
	}), gokue.MaxRetries(0))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := f.Wait(waitCtx(t)); got != "" || !errors.Is(err, boom) {
		t.Fatalf("Wait = %q, %v; want zero value and boom", got, err)
	}
	if q.JobStats()["TypedFunc"].Failed != 1 {
		t.Fatalf("JobStats = %+v", q.JobStats())
	}
}

func TestEnqueueTypedCancel(t *testing.T) {
	q, release := blocked(t)
	defer release()
	f, err := gokue.EnqueueTyped[int](context.Background(), q, square{3})
	if err != nil {
		t.Fatal(err)
	}
	if f.ID() == "" || f.Handle().ID() != f.ID() {
		t.Fatal("future ID should match its handle")
	}
	if err := f.Cancel(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got, err := f.Wait(waitCtx(t)); got != 0 || !errors.Is(err, gokue.ErrCancelled) {
		t.Fatalf("Wait = %d, %v", got, err)
	}
}

func TestEnqueueTypedErrors(t *testing.T) {
	if _, err := gokue.EnqueueTyped[int](context.Background(), nil, square{1}); !errors.Is(err, gokue.ErrNilQueue) {
		t.Fatalf("nil queue: %v", err)
	}
	q, err := gokue.NewQueue()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gokue.EnqueueTyped[int](context.Background(), q, nil); !errors.Is(err, gokue.ErrNilJob) {
		t.Fatalf("nil job: %v", err)
	}
	if err := q.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := gokue.EnqueueTyped[int](context.Background(), q, square{1}); !errors.Is(err, gokue.ErrClosed) {
		t.Fatalf("closed: %v", err)
	}

	p, err := gokue.NewQueue(gokue.WithStore(backend.NewMemoryStore(), backend.NewCodec()))
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close(context.Background())
	if _, err := gokue.EnqueueTyped[int](context.Background(), p, square{1}); !errors.Is(err, gokue.ErrTypedPersistent) {
		t.Fatalf("persistent: %v", err)
	}
}
