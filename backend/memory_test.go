package backend

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/zt4ff/gokue/v2/job"
)

func newRecord(id string, created time.Time) JobRecord {
	return JobRecord{
		ID:        job.ID(id),
		Name:      job.Name("testJob"),
		Payload:   []byte("payload-" + id),
		CreatedAt: created,
	}
}

func TestMemoryStorePayloadIsolation(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := NewMemoryStore()

	rec := newRecord("1", time.Now().UTC())
	if err := store.Save(ctx, rec); err != nil {
		t.Fatalf("Save: %v", err)
	}

	got, err := store.Get(ctx, rec.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	got.Payload[0] = 'X'

	again, err := store.Get(ctx, rec.ID)
	if err != nil {
		t.Fatalf("Get again: %v", err)
	}
	if string(again.Payload) != "payload-1" {
		t.Fatalf("payload mutated: %q", again.Payload)
	}
}

func TestMemoryStoreContextCancellation(t *testing.T) {
	t.Parallel()

	store := NewMemoryStore()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := store.Save(ctx, newRecord("1", time.Now().UTC())); !errors.Is(err, context.Canceled) {
		t.Fatalf("Save error = %v, want context.Canceled", err)
	}
	if _, err := store.Get(ctx, "1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Get error = %v, want context.Canceled", err)
	}
	if _, err := store.Claim(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Claim error = %v, want context.Canceled", err)
	}
	if _, err := store.List(ctx, ListFilter{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("List error = %v, want context.Canceled", err)
	}
	if _, err := store.RequeueStale(ctx, time.Minute); !errors.Is(err, context.Canceled) {
		t.Fatalf("RequeueStale error = %v, want context.Canceled", err)
	}
}

func TestMemoryStoreClose(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := NewMemoryStore()

	if err := store.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := store.Close(ctx); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if err := store.Save(ctx, newRecord("1", time.Now().UTC())); !errors.Is(err, ErrStoreClosed) {
		t.Fatalf("Save after Close error = %v, want ErrStoreClosed", err)
	}
	if _, err := store.Get(ctx, "1"); !errors.Is(err, ErrStoreClosed) {
		t.Fatalf("Get after Close error = %v, want ErrStoreClosed", err)
	}
}
