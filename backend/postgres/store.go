// Package postgres provides a PostgreSQL-backed backend.JobStore for gokue.
//
// Claim uses SELECT ... FOR UPDATE SKIP LOCKED, so any number of queues in
// any number of processes can share one table without claiming the same job.
//
//	pool, err := pgxpool.New(ctx, "postgres://localhost/app")
//	store, err := postgres.New(pool)
//	err = store.Migrate(ctx) // creates the table and index if missing
//	q, err := gokue.NewQueue(gokue.WithStore(store, codec))
package postgres

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zt4ff/gokue/v2/backend"
	"github.com/zt4ff/gokue/v2/job"
)

// DefaultTable is the table used when WithTable is not given.
const DefaultTable = "gokue_jobs"

const columns = "id, name, payload, attempts, status, version, created_at, started_at, finished_at, last_error, run_at"

var identifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Store is a PostgreSQL-backed backend.JobStore. It is safe for concurrent use.
type Store struct {
	pool      *pgxpool.Pool
	table     string // quoted, possibly schema-qualified
	indexName string // quoted, unqualified
	ownsPool  bool
	closed    atomic.Bool
}

var _ backend.JobStore = (*Store)(nil)

// Option configures a Store.
type Option func(*Store) error

// WithTable sets the table name, optionally schema-qualified ("jobs" or
// "queue.jobs"). Each part must be a plain SQL identifier.
func WithTable(name string) Option {
	return func(s *Store) error {
		parts := strings.Split(name, ".")
		if len(parts) > 2 {
			return fmt.Errorf("postgres: invalid table name %q", name)
		}
		for _, p := range parts {
			if !identifier.MatchString(p) {
				return fmt.Errorf("postgres: invalid table name %q", name)
			}
		}
		s.table = pgx.Identifier(parts).Sanitize()
		s.indexName = pgx.Identifier{parts[len(parts)-1] + "_claim_idx"}.Sanitize()
		return nil
	}
}

// New returns a store that uses pool. Close does not close pool; the caller
// owns it.
func New(pool *pgxpool.Pool, opts ...Option) (*Store, error) {
	if pool == nil {
		return nil, errors.New("postgres: pool cannot be nil")
	}
	s := &Store{pool: pool}
	if err := WithTable(DefaultTable)(s); err != nil {
		return nil, err
	}
	for _, opt := range opts {
		if err := opt(s); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// Open connects to connString and returns a store that owns the pool: Close
// closes it.
func Open(ctx context.Context, connString string, opts ...Option) (*Store, error) {
	pool, err := pgxpool.New(ctx, connString)
	if err != nil {
		return nil, fmt.Errorf("postgres: connect: %w", err)
	}
	s, err := New(pool, opts...)
	if err != nil {
		pool.Close()
		return nil, err
	}
	s.ownsPool = true
	return s, nil
}

// Migrate creates the table and the claim index if they do not exist.
func (s *Store) Migrate(ctx context.Context) error {
	if err := s.check(); err != nil {
		return err
	}
	_, err := s.pool.Exec(ctx, fmt.Sprintf(`
CREATE TABLE IF NOT EXISTS %[1]s (
	id          TEXT PRIMARY KEY,
	name        TEXT NOT NULL,
	payload     BYTEA NOT NULL,
	attempts    BIGINT NOT NULL DEFAULT 0,
	status      TEXT NOT NULL,
	version     BIGINT NOT NULL,
	created_at  TIMESTAMPTZ NOT NULL,
	started_at  TIMESTAMPTZ,
	finished_at TIMESTAMPTZ,
	last_error  TEXT NOT NULL DEFAULT '',
	run_at      TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS %[2]s ON %[1]s (created_at, id) WHERE status = 'pending';`,
		s.table, s.indexName))
	if err != nil {
		return fmt.Errorf("postgres: migrate: %w", err)
	}
	return nil
}

// Save implements backend.JobStore.
func (s *Store) Save(ctx context.Context, rec backend.JobRecord) error {
	if err := s.check(); err != nil {
		return err
	}
	if rec.Status == "" {
		rec.Status = backend.StatusPending
	}
	if rec.Version == 0 {
		rec.Version = 1
	}
	_, err := s.pool.Exec(ctx,
		"INSERT INTO "+s.table+" ("+columns+") VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)",
		string(rec.ID), string(rec.Name), payload(rec.Payload), int64(rec.Attempts), string(rec.Status),
		rec.Version, rec.CreatedAt, rec.StartedAt, rec.FinishedAt, rec.LastError, rec.RunAt)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return backend.ErrAlreadyExists
		}
		return fmt.Errorf("postgres: insert job record: %w", err)
	}
	return nil
}

// Get implements backend.JobStore.
func (s *Store) Get(ctx context.Context, id job.ID) (backend.JobRecord, error) {
	if err := s.check(); err != nil {
		return backend.JobRecord{}, err
	}
	rows, err := s.pool.Query(ctx, "SELECT "+columns+" FROM "+s.table+" WHERE id = $1", string(id))
	return one(rows, err, "get job record")
}

// Claim implements backend.JobStore. Concurrent claimers skip rows locked by
// each other instead of waiting, so no job is claimed twice.
func (s *Store) Claim(ctx context.Context) (backend.JobRecord, error) {
	if err := s.check(); err != nil {
		return backend.JobRecord{}, err
	}
	now := time.Now().UTC()
	rows, err := s.pool.Query(ctx, `
UPDATE `+s.table+`
SET status = 'running', started_at = $1, attempts = attempts + 1, version = version + 1
WHERE id = (
	SELECT id FROM `+s.table+`
	WHERE status = 'pending' AND (run_at IS NULL OR run_at <= $1)
	ORDER BY created_at, id
	LIMIT 1
	FOR UPDATE SKIP LOCKED
)
RETURNING `+columns, now)
	return one(rows, err, "claim job record")
}

// Update implements backend.JobStore.
func (s *Store) Update(ctx context.Context, rec backend.JobRecord) error {
	if err := s.check(); err != nil {
		return err
	}
	tag, err := s.pool.Exec(ctx, `
UPDATE `+s.table+`
SET name = $3, payload = $4, attempts = $5, status = $6, started_at = $7,
	finished_at = $8, last_error = $9, run_at = $10, version = version + 1
WHERE id = $1 AND version = $2`,
		string(rec.ID), rec.Version, string(rec.Name), payload(rec.Payload), int64(rec.Attempts),
		string(rec.Status), rec.StartedAt, rec.FinishedAt, rec.LastError, rec.RunAt)
	if err != nil {
		return fmt.Errorf("postgres: update job record: %w", err)
	}
	if tag.RowsAffected() > 0 {
		return nil
	}
	var exists bool
	if err := s.pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM "+s.table+" WHERE id = $1)", string(rec.ID)).Scan(&exists); err != nil {
		return fmt.Errorf("postgres: check job record: %w", err)
	}
	if !exists {
		return backend.ErrNotFound
	}
	return backend.ErrConflict
}

// Delete implements backend.JobStore.
func (s *Store) Delete(ctx context.Context, id job.ID) error {
	if err := s.check(); err != nil {
		return err
	}
	tag, err := s.pool.Exec(ctx, "DELETE FROM "+s.table+" WHERE id = $1", string(id))
	if err != nil {
		return fmt.Errorf("postgres: delete job record: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return backend.ErrNotFound
	}
	return nil
}

// List implements backend.JobStore.
func (s *Store) List(ctx context.Context, f backend.ListFilter) ([]backend.JobRecord, error) {
	if err := s.check(); err != nil {
		return nil, err
	}
	var status *string
	if f.Status != nil {
		v := string(*f.Status)
		status = &v
	}
	var limit *int64
	if f.Limit > 0 {
		limit = &f.Limit
	}
	rows, err := s.pool.Query(ctx,
		"SELECT "+columns+" FROM "+s.table+
			" WHERE ($1::text IS NULL OR status = $1) ORDER BY created_at, id LIMIT $2",
		status, limit)
	if err != nil {
		return nil, fmt.Errorf("postgres: list job records: %w", err)
	}
	recs, err := pgx.CollectRows(rows, scanRecord)
	if err != nil {
		return nil, fmt.Errorf("postgres: list job records: %w", err)
	}
	return recs, nil
}

// RequeueStale implements backend.JobStore.
func (s *Store) RequeueStale(ctx context.Context, lease time.Duration) (int, error) {
	if lease < 0 {
		return 0, errors.New("postgres: lease cannot be negative")
	}
	if err := s.check(); err != nil {
		return 0, err
	}
	cutoff := time.Now().UTC().Add(-lease)
	tag, err := s.pool.Exec(ctx, `
UPDATE `+s.table+`
SET status = 'pending', started_at = NULL, version = version + 1
WHERE status = 'running' AND started_at < $1`, cutoff)
	if err != nil {
		return 0, fmt.Errorf("postgres: requeue stale job records: %w", err)
	}
	return int(tag.RowsAffected()), nil
}

// Close implements backend.JobStore. It closes the pool only if the store was
// created by Open. It is idempotent.
func (s *Store) Close(context.Context) error {
	if s == nil {
		return nil
	}
	if s.closed.CompareAndSwap(false, true) && s.ownsPool {
		s.pool.Close()
	}
	return nil
}

func (s *Store) check() error {
	if s == nil || s.pool == nil {
		return backend.ErrNilStore
	}
	if s.closed.Load() {
		return backend.ErrStoreClosed
	}
	return nil
}

// payload maps nil to an empty slice; the column is NOT NULL.
func payload(p []byte) []byte {
	if p == nil {
		return []byte{}
	}
	return p
}

func one(rows pgx.Rows, err error, op string) (backend.JobRecord, error) {
	if err != nil {
		return backend.JobRecord{}, fmt.Errorf("postgres: %s: %w", op, err)
	}
	rec, err := pgx.CollectExactlyOneRow(rows, scanRecord)
	if errors.Is(err, pgx.ErrNoRows) {
		return backend.JobRecord{}, backend.ErrNotFound
	}
	if err != nil {
		return backend.JobRecord{}, fmt.Errorf("postgres: %s: %w", op, err)
	}
	return rec, nil
}

func scanRecord(row pgx.CollectableRow) (backend.JobRecord, error) {
	var (
		rec               backend.JobRecord
		id, name, status  string
		attempts          int64
		started, finished *time.Time
		runAt             *time.Time
	)
	err := row.Scan(&id, &name, &rec.Payload, &attempts, &status, &rec.Version, &rec.CreatedAt,
		&started, &finished, &rec.LastError, &runAt)
	if err != nil {
		return backend.JobRecord{}, err
	}
	rec.ID, rec.Name, rec.Status = job.ID(id), job.Name(name), backend.JobStatus(status)
	rec.Attempts = uint(attempts)
	rec.CreatedAt = rec.CreatedAt.UTC()
	rec.StartedAt, rec.FinishedAt, rec.RunAt = utc(started), utc(finished), utc(runAt)
	return rec, nil
}

func utc(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}
