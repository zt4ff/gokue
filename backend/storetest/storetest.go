// Package storetest is a conformance test suite for backend.JobStore
// implementations. Call Run from a test in the implementation's package:
//
//	func TestConformance(t *testing.T) {
//		storetest.Run(t, func(t *testing.T) backend.JobStore {
//			return newEmptyStore(t) // register cleanup with t.Cleanup
//		})
//	}
//
// Timestamps written by the suite are UTC and truncated to the millisecond,
// so stores only need millisecond precision.
package storetest

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zt4ff/gokue/v2"
	"github.com/zt4ff/gokue/v2/backend"
	"github.com/zt4ff/gokue/v2/job"
)

// Factory returns a new, empty, ready-to-use store for one subtest. Stores
// returned by different calls must not share records. Release resources with
// t.Cleanup; the suite may already have closed the store by then.
type Factory func(t *testing.T) backend.JobStore

// Run runs every conformance test as a subtest of t.
func Run(t *testing.T, newStore Factory) {
	tests := []struct {
		name string
		fn   func(*testing.T, backend.JobStore)
	}{
		{"SaveGet", testSaveGet},
		{"SaveDefaults", testSaveDefaults},
		{"ClaimOrder", testClaimOrder},
		{"ClaimSkipsFutureRunAt", testClaimSkipsFutureRunAt},
		{"ClaimConcurrent", testClaimConcurrent},
		{"Update", testUpdate},
		{"Delete", testDelete},
		{"List", testList},
		{"RequeueStale", testRequeueStale},
		{"QueueRunsStoredJobs", testQueueRunsStoredJobs},
		{"Close", testClose},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tc.fn(t, newStore(t))
		})
	}
}

func ms(t time.Time) time.Time { return t.UTC().Truncate(time.Millisecond) }

func ptr(t time.Time) *time.Time { return &t }

func record(id string, created time.Time) backend.JobRecord {
	return backend.JobRecord{
		ID:        job.ID(id),
		Name:      "storetest",
		Payload:   []byte(`{"id":"` + id + `"}`),
		Status:    backend.StatusPending,
		CreatedAt: ms(created),
	}
}

func save(t *testing.T, s backend.JobStore, recs ...backend.JobRecord) {
	t.Helper()
	for _, r := range recs {
		if err := s.Save(context.Background(), r); err != nil {
			t.Fatalf("Save(%s): %v", r.ID, err)
		}
	}
}

func get(t *testing.T, s backend.JobStore, id job.ID) backend.JobRecord {
	t.Helper()
	rec, err := s.Get(context.Background(), id)
	if err != nil {
		t.Fatalf("Get(%s): %v", id, err)
	}
	return rec
}

func ids(recs []backend.JobRecord) []job.ID {
	out := make([]job.ID, len(recs))
	for i, r := range recs {
		out[i] = r.ID
	}
	return out
}

func equalTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}

func checkRecord(t *testing.T, got, want backend.JobRecord) {
	t.Helper()
	if got.ID != want.ID || got.Name != want.Name || string(got.Payload) != string(want.Payload) ||
		got.Attempts != want.Attempts || got.Status != want.Status || got.Version != want.Version ||
		!got.CreatedAt.Equal(want.CreatedAt) || !equalTime(got.StartedAt, want.StartedAt) ||
		!equalTime(got.FinishedAt, want.FinishedAt) || got.LastError != want.LastError ||
		!equalTime(got.RunAt, want.RunAt) {
		t.Fatalf("record mismatch\n got: %+v\nwant: %+v", got, want)
	}
}

func testSaveGet(t *testing.T, s backend.JobStore) {
	ctx := context.Background()
	now := time.Now()
	rec := record("a", now.Add(-time.Minute))
	rec.Attempts = 2
	rec.Version = 1
	rec.LastError = "boom"
	rec.RunAt = ptr(ms(now.Add(time.Hour)))
	save(t, s, rec)
	checkRecord(t, get(t, s, rec.ID), rec)

	running := record("b", now)
	running.Status = backend.StatusRunning
	running.Version = 1
	running.StartedAt = ptr(ms(now))
	running.FinishedAt = ptr(ms(now.Add(time.Second)))
	save(t, s, running)
	checkRecord(t, get(t, s, running.ID), running)

	if err := s.Save(ctx, rec); !errors.Is(err, backend.ErrAlreadyExists) {
		t.Fatalf("duplicate Save = %v, want ErrAlreadyExists", err)
	}
	if _, err := s.Get(ctx, "missing"); !errors.Is(err, backend.ErrNotFound) {
		t.Fatalf("Get missing = %v, want ErrNotFound", err)
	}
}

func testSaveDefaults(t *testing.T, s backend.JobStore) {
	rec := record("a", time.Now())
	rec.Status = ""
	rec.Version = 0
	save(t, s, rec)
	got := get(t, s, rec.ID)
	if got.Status != backend.StatusPending || got.Version != 1 {
		t.Fatalf("Save defaults: status %q version %d, want pending and 1", got.Status, got.Version)
	}
}

func testClaimOrder(t *testing.T, s backend.JobStore) {
	ctx := context.Background()
	base := time.Now().Add(-time.Minute)
	// Saved out of order; "b1" and "b2" share CreatedAt and are ordered by ID.
	save(t, s,
		record("c", base.Add(3*time.Second)),
		record("b2", base.Add(2*time.Second)),
		record("a", base.Add(time.Second)),
		record("b1", base.Add(2*time.Second)),
	)
	done := record("done", base)
	done.Status = backend.StatusSucceeded
	save(t, s, done)

	for _, want := range []job.ID{"a", "b1", "b2", "c"} {
		before := time.Now().Add(-time.Second)
		got, err := s.Claim(ctx)
		if err != nil {
			t.Fatalf("Claim: %v", err)
		}
		if got.ID != want {
			t.Fatalf("Claim = %s, want %s", got.ID, want)
		}
		if got.Status != backend.StatusRunning || got.Attempts != 1 || got.Version != 2 ||
			got.StartedAt == nil || got.StartedAt.Before(before) {
			t.Fatalf("claimed record = %+v, want running, attempts 1, version 2, StartedAt now", got)
		}
		checkRecord(t, get(t, s, want), got)
	}
	if _, err := s.Claim(ctx); !errors.Is(err, backend.ErrNotFound) {
		t.Fatalf("Claim on empty = %v, want ErrNotFound", err)
	}
}

func testClaimSkipsFutureRunAt(t *testing.T, s backend.JobStore) {
	ctx := context.Background()
	base := time.Now().Add(-time.Minute)
	delayed := record("delayed", base)
	delayed.RunAt = ptr(ms(time.Now().Add(time.Hour)))
	due := record("due", base.Add(time.Second))
	due.RunAt = ptr(ms(time.Now().Add(-time.Second)))
	save(t, s, delayed, due, record("plain", base.Add(2*time.Second)))

	for _, want := range []job.ID{"due", "plain"} {
		got, err := s.Claim(ctx)
		if err != nil || got.ID != want {
			t.Fatalf("Claim = %v, %v; want %s", got.ID, err, want)
		}
	}
	if _, err := s.Claim(ctx); !errors.Is(err, backend.ErrNotFound) {
		t.Fatalf("Claim = %v, want ErrNotFound while delayed is not due", err)
	}
	if got := get(t, s, "delayed"); got.Status != backend.StatusPending || !equalTime(got.RunAt, delayed.RunAt) {
		t.Fatalf("delayed record = %+v, want pending with RunAt %v", got, delayed.RunAt)
	}
}

func testClaimConcurrent(t *testing.T, s backend.JobStore) {
	ctx := context.Background()
	const jobs, claimers = 50, 8
	base := time.Now().Add(-time.Minute)
	for i := 0; i < jobs; i++ {
		save(t, s, record(fmt.Sprintf("j%02d", i), base.Add(time.Duration(i)*time.Millisecond)))
	}

	var mu sync.Mutex
	seen := map[job.ID]int{}
	var wg sync.WaitGroup
	for w := 0; w < claimers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				rec, err := s.Claim(ctx)
				if errors.Is(err, backend.ErrNotFound) {
					return
				}
				if err != nil {
					t.Error(err)
					return
				}
				mu.Lock()
				seen[rec.ID]++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	if len(seen) != jobs {
		t.Fatalf("claimed %d distinct jobs, want %d", len(seen), jobs)
	}
	for id, n := range seen {
		if n != 1 {
			t.Errorf("job %s claimed %d times", id, n)
		}
	}
}

func testUpdate(t *testing.T, s backend.JobStore) {
	ctx := context.Background()
	rec := record("a", time.Now().Add(-time.Minute))
	rec.RunAt = ptr(ms(time.Now().Add(-time.Second)))
	save(t, s, rec)
	claimed, err := s.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}

	next := claimed
	next.Name = "renamed"
	next.Payload = []byte(`{"v":2}`)
	next.Attempts = 3
	next.Status = backend.StatusFailed
	next.StartedAt = ptr(ms(time.Now().Add(-time.Second)))
	next.FinishedAt = ptr(ms(time.Now()))
	next.LastError = "failed for good"
	next.RunAt = nil
	if err := s.Update(ctx, next); err != nil {
		t.Fatalf("Update: %v", err)
	}
	want := next
	want.Version = claimed.Version + 1
	checkRecord(t, get(t, s, "a"), want)

	// The same version again is stale and must not be written.
	stale := next
	stale.Status = backend.StatusSucceeded
	if err := s.Update(ctx, stale); !errors.Is(err, backend.ErrConflict) {
		t.Fatalf("stale Update = %v, want ErrConflict", err)
	}
	checkRecord(t, get(t, s, "a"), want)

	// Optional fields can be set again and cleared.
	retry := want
	retry.Status = backend.StatusPending
	retry.StartedAt = nil
	retry.FinishedAt = nil
	retry.LastError = ""
	retry.RunAt = ptr(ms(time.Now().Add(time.Minute)))
	if err := s.Update(ctx, retry); err != nil {
		t.Fatalf("second Update: %v", err)
	}
	retry.Version = want.Version + 1
	checkRecord(t, get(t, s, "a"), retry)

	missing := record("missing", time.Now())
	missing.Version = 1
	if err := s.Update(ctx, missing); !errors.Is(err, backend.ErrNotFound) {
		t.Fatalf("Update missing = %v, want ErrNotFound", err)
	}
}

func testDelete(t *testing.T, s backend.JobStore) {
	ctx := context.Background()
	save(t, s, record("a", time.Now()), record("b", time.Now()))
	if err := s.Delete(ctx, "a"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := s.Get(ctx, "a"); !errors.Is(err, backend.ErrNotFound) {
		t.Fatalf("Get after Delete = %v, want ErrNotFound", err)
	}
	if err := s.Delete(ctx, "a"); !errors.Is(err, backend.ErrNotFound) {
		t.Fatalf("second Delete = %v, want ErrNotFound", err)
	}
	get(t, s, "b")
}

func testList(t *testing.T, s backend.JobStore) {
	ctx := context.Background()
	base := time.Now().Add(-time.Minute)
	for i, id := range []string{"j3", "j0", "j2", "j1"} {
		save(t, s, record(id, base.Add(time.Duration(i)*time.Second)))
	}
	if _, err := s.Claim(ctx); err != nil { // j3 is oldest and becomes running
		t.Fatal(err)
	}

	check := func(f backend.ListFilter, want ...job.ID) {
		t.Helper()
		recs, err := s.List(ctx, f)
		if err != nil {
			t.Fatalf("List(%+v): %v", f, err)
		}
		if fmt.Sprint(ids(recs)) != fmt.Sprint(want) {
			t.Fatalf("List(%+v) = %v, want %v", f, ids(recs), want)
		}
	}
	pending, running, failed := backend.StatusPending, backend.StatusRunning, backend.StatusFailed
	check(backend.ListFilter{}, "j3", "j0", "j2", "j1")
	check(backend.ListFilter{Limit: 2}, "j3", "j0")
	check(backend.ListFilter{Status: &pending}, "j0", "j2", "j1")
	check(backend.ListFilter{Status: &pending, Limit: 2}, "j0", "j2")
	check(backend.ListFilter{Status: &running}, "j3")
	check(backend.ListFilter{Status: &failed})
}

func testRequeueStale(t *testing.T, s backend.JobStore) {
	ctx := context.Background()
	base := time.Now().Add(-time.Minute)
	save(t, s, record("old", base), record("fresh", base.Add(time.Second)), record("pending", base.Add(2*time.Second)))
	old, err := s.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Backdate the first claim so only it is past the lease.
	old.StartedAt = ptr(ms(time.Now().Add(-time.Hour)))
	if err := s.Update(ctx, old); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Claim(ctx); err != nil {
		t.Fatal(err)
	}

	n, err := s.RequeueStale(ctx, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("RequeueStale = %d, want 1", n)
	}
	got := get(t, s, "old")
	if got.Status != backend.StatusPending || got.StartedAt != nil || got.Version != old.Version+2 || got.Attempts != 1 {
		t.Fatalf("requeued record = %+v, want pending, no StartedAt, version %d, attempts 1", got, old.Version+2)
	}
	if got := get(t, s, "fresh"); got.Status != backend.StatusRunning {
		t.Fatalf("fresh record status = %q, want running", got.Status)
	}
	if n, err := s.RequeueStale(ctx, time.Minute); err != nil || n != 0 {
		t.Fatalf("second RequeueStale = %d, %v; want 0", n, err)
	}
	if _, err := s.RequeueStale(ctx, -time.Second); err == nil {
		t.Fatal("RequeueStale with negative lease succeeded")
	}
}

var queueRuns atomic.Int64

type queueJob struct{ N int }

func (queueJob) Process(context.Context) error {
	queueRuns.Add(1)
	return nil
}

// A queue on the store runs jobs left pending by an earlier process as well as
// newly submitted ones.
func testQueueRunsStoredJobs(t *testing.T, s backend.JobStore) {
	ctx := context.Background()
	queueRuns.Store(0)
	codec := backend.NewCodec()
	if err := codec.Register("", queueJob{}); err != nil {
		t.Fatal(err)
	}
	const left = 10
	for i := 0; i < left; i++ {
		name, payload, err := codec.Encode(queueJob{N: i})
		if err != nil {
			t.Fatal(err)
		}
		rec := record(fmt.Sprintf("left-%d", i), time.Now())
		rec.Name, rec.Payload = name, payload
		save(t, s, rec)
	}

	q, err := gokue.NewQueue(
		gokue.WithStore(s, codec),
		gokue.WithWorkerCount(3),
		gokue.WithPollInterval(20*time.Millisecond),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := q.Submit(ctx, queueJob{N: left}); err != nil {
		t.Fatal(err)
	}

	succeeded := backend.StatusSucceeded
	deadline := time.Now().Add(10 * time.Second)
	for {
		recs, err := s.List(ctx, backend.ListFilter{Status: &succeeded})
		if err != nil {
			t.Fatal(err)
		}
		if len(recs) == left+1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d of %d jobs succeeded before timeout", len(recs), left+1)
		}
		time.Sleep(20 * time.Millisecond)
	}
	closeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := q.Close(closeCtx); err != nil {
		t.Fatal(err)
	}
	if got := queueRuns.Load(); got != left+1 {
		t.Fatalf("ran %d jobs, want %d", got, left+1)
	}
}

func testClose(t *testing.T, s backend.JobStore) {
	ctx := context.Background()
	if err := s.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := s.Close(ctx); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}
