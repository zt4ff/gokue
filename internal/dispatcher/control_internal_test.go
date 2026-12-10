package dispatcher

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/zt4ff/gokue/v2/backend"
	"github.com/zt4ff/gokue/v2/job"
)

func TestRemoteErrorMessage(t *testing.T) {
	err := &RemoteError{ID: "j1", Msg: "boom"}
	if !strings.Contains(err.Error(), "boom") || !strings.Contains(err.Error(), "j1") {
		t.Errorf("Error() = %q", err.Error())
	}
}

func TestControlLifecycle(t *testing.T) {
	c := newControl(&Dispatcher{}, "j1")
	if ok, running := c.requestCancel(); !ok || running {
		t.Fatalf("requestCancel on a queued job = %v, %v; want true, false", ok, running)
	}
	ctx, end := c.begin(context.Background())
	if !errors.Is(context.Cause(ctx), ErrCancelled) {
		t.Errorf("attempt of a cancelled job has cause %v, want ErrCancelled", context.Cause(ctx))
	}
	end()
	c.finish(ErrCancelled)
	select {
	case <-c.Done():
	default:
		t.Fatal("Done not closed after finish")
	}
	if ok, _ := c.requestCancel(); ok {
		t.Error("requestCancel on a finished job reported ok")
	}
	var nilCtx context.Context
	if err := c.Wait(nilCtx); !errors.Is(err, ErrNilCtx) {
		t.Errorf("Wait(nil) = %v, want ErrNilCtx", err)
	}

	var none *Control
	parent := context.Background()
	got, endNone := none.begin(parent)
	endNone()
	if got != parent {
		t.Error("begin on a nil Control did not return the parent context")
	}
}

func TestKeysSweepExpired(t *testing.T) {
	var k keys
	if mine, _ := k.claim("a", time.Millisecond, nil); mine == nil {
		t.Fatal("first claim failed")
	}
	time.Sleep(2 * time.Millisecond)
	k.mu.Lock()
	k.lastSweep = time.Now().Add(-2 * keySweepInterval)
	k.mu.Unlock()
	if mine, existing := k.claim("b", time.Hour, nil); mine == nil || existing != nil {
		t.Fatal("claim of a new key failed")
	}
	k.mu.Lock()
	_, ok := k.m["a"]
	k.mu.Unlock()
	if ok {
		t.Error("expired key was not swept")
	}
	if k.lookup("a") != nil {
		t.Error("lookup found an expired key")
	}
}

// faultyStore wraps a MemoryStore and injects errors.
type faultyStore struct {
	*backend.MemoryStore
	getErr    error
	deleteErr error
	saveErr   func(n int) error // for the n-th Save, counting from 1
	saves     int
}

func (s *faultyStore) Save(ctx context.Context, rec backend.JobRecord) error {
	s.saves++
	if s.saveErr != nil {
		if err := s.saveErr(s.saves); err != nil {
			return err
		}
	}
	return s.MemoryStore.Save(ctx, rec)
}

func (s *faultyStore) Get(ctx context.Context, id job.ID) (backend.JobRecord, error) {
	if s.getErr != nil {
		return backend.JobRecord{}, s.getErr
	}
	return s.MemoryStore.Get(ctx, id)
}

func (s *faultyStore) Delete(ctx context.Context, id job.ID) error {
	if s.deleteErr != nil {
		return s.deleteErr
	}
	return s.MemoryStore.Delete(ctx, id)
}

func TestSaveKeyedPaths(t *testing.T) {
	ctx := context.Background()
	boom := errors.New("boom")
	id := KeyID("order-1")
	rec := backend.JobRecord{ID: id, Name: "job", Status: backend.StatusPending, CreatedAt: time.Now()}
	old := backend.JobRecord{ID: id, Name: "job", Status: backend.StatusSucceeded, CreatedAt: time.Now().Add(-2 * time.Hour)}
	failOn := func(n int, err error) func(int) error {
		return func(i int) error {
			if i == n {
				return err
			}
			return nil
		}
	}
	tests := []struct {
		name    string
		existed *backend.JobRecord
		store   faultyStore
		want    error
	}{
		{name: "record gone after conflict", store: faultyStore{saveErr: failOn(1, backend.ErrAlreadyExists)}},
		{name: "get fails", existed: &old, store: faultyStore{getErr: boom}, want: boom},
		{name: "unexpired key", existed: &rec, want: ErrDuplicate},
		{name: "delete fails", existed: &old, store: faultyStore{deleteErr: boom}, want: boom},
		{name: "replaced concurrently", existed: &old, store: faultyStore{saveErr: failOn(2, backend.ErrAlreadyExists)}, want: ErrDuplicate},
		{name: "replace save fails", existed: &old, store: faultyStore{saveErr: failOn(2, boom)}, want: boom},
		{name: "expired key replaced", existed: &old},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := tt.store
			s.MemoryStore = backend.NewMemoryStore()
			if tt.existed != nil {
				if err := s.MemoryStore.Save(ctx, *tt.existed); err != nil {
					t.Fatal(err)
				}
			}
			d := &Dispatcher{store: &s}
			err := d.saveKeyed(ctx, rec, time.Hour)
			if !errors.Is(err, tt.want) {
				t.Fatalf("saveKeyed = %v, want %v", err, tt.want)
			}
			if tt.want == nil {
				got, err := s.MemoryStore.Get(ctx, id)
				if err != nil || got.Status != backend.StatusPending {
					t.Fatalf("stored record = %+v, %v; want the new pending one", got, err)
				}
			}
		})
	}
}

func TestStoredOutcomeErrors(t *testing.T) {
	ctx := context.Background()
	s := &faultyStore{MemoryStore: backend.NewMemoryStore()}
	d := &Dispatcher{store: s}
	if err, ok := d.storedOutcome(ctx, "missing"); !ok || !errors.Is(err, ErrJobNotFound) {
		t.Errorf("storedOutcome(missing) = %v, %v; want ErrJobNotFound, true", err, ok)
	}
	s.getErr = errors.New("store down")
	if _, ok := d.storedOutcome(ctx, "missing"); ok {
		t.Error("storedOutcome reported an outcome while the store failed")
	}
}
