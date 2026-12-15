// Package sqlite is the default storage backend: a single SQLite file holding
// configuration and runtime data. It replaces Mnesia + Bitcask from the Erlang
// implementation.
package sqlite

import (
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// ErrNotFound is returned when a row does not exist.
var ErrNotFound = errors.New("not_found")

// ErrExists is returned when a unique constraint would be violated.
var ErrExists = errors.New("already_exists")

//go:embed migrations/*.sql
var migrationFS embed.FS

// DB wraps the SQLite connection.
type DB struct {
	sql  *sql.DB
	path string

	getSetting *sql.Stmt
	setSetting *sql.Stmt
	delSetting *sql.Stmt
}

// Open opens (creating it if needed) the database file and applies pending
// migrations.
//
// WAL keeps readers concurrent with the single writer; busy_timeout absorbs
// writer contention instead of failing requests. The pool is sized for reads,
// writes are single statements (atomic, no long transactions).
func Open(path string) (*DB, error) {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("create data dir: %w", err)
		}
	}
	dsn := "file:" + path +
		"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)" +
		"&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)" +
		"&_txlock=immediate"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(maxPoolConns)
	db.SetMaxIdleConns(maxPoolConns)
	db.SetConnMaxIdleTime(5 * time.Minute)
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := migrate(db, filepath.Dir(path)); err != nil {
		_ = db.Close()
		return nil, err
	}
	d := &DB{sql: db, path: path}
	if err := d.prepare(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return d, nil
}

// maxPoolConns bounds concurrent readers. SQLite serialises writers itself, so a
// larger pool only helps read-heavy console queries.
const maxPoolConns = 8

func (d *DB) prepare() error {
	var err error
	if d.getSetting, err = d.sql.Prepare(`SELECT value FROM setting WHERE key = ?`); err != nil {
		return err
	}
	if d.setSetting, err = d.sql.Prepare(
		`INSERT INTO setting (key, value, updated_at) VALUES (?, ?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`); err != nil {
		return err
	}
	if d.delSetting, err = d.sql.Prepare(`DELETE FROM setting WHERE key = ?`); err != nil {
		return err
	}
	return nil
}

// Close releases the file handle.
func (d *DB) Close() error {
	for _, stmt := range []*sql.Stmt{d.getSetting, d.setSetting, d.delSetting} {
		if stmt != nil {
			_ = stmt.Close()
		}
	}
	return d.sql.Close()
}

// Path returns the database file path.
func (d *DB) Path() string { return d.path }

// Ping reports whether the database is reachable.
func (d *DB) Ping() error { return d.sql.Ping() }

// SQLDB exposes the underlying handle for packages of the same module (runtime
// tables added in later milestones).
func (d *DB) SQLDB() *sql.DB { return d.sql }

func isUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "UNIQUE constraint failed") ||
		strings.Contains(msg, "constraint failed: UNIQUE")
}
