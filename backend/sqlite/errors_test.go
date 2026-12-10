package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/zt4ff/gokue/v2/backend"
)

func TestOpenUnreachablePath(t *testing.T) {
	if _, err := Open(context.Background(), filepath.Join(t.TempDir(), "missing", "jobs.db")); err == nil {
		t.Fatal("Open in a missing directory succeeded")
	}
}

// allMethods calls every JobStore method and returns its error by name.
func allMethods(ctx context.Context, s *Store) map[string]error {
	rec := backend.JobRecord{ID: "a", Name: "job", Status: backend.StatusPending, CreatedAt: time.Now()}
	errs := map[string]error{
		"Migrate": s.Migrate(ctx),
		"Save":    s.Save(ctx, rec),
		"Update":  s.Update(ctx, rec),
		"Delete":  s.Delete(ctx, "a"),
	}
	_, errs["Get"] = s.Get(ctx, "a")
	_, errs["Claim"] = s.Claim(ctx)
	_, errs["List"] = s.List(ctx, backend.ListFilter{})
	_, errs["RequeueStale"] = s.RequeueStale(ctx, time.Minute)
	return errs
}

func TestStoreErrors(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RequeueStale(ctx, -time.Second); err == nil {
		t.Error("RequeueStale with a negative lease succeeded")
	}

	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for name, err := range allMethods(ctx, s) {
		if err == nil || errors.Is(err, backend.ErrNotFound) || errors.Is(err, backend.ErrStoreClosed) {
			t.Errorf("%s on a closed database = %v, want a database error", name, err)
		}
	}

	if err := s.Close(ctx); err != nil {
		t.Fatal(err)
	}
	for name, err := range allMethods(ctx, s) {
		if !errors.Is(err, backend.ErrStoreClosed) {
			t.Errorf("%s on a closed store = %v, want ErrStoreClosed", name, err)
		}
	}
}
