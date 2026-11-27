// Package store is the SQLite persistence of shipd.
//
// Most entities are stored as a JSON document (column data) next to a few indexed columns
// used for lookups and ordering. That keeps migrations small: adding a field to a record is
// a Go change only. Schema changes that need new indexed columns are added to migrations.
package store

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

var (
	ErrNotFound = errors.New("store: not found")
	ErrConflict = errors.New("store: conflict")
)

type Store struct {
	db *sql.DB
}

// Open opens (and migrates) the database at path. Use ":memory:" for tests.
func Open(path string) (*Store, error) {
	dsn := "file:" + path + "?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)&_txlock=immediate"
	if path == ":memory:" {
		// A shared in-memory db needs one connection so every query sees the same data.
		dsn = "file::memory:?_pragma=busy_timeout(10000)&_txlock=immediate"
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	if path == ":memory:" {
		db.SetMaxOpenConns(1)
	} else {
		db.SetMaxOpenConns(8)
	}
	s := &Store{db: db}
	if err := s.migrate(context.Background()); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

// DB exposes the handle for maintenance tasks and tests.
func (s *Store) DB() *sql.DB { return s.db }

var migrations = []string{
	// 1: initial schema
	`
CREATE TABLE users (id TEXT PRIMARY KEY, login TEXT NOT NULL UNIQUE, created_at INTEGER NOT NULL, data TEXT NOT NULL);
CREATE TABLE sessions (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, expires_at INTEGER NOT NULL);
CREATE INDEX sessions_user ON sessions(user_id);
CREATE TABLE orgs (id TEXT PRIMARY KEY, created_at INTEGER NOT NULL, data TEXT NOT NULL);
CREATE TABLE members (org_id TEXT NOT NULL, user_id TEXT NOT NULL, role TEXT NOT NULL, joined_at INTEGER NOT NULL, data TEXT NOT NULL, PRIMARY KEY(org_id, user_id));
CREATE INDEX members_user ON members(user_id);
CREATE TABLE invites (code TEXT PRIMARY KEY, org_id TEXT NOT NULL, created_at INTEGER NOT NULL, data TEXT NOT NULL);
CREATE TABLE api_keys (id TEXT PRIMARY KEY, hash TEXT NOT NULL UNIQUE, user_id TEXT NOT NULL, org_id TEXT NOT NULL, sandbox_id TEXT, created_at INTEGER NOT NULL, revoked INTEGER NOT NULL DEFAULT 0, data TEXT NOT NULL);
CREATE INDEX api_keys_user ON api_keys(user_id);
CREATE TABLE sandboxes (id TEXT PRIMARY KEY, org_id TEXT NOT NULL, created_by TEXT NOT NULL, name TEXT NOT NULL, state TEXT NOT NULL, subdomain TEXT NOT NULL UNIQUE, created_at INTEGER NOT NULL, deleted INTEGER NOT NULL DEFAULT 0, api_key_id TEXT, data TEXT NOT NULL);
CREATE INDEX sandboxes_org ON sandboxes(org_id, deleted, created_at);
CREATE TABLE snapshots (id TEXT PRIMARY KEY, sandbox_id TEXT NOT NULL, kind TEXT NOT NULL, created_at INTEGER NOT NULL, data TEXT NOT NULL);
CREATE INDEX snapshots_sandbox ON snapshots(sandbox_id, created_at);
CREATE TABLE saved_snapshots (id TEXT PRIMARY KEY, org_id TEXT NOT NULL, name TEXT NOT NULL, created_at INTEGER NOT NULL, data TEXT NOT NULL, UNIQUE(org_id, name));
CREATE TABLE shares (id TEXT PRIMARY KEY, saved_id TEXT NOT NULL, code_hash TEXT NOT NULL UNIQUE, created_at INTEGER NOT NULL, data TEXT NOT NULL);
CREATE INDEX shares_saved ON shares(saved_id);
CREATE TABLE environments (id TEXT PRIMARY KEY, org_id TEXT NOT NULL, name TEXT NOT NULL, created_at INTEGER NOT NULL, data TEXT NOT NULL, UNIQUE(org_id, name));
CREATE TABLE env_versions (id TEXT PRIMARY KEY, env_id TEXT NOT NULL, number INTEGER NOT NULL, created_at INTEGER NOT NULL, data TEXT NOT NULL, UNIQUE(env_id, number));
CREATE TABLE events (sandbox_id TEXT NOT NULL, seq INTEGER NOT NULL, type TEXT NOT NULL, ts INTEGER NOT NULL, prompt_id TEXT, conversation_id TEXT, data TEXT NOT NULL, PRIMARY KEY(sandbox_id, seq));
CREATE TABLE commands (id TEXT PRIMARY KEY, sandbox_id TEXT NOT NULL, mode TEXT NOT NULL, started_at INTEGER NOT NULL, data TEXT NOT NULL);
CREATE INDEX commands_sandbox ON commands(sandbox_id, started_at);
CREATE TABLE usage (id INTEGER PRIMARY KEY AUTOINCREMENT, sandbox_id TEXT NOT NULL, org_id TEXT NOT NULL, type TEXT NOT NULL, price REAL NOT NULL, start_at INTEGER NOT NULL, end_at INTEGER);
CREATE INDEX usage_org ON usage(org_id, start_at);
CREATE INDEX usage_sandbox ON usage(sandbox_id, start_at);
CREATE TABLE starts (org_id TEXT NOT NULL, at INTEGER NOT NULL);
CREATE INDEX starts_org ON starts(org_id, at);
CREATE TABLE idempotency (org_id TEXT NOT NULL, key TEXT NOT NULL, fingerprint TEXT NOT NULL, created_at INTEGER NOT NULL, status INTEGER NOT NULL, body BLOB, PRIMARY KEY(org_id, key));
CREATE TABLE webhooks (id TEXT PRIMARY KEY, org_id TEXT NOT NULL, created_at INTEGER NOT NULL, data TEXT NOT NULL);
CREATE TABLE deliveries (id TEXT PRIMARY KEY, webhook_id TEXT NOT NULL, status TEXT NOT NULL, next_at INTEGER NOT NULL, created_at INTEGER NOT NULL, data TEXT NOT NULL);
CREATE INDEX deliveries_due ON deliveries(status, next_at);
CREATE TABLE telemetry (org_id TEXT PRIMARY KEY, data TEXT NOT NULL);
CREATE TABLE deletions (id TEXT PRIMARY KEY, target_id TEXT NOT NULL, status TEXT NOT NULL, requested_at INTEGER NOT NULL, data TEXT NOT NULL);
CREATE INDEX deletions_status ON deletions(status);
CREATE TABLE agent_auth (id TEXT PRIMARY KEY, claim_code TEXT NOT NULL UNIQUE, poll_hash TEXT NOT NULL UNIQUE, expires_at INTEGER NOT NULL, data TEXT NOT NULL);
CREATE TABLE kv (ns TEXT NOT NULL, key TEXT NOT NULL, value BLOB NOT NULL, updated_at INTEGER NOT NULL, PRIMARY KEY(ns, key));
`,
}

func (s *Store) migrate(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_version (version INTEGER NOT NULL)`); err != nil {
		return err
	}
	var v int
	err := s.db.QueryRowContext(ctx, `SELECT version FROM schema_version`).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		if _, err := s.db.ExecContext(ctx, `INSERT INTO schema_version(version) VALUES (0)`); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	for i := v; i < len(migrations); i++ {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, migrations[i]); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %d: %w", i+1, err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE schema_version SET version = ?`, i+1); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// ---------- helpers ----------

func ms(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

func fromMS(v int64) time.Time {
	if v == 0 {
		return time.Time{}
	}
	return time.UnixMilli(v).UTC()
}

func enc(v any) (string, error) {
	b, err := json.Marshal(v)
	return string(b), err
}

func getDoc(ctx context.Context, q queryer, v any, query string, args ...any) error {
	var data string
	err := q.QueryRowContext(ctx, query, args...).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(data), v)
}

func listDocs[T any](ctx context.Context, q queryer, query string, args ...any) ([]T, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		var v T
		if err := json.Unmarshal([]byte(data), &v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func isUnique(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

func affected(res sql.Result, err error) error {
	if err != nil {
		if isUnique(err) {
			return ErrConflict
		}
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func wrapUnique(err error) error {
	if isUnique(err) {
		return ErrConflict
	}
	return err
}

// Cursor is an opaque position for keyset pagination over (created_at, id) descending.
type Cursor struct {
	At int64
	ID string
}

func (c Cursor) String() string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(c.At, 10) + "|" + c.ID))
}

func ParseCursor(s string) (Cursor, error) {
	if s == "" {
		return Cursor{}, nil
	}
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return Cursor{}, fmt.Errorf("invalid cursor")
	}
	a, id, ok := strings.Cut(string(b), "|")
	n, err := strconv.ParseInt(a, 10, 64)
	if !ok || err != nil {
		return Cursor{}, fmt.Errorf("invalid cursor")
	}
	return Cursor{At: n, ID: id}, nil
}

// KV stores opaque (typically encrypted) values by namespace and key.
func (s *Store) KVPut(ctx context.Context, ns, key string, value []byte) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO kv(ns,key,value,updated_at) VALUES(?,?,?,?)
		ON CONFLICT(ns,key) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at`, ns, key, value, ms(time.Now()))
	return err
}

func (s *Store) KVGet(ctx context.Context, ns, key string) ([]byte, error) {
	var v []byte
	err := s.db.QueryRowContext(ctx, `SELECT value FROM kv WHERE ns=? AND key=?`, ns, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return v, err
}

func (s *Store) KVDelete(ctx context.Context, ns, key string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM kv WHERE ns=? AND key=?`, ns, key)
	return err
}

// KVList returns keys (and values) in a namespace with the given key prefix.
func (s *Store) KVList(ctx context.Context, ns, prefix string) (map[string][]byte, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT key, value FROM kv WHERE ns=? AND key LIKE ? ESCAPE '\'`, ns, likePrefix(prefix))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]byte{}
	for rows.Next() {
		var k string
		var v []byte
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, rows.Err()
}

func likePrefix(p string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(p) + "%"
}
