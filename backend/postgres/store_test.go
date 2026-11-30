package postgres

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zt4ff/gokue/v2/backend"
	"github.com/zt4ff/gokue/v2/backend/storetest"
)

// Integration tests run against a real server when GOKUE_POSTGRES_URI is set,
// for example:
//
//	docker run -d -p 5432:5432 -e POSTGRES_PASSWORD=postgres postgres:16
//	GOKUE_POSTGRES_URI=postgres://postgres:postgres@localhost:5432/postgres go test -race ./...
//
// Each test uses its own table, dropped on cleanup.
func newTestStore(t *testing.T) *Store {
	t.Helper()
	uri := os.Getenv("GOKUE_POSTGRES_URI")
	if uri == "" {
		t.Skip("GOKUE_POSTGRES_URI not set; skipping PostgreSQL integration test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, uri)
	if err != nil {
		t.Fatal(err)
	}
	table := strings.ToLower(fmt.Sprintf("jobs_%s_%d", strings.ReplaceAll(t.Name(), "/", "_"), time.Now().UnixNano()))
	store, err := New(pool, WithTable(table))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = store.Close(ctx)
		_, _ = pool.Exec(ctx, "DROP TABLE IF EXISTS "+store.table)
		pool.Close()
	})
	return store
}

func TestConformance(t *testing.T) {
	storetest.Run(t, func(t *testing.T) backend.JobStore { return newTestStore(t) })
}

func TestMigrateIsIdempotent(t *testing.T) {
	store := newTestStore(t)
	if err := store.Migrate(context.Background()); err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
}

func TestClosedStore(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	if err := store.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get(ctx, "x"); err != backend.ErrStoreClosed {
		t.Fatalf("Get after Close = %v, want ErrStoreClosed", err)
	}
	// The pool belongs to the caller and stays usable.
	if err := store.pool.Ping(ctx); err != nil {
		t.Fatalf("pool closed by Store.Close: %v", err)
	}
}

func TestOptions(t *testing.T) {
	for _, name := range []string{"", "a.b.c", "jobs;drop", `"jobs"`, "1jobs"} {
		if err := WithTable(name)(&Store{}); err == nil {
			t.Errorf("WithTable(%q) accepted", name)
		}
	}
	s := &Store{}
	if err := WithTable("queue.jobs")(s); err != nil {
		t.Fatal(err)
	}
	if s.table != `"queue"."jobs"` || s.indexName != `"jobs_claim_idx"` {
		t.Fatalf("table %s index %s", s.table, s.indexName)
	}
	if _, err := New(nil); err == nil {
		t.Fatal("New(nil) succeeded")
	}
}
