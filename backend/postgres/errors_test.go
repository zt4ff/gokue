package postgres

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zt4ff/gokue/v2/backend"
)

func TestOpenErrors(t *testing.T) {
	ctx := context.Background()
	if _, err := Open(ctx, "postgres://bad host:%%"); err == nil {
		t.Error("Open with an invalid connection string succeeded")
	}
	if _, err := Open(ctx, "postgres://localhost/db", WithTable("bad;name")); err == nil {
		t.Error("Open with an invalid table name succeeded")
	}
}

func postgresURI(t *testing.T) string {
	t.Helper()
	uri := os.Getenv("GOKUE_POSTGRES_URI")
	if uri == "" {
		t.Skip("GOKUE_POSTGRES_URI not set; skipping PostgreSQL integration test")
	}
	return uri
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

func TestOpenMigrateClose(t *testing.T) {
	uri := postgresURI(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	table := fmt.Sprintf("jobs_open_%d", time.Now().UnixNano())
	s, err := Open(ctx, uri, WithTable(table))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool, err := pgxpool.New(context.Background(), uri)
		if err != nil {
			return
		}
		defer pool.Close()
		_, _ = pool.Exec(context.Background(), "DROP TABLE IF EXISTS "+table)
	})
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RequeueStale(ctx, -time.Second); err == nil {
		t.Error("RequeueStale with a negative lease succeeded")
	}
	if err := s.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(ctx); err != nil {
		t.Fatalf("second Close = %v", err)
	}
	for name, err := range allMethods(ctx, s) {
		if !errors.Is(err, backend.ErrStoreClosed) {
			t.Errorf("%s on a closed store = %v, want ErrStoreClosed", name, err)
		}
	}
}

func TestStoreErrorsOnClosedPool(t *testing.T) {
	uri := postgresURI(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, uri)
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(pool, WithTable(fmt.Sprintf("jobs_closed_%d", time.Now().UnixNano())))
	if err != nil {
		t.Fatal(err)
	}
	pool.Close()
	for name, err := range allMethods(ctx, s) {
		if err == nil || errors.Is(err, backend.ErrNotFound) || errors.Is(err, backend.ErrStoreClosed) {
			t.Errorf("%s on a closed pool = %v, want a database error", name, err)
		}
	}
}
