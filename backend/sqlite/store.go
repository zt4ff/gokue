// Package sqlite provides a SQLite-backed backend.JobStore for gokue, for
// single-host deployments that want jobs to survive restarts without running
// a database server. It uses the pure-Go modernc.org/sqlite driver, so it
// needs no cgo.
//
//	store, err := sqlite.Open(ctx, "jobs.db")
//	err = store.Migrate(ctx) // creates the table and index if missing
//	q, err := gokue.NewQueue(gokue.WithStore(store, codec))
//
// Several queues, in one process or in several processes on the same host,
// can share a database file: each claim is a single UPDATE, which SQLite
// runs atomically. Do not put the file on a network file system.
package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	sqlite3 "modernc.org/sqlite"
	sqlite3lib "modernc.org/sqlite/lib"

	"github.com/zt4ff/gokue/v2/backend"
	"github.com/zt4ff/gokue/v2/job"
)

// DefaultTable is the table used when WithTable is not given.
const DefaultTable = "gokue_jobs"

const columns = "id, name, payload, attempts, status, version, created_at, started_at, finished_at, last_error, run_at"

var identifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Store is a SQLite-backed backend.JobStore. It is safe for concurrent use.
// Times are stored as Unix nanoseconds in UTC.
type Store struct {
	db       *sql.DB
	table    string // quoted
	index    string // quoted
	ownsDB   bool
	closed   atomic.Bool
	nowNanos func() int64
}

var _ backend.JobStore = (*Store)(nil)

// Option configures a Store.
type Option func(*Store) error

// WithTable sets the table name, which must be a plain SQL identifier.
func WithTable(name string) Option {
	return func(s *Store) error {
		if !identifier.MatchString(name) {
			return fmt.Errorf("sqlite: invalid table name %q", name)
		}
		s.table = `"` + name + `"`
		s.index = `"` + name + `_claim_idx"`
		return nil
	}
}

// New returns a store that uses db, opened with the "sqlite" driver from
// modernc.org/sqlite. Close does not close db; the caller owns it. Set a
// busy timeout on db (Open uses 5s) so concurrent writers wait for each
// other instead of failing with SQLITE_BUSY.
func New(db *sql.DB, opts ...Option) (*Store, error) {
	if db == nil {
		return nil, errors.New("sqlite: db cannot be nil")
	}
	s := &Store{db: db, nowNanos: func() int64 { return time.Now().UnixNano() }}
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

// Open opens the database file at path, creating it if needed, and returns
// a store that owns it: Close closes it. It enables WAL journaling and a 5s
// busy timeout. path ":memory:" gives a private in-memory database, useful
// in tests.
func Open(ctx context.Context, path string, opts ...Option) (*Store, error) {
	if path == "" {
		return nil, errors.New("sqlite: path cannot be empty")
	}
	dsn := "file:" + url.PathEscape(path) + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_txlock=immediate"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("sqlite: open: %w", err)
	}
	if path == ":memory:" {
		// Each connection would get its own empty database.
		db.SetMaxOpenConns(1)
	}
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("sqlite: open: %w", err)
	}
	s, err := New(db, opts...)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	s.ownsDB = true
	return s, nil
}

// Migrate creates the table and the claim index if they do not exist.
func (s *Store) Migrate(ctx context.Context) error {
	if err := s.check(); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, fmt.Sprintf(`
CREATE TABLE IF NOT EXISTS %[1]s (
	id          TEXT PRIMARY KEY,
	name        TEXT NOT NULL,
	payload     BLOB NOT NULL,
	attempts    INTEGER NOT NULL DEFAULT 0,
	status      TEXT NOT NULL,
	version     INTEGER NOT NULL,
	created_at  INTEGER NOT NULL,
	started_at  INTEGER,
	finished_at INTEGER,
	last_error  TEXT NOT NULL DEFAULT '',
	run_at      INTEGER
);
CREATE INDEX IF NOT EXISTS %[2]s ON %[1]s (status, created_at, id);`, s.table, s.index))
	if err != nil {
		return fmt.Errorf("sqlite: migrate: %w", err)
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
	_, err := s.db.ExecContext(ctx,
		"INSERT INTO "+s.table+" ("+columns+") VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
		string(rec.ID), string(rec.Name), payload(rec.Payload), int64(rec.Attempts), string(rec.Status),
		rec.Version, rec.CreatedAt.UnixNano(), nanos(rec.StartedAt), nanos(rec.FinishedAt), rec.LastError, nanos(rec.RunAt))
	if err != nil {
		var se *sqlite3.Error
		if errors.As(err, &se) && (se.Code() == sqlite3lib.SQLITE_CONSTRAINT_PRIMARYKEY || se.Code() == sqlite3lib.SQLITE_CONSTRAINT_UNIQUE) {
			return backend.ErrAlreadyExists
		}
		return fmt.Errorf("sqlite: insert job record: %w", err)
	}
	return nil
}

// Get implements backend.JobStore.
func (s *Store) Get(ctx context.Context, id job.ID) (backend.JobRecord, error) {
	if err := s.check(); err != nil {
		return backend.JobRecord{}, err
	}
	row := s.db.QueryRowContext(ctx, "SELECT "+columns+" FROM "+s.table+" WHERE id = ?", string(id))
	return one(row, "get job record")
}

// Claim implements backend.JobStore. The claim is one UPDATE statement, so
// concurrent claimers never get the same job.
func (s *Store) Claim(ctx context.Context) (backend.JobRecord, error) {
	if err := s.check(); err != nil {
		return backend.JobRecord{}, err
	}
	now := s.nowNanos()
	row := s.db.QueryRowContext(ctx, `
UPDATE `+s.table+`
SET status = 'running', started_at = ?1, attempts = attempts + 1, version = version + 1
WHERE id = (
	SELECT id FROM `+s.table+`
	WHERE status = 'pending' AND (run_at IS NULL OR run_at <= ?1)
	ORDER BY created_at, id
	LIMIT 1
)
RETURNING `+columns, now)
	return one(row, "claim job record")
}

// Update implements backend.JobStore.
func (s *Store) Update(ctx context.Context, rec backend.JobRecord) error {
	if err := s.check(); err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `
UPDATE `+s.table+`
SET name = ?, payload = ?, attempts = ?, status = ?, started_at = ?,
	finished_at = ?, last_error = ?, run_at = ?, version = version + 1
WHERE id = ? AND version = ?`,
		string(rec.Name), payload(rec.Payload), int64(rec.Attempts), string(rec.Status), nanos(rec.StartedAt),
		nanos(rec.FinishedAt), rec.LastError, nanos(rec.RunAt), string(rec.ID), rec.Version)
	if err != nil {
		return fmt.Errorf("sqlite: update job record: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return fmt.Errorf("sqlite: update job record: %w", err)
	} else if n > 0 {
		return nil
	}
	var exists bool
	if err := s.db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM "+s.table+" WHERE id = ?)", string(rec.ID)).Scan(&exists); err != nil {
		return fmt.Errorf("sqlite: check job record: %w", err)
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
	res, err := s.db.ExecContext(ctx, "DELETE FROM "+s.table+" WHERE id = ?", string(id))
	if err != nil {
		return fmt.Errorf("sqlite: delete job record: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return fmt.Errorf("sqlite: delete job record: %w", err)
	} else if n == 0 {
		return backend.ErrNotFound
	}
	return nil
}

// List implements backend.JobStore.
func (s *Store) List(ctx context.Context, f backend.ListFilter) ([]backend.JobRecord, error) {
	if err := s.check(); err != nil {
		return nil, err
	}
	var status any
	if f.Status != nil {
		status = string(*f.Status)
	}
	limit := int64(-1)
	if f.Limit > 0 {
		limit = f.Limit
	}
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+columns+" FROM "+s.table+" WHERE (?1 IS NULL OR status = ?1) ORDER BY created_at, id LIMIT ?2",
		status, limit)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list job records: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var recs []backend.JobRecord
	for rows.Next() {
		rec, err := scanRecord(rows)
		if err != nil {
			return nil, fmt.Errorf("sqlite: list job records: %w", err)
		}
		recs = append(recs, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sqlite: list job records: %w", err)
	}
	return recs, nil
}

// RequeueStale implements backend.JobStore.
func (s *Store) RequeueStale(ctx context.Context, lease time.Duration) (int, error) {
	if lease < 0 {
		return 0, errors.New("sqlite: lease cannot be negative")
	}
	if err := s.check(); err != nil {
		return 0, err
	}
	cutoff := s.nowNanos() - int64(lease)
	res, err := s.db.ExecContext(ctx, `
UPDATE `+s.table+`
SET status = 'pending', started_at = NULL, version = version + 1
WHERE status = 'running' AND started_at < ?`, cutoff)
	if err != nil {
		return 0, fmt.Errorf("sqlite: requeue stale job records: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("sqlite: requeue stale job records: %w", err)
	}
	return int(n), nil
}

// Close implements backend.JobStore. It closes the database only if the
// store was created by Open. It is idempotent.
func (s *Store) Close(context.Context) error {
	if s == nil {
		return nil
	}
	if s.closed.CompareAndSwap(false, true) && s.ownsDB {
		return s.db.Close()
	}
	return nil
}

func (s *Store) check() error {
	if s == nil || s.db == nil {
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

func nanos(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UnixNano()
}

func fromNanos(n sql.NullInt64) *time.Time {
	if !n.Valid {
		return nil
	}
	t := time.Unix(0, n.Int64).UTC()
	return &t
}

type scanner interface{ Scan(dest ...any) error }

func one(row *sql.Row, op string) (backend.JobRecord, error) {
	rec, err := scanRecord(row)
	if errors.Is(err, sql.ErrNoRows) {
		return backend.JobRecord{}, backend.ErrNotFound
	}
	if err != nil {
		return backend.JobRecord{}, fmt.Errorf("sqlite: %s: %w", op, err)
	}
	return rec, nil
}

func scanRecord(row scanner) (backend.JobRecord, error) {
	var (
		rec                      backend.JobRecord
		id, name, status         string
		attempts, created        int64
		started, finished, runAt sql.NullInt64
	)
	err := row.Scan(&id, &name, &rec.Payload, &attempts, &status, &rec.Version, &created,
		&started, &finished, &rec.LastError, &runAt)
	if err != nil {
		return backend.JobRecord{}, err
	}
	rec.ID, rec.Name, rec.Status = job.ID(id), job.Name(name), backend.JobStatus(strings.TrimSpace(status))
	rec.Attempts = uint(attempts)
	rec.CreatedAt = time.Unix(0, created).UTC()
	rec.StartedAt, rec.FinishedAt, rec.RunAt = fromNanos(started), fromNanos(finished), fromNanos(runAt)
	return rec, nil
}
