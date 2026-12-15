package sqlite

import (
	"database/sql"
	"errors"

	"github.com/husanpao/llmgate/internal/store"
)

const userColumns = "id, username, password_hash, role, enabled, created_at"

func scanUser(row interface{ Scan(...any) error }) (store.User, error) {
	var u store.User
	var enabled int
	if err := row.Scan(&u.ID, &u.Username, &u.PasswordHash, &u.Role, &enabled, &u.CreatedAt); err != nil {
		return store.User{}, err
	}
	u.Enabled = enabled != 0
	return u, nil
}

// CreateUser inserts a user, reporting ErrExists on a duplicate username.
func (d *DB) CreateUser(u store.User) error {
	_, err := d.sql.Exec(
		`INSERT INTO user (`+userColumns+`) VALUES (?, ?, ?, ?, ?, ?)`,
		u.ID, u.Username, u.PasswordHash, u.Role, boolInt(u.Enabled), u.CreatedAt)
	if isUniqueViolation(err) {
		return ErrExists
	}
	return err
}

// UpdateUser rewrites the mutable fields of a user.
func (d *DB) UpdateUser(u store.User) error {
	res, err := d.sql.Exec(
		`UPDATE user SET password_hash = ?, role = ?, enabled = ? WHERE id = ?`,
		u.PasswordHash, u.Role, boolInt(u.Enabled), u.ID)
	if err != nil {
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

// DeleteUser removes a user.
func (d *DB) DeleteUser(id string) error {
	_, err := d.sql.Exec(`DELETE FROM user WHERE id = ?`, id)
	return err
}

// UserByID loads a user.
func (d *DB) UserByID(id string) (store.User, error) {
	u, err := scanUser(d.sql.QueryRow(`SELECT `+userColumns+` FROM user WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return store.User{}, ErrNotFound
	}
	return u, err
}

// UserByUsername loads a user by its unique username.
func (d *DB) UserByUsername(username string) (store.User, error) {
	u, err := scanUser(d.sql.QueryRow(`SELECT `+userColumns+` FROM user WHERE username = ?`, username))
	if errors.Is(err, sql.ErrNoRows) {
		return store.User{}, ErrNotFound
	}
	return u, err
}

// ListUsers returns all users ordered by creation time.
func (d *DB) ListUsers() ([]store.User, error) {
	rows, err := d.sql.Query(`SELECT ` + userColumns + ` FROM user ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// CountUsers returns the number of accounts.
func (d *DB) CountUsers() (int, error) {
	var n int
	err := d.sql.QueryRow(`SELECT COUNT(*) FROM user`).Scan(&n)
	return n, err
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
