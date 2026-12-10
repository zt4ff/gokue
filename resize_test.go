package gokue_test

import (
	"context"
	"errors"
	"testing"

	"github.com/zt4ff/gokue/v2"
)

func TestQueueResize(t *testing.T) {
	q, err := gokue.NewQueue(gokue.WithWorkerCount(2))
	if err != nil {
		t.Fatal(err)
	}
	if got := q.Workers(); got != 2 {
		t.Fatalf("Workers = %d, want 2", got)
	}
	if err := q.Resize(5); err != nil {
		t.Fatal(err)
	}
	if got := q.Workers(); got != 5 {
		t.Fatalf("Workers after Resize(5) = %d", got)
	}
	if err := q.Resize(-1); !errors.Is(err, gokue.ErrInvalidWorkerCount) {
		t.Fatalf("Resize(-1) = %v", err)
	}
	if err := q.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := q.Resize(1); !errors.Is(err, gokue.ErrClosed) {
		t.Fatalf("Resize after Close = %v", err)
	}
	var nilQ *gokue.Queue
	if err := nilQ.Resize(1); !errors.Is(err, gokue.ErrNilQueue) {
		t.Fatalf("nil Resize = %v", err)
	}
}
