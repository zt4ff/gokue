package gokue

import (
	"context"
	"errors"
	"testing"
)

type namedResult struct {
	name string
	err  error
}

func (j namedResult) Process(context.Context) error { return j.err }
func (j namedResult) Name() string                  { return j.name }

func TestJobStatsPerName(t *testing.T) {
	q, err := NewQueue(WithWorkerCount(2), WithMaxRetries(1), WithRetryDelay(0))
	if err != nil {
		t.Fatal(err)
	}
	boom := errors.New("boom")
	for _, j := range []namedResult{{"ok", nil}, {"ok", nil}, {"bad", boom}} {
		if err := q.Submit(context.Background(), j); err != nil {
			t.Fatal(err)
		}
	}
	if err := q.Close(context.Background()); err != nil {
		t.Fatal(err)
	}

	jobs := q.JobStats()
	if ok := jobs["ok"]; ok.Enqueued != 2 || ok.Processed != 2 || ok.Failed != 0 {
		t.Fatalf("ok = %+v", ok)
	}
	if bad := jobs["bad"]; bad.Enqueued != 1 || bad.Failed != 1 || bad.Retried != 1 || bad.MaxDuration <= 0 {
		t.Fatalf("bad = %+v", bad)
	}
	if s := q.Stats(); s.Processed != 2 || s.Failed != 1 || s.Retried != 1 {
		t.Fatalf("totals = %+v", s)
	}
	var nilQueue *Queue
	if got := nilQueue.JobStats(); len(got) != 0 {
		t.Fatalf("nil queue JobStats = %v", got)
	}
}
