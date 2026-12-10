package sqlite

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/zt4ff/gokue/v2/backend"
	"github.com/zt4ff/gokue/v2/backend/storetest"
	"github.com/zt4ff/gokue/v2/job"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close(ctx) })
	return store
}

func TestConformance(t *testing.T) {
	storetest.Run(t, func(t *testing.T) backend.JobStore { return newTestStore(t) })
}

func TestConformanceInMemory(t *testing.T) {
	storetest.Run(t, func(t *testing.T) backend.JobStore {
		store, err := Open(context.Background(), ":memory:")
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Migrate(context.Background()); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = store.Close(context.Background()) })
		return store
	})
}

func TestMigrateIsIdempotent(t *testing.T) {
	store := newTestStore(t)
	if err := store.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestSharedFileAcrossStores(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "shared.db")
	var stores []*Store
	for i := 0; i < 3; i++ {
		s, err := Open(ctx, path, WithTable("shared"))
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		defer s.Close(ctx)
		stores = append(stores, s)
	}
	const n = 60
	for i := 0; i < n; i++ {
		rec := backend.JobRecord{ID: job.ID(fmt.Sprintf("job-%02d", i)), Name: "x", CreatedAt: time.Now()}
		if err := stores[i%3].Save(ctx, rec); err != nil {
			t.Fatal(err)
		}
	}
	var (
		mu      sync.Mutex
		claimed = map[string]bool{}
		wg      sync.WaitGroup
	)
	for _, s := range stores {
		for w := 0; w < 4; w++ {
			wg.Add(1)
			go func(s *Store) {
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
					if claimed[string(rec.ID)] {
						t.Errorf("%s claimed twice", rec.ID)
					}
					claimed[string(rec.ID)] = true
					mu.Unlock()
				}
			}(s)
		}
	}
	wg.Wait()
	if len(claimed) != n {
		t.Fatalf("claimed %d jobs, want %d", len(claimed), n)
	}
}

func TestOptions(t *testing.T) {
	if _, err := New(nil); err == nil {
		t.Fatal("New(nil) should fail")
	}
	if _, err := Open(context.Background(), ""); err == nil {
		t.Fatal("Open with empty path should fail")
	}
	for _, name := range []string{"", "a.b", "x;drop", "1abc"} {
		if _, err := Open(context.Background(), ":memory:", WithTable(name)); err == nil {
			t.Errorf("WithTable(%q) should fail", name)
		}
	}
	var nilStore *Store
	if err := nilStore.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := nilStore.Get(context.Background(), "x"); !errors.Is(err, backend.ErrNilStore) {
		t.Fatalf("nil store Get = %v", err)
	}
}
