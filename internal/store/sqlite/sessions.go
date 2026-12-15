package sqlite

import (
	"database/sql"
	"errors"

	"github.com/husanpao/llmgate/internal/store"
)

// CreateSession stores a login session.
func (d *DB) CreateSession(s store.Session) error {
	_, err := d.sql.Exec(
		`INSERT INTO session (hash, user_id, expires_at) VALUES (?, ?, ?)`,
		s.Hash, s.UserID, s.ExpiresAt)
	return err
}

// SessionByHash loads a session.
func (d *DB) SessionByHash(hash string) (store.Session, error) {
	var s store.Session
	err := d.sql.QueryRow(
		`SELECT hash, user_id, expires_at FROM session WHERE hash = ?`, hash).
		Scan(&s.Hash, &s.UserID, &s.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return store.Session{}, ErrNotFound
	}
	return s, err
}

// DeleteSession removes one session.
func (d *DB) DeleteSession(hash string) error {
	_, err := d.sql.Exec(`DELETE FROM session WHERE hash = ?`, hash)
	return err
}

// DeleteSessionsForUser removes every session of a user.
func (d *DB) DeleteSessionsForUser(userID string) error {
	_, err := d.sql.Exec(`DELETE FROM session WHERE user_id = ?`, userID)
	return err
}

// DeleteExpiredSessions removes sessions whose expiry is at or before now and
// returns how many were deleted.
func (d *DB) DeleteExpiredSessions(now int64) (int64, error) {
	res, err := d.sql.Exec(`DELETE FROM session WHERE expires_at <= ?`, now)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
