package sqlite

import (
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/husanpao/llmgate/internal/store"
)

const keyColumns = `id, hash, prefix, name, user_id, allowed_routes, max_tokens,
	enabled, expires_at, tags, options, created_at`

func scanKey(row interface{ Scan(...any) error }) (store.APIKey, error) {
	var (
		k         store.APIKey
		userID    sql.NullString
		allowed   string
		maxTokens sql.NullInt64
		enabled   int
		expires   sql.NullInt64
		tags      string
		options   string
	)
	if err := row.Scan(&k.ID, &k.Hash, &k.Prefix, &k.Name, &userID, &allowed,
		&maxTokens, &enabled, &expires, &tags, &options, &k.CreatedAt); err != nil {
		return store.APIKey{}, err
	}
	if userID.Valid {
		v := userID.String
		k.UserID = &v
	}
	if maxTokens.Valid {
		v := maxTokens.Int64
		k.MaxTokens = &v
	}
	if expires.Valid {
		v := expires.Int64
		k.ExpiresAt = &v
	}
	k.Enabled = enabled != 0
	if allowed == `"all"` {
		k.AllRoutes = true
	} else if err := json.Unmarshal([]byte(allowed), &k.AllowedRoutes); err != nil {
		return store.APIKey{}, err
	}
	if err := json.Unmarshal([]byte(tags), &k.Tags); err != nil {
		return store.APIKey{}, err
	}
	if k.Tags == nil {
		k.Tags = []string{}
	}
	if err := json.Unmarshal([]byte(options), &k.Options); err != nil {
		return store.APIKey{}, err
	}
	if k.Options == nil {
		k.Options = map[string]any{}
	}
	return k, nil
}

func keyAllowedJSON(k store.APIKey) (string, error) {
	if k.AllRoutes {
		return `"all"`, nil
	}
	routes := k.AllowedRoutes
	if routes == nil {
		routes = []string{}
	}
	b, err := json.Marshal(routes)
	return string(b), err
}

func keyTagsJSON(k store.APIKey) (string, error) {
	tags := k.Tags
	if tags == nil {
		tags = []string{}
	}
	b, err := json.Marshal(tags)
	return string(b), err
}

func keyOptionsJSON(k store.APIKey) (string, error) {
	opts := k.Options
	if opts == nil {
		opts = map[string]any{}
	}
	b, err := json.Marshal(opts)
	return string(b), err
}

// CreateAPIKey inserts a gateway key.
func (d *DB) CreateAPIKey(k store.APIKey) error {
	allowed, err := keyAllowedJSON(k)
	if err != nil {
		return err
	}
	tags, err := keyTagsJSON(k)
	if err != nil {
		return err
	}
	options, err := keyOptionsJSON(k)
	if err != nil {
		return err
	}
	_, err = d.sql.Exec(
		`INSERT INTO api_key (`+keyColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		k.ID, k.Hash, k.Prefix, k.Name, nullableString(k.UserID), allowed,
		nullableInt(k.MaxTokens), boolInt(k.Enabled), nullableInt(k.ExpiresAt),
		tags, options, k.CreatedAt)
	if isUniqueViolation(err) {
		return ErrExists
	}
	return err
}

// UpdateAPIKey rewrites a gateway key.
func (d *DB) UpdateAPIKey(k store.APIKey) error {
	allowed, err := keyAllowedJSON(k)
	if err != nil {
		return err
	}
	tags, err := keyTagsJSON(k)
	if err != nil {
		return err
	}
	options, err := keyOptionsJSON(k)
	if err != nil {
		return err
	}
	res, err := d.sql.Exec(
		`UPDATE api_key SET name = ?, user_id = ?, allowed_routes = ?, max_tokens = ?,
		   enabled = ?, expires_at = ?, tags = ?, options = ? WHERE id = ?`,
		k.Name, nullableString(k.UserID), allowed, nullableInt(k.MaxTokens),
		boolInt(k.Enabled), nullableInt(k.ExpiresAt), tags, options, k.ID)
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

// DeleteAPIKey removes a key.
func (d *DB) DeleteAPIKey(id string) error {
	_, err := d.sql.Exec(`DELETE FROM api_key WHERE id = ?`, id)
	return err
}

// APIKeyByID loads a key.
func (d *DB) APIKeyByID(id string) (store.APIKey, error) {
	k, err := scanKey(d.sql.QueryRow(`SELECT `+keyColumns+` FROM api_key WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return store.APIKey{}, ErrNotFound
	}
	return k, err
}

// APIKeyByHash loads a key by its token hash.
func (d *DB) APIKeyByHash(hash string) (store.APIKey, error) {
	k, err := scanKey(d.sql.QueryRow(`SELECT `+keyColumns+` FROM api_key WHERE hash = ?`, hash))
	if errors.Is(err, sql.ErrNoRows) {
		return store.APIKey{}, ErrNotFound
	}
	return k, err
}

// ListAPIKeys returns every key ordered by creation time.
func (d *DB) ListAPIKeys() ([]store.APIKey, error) {
	return d.listKeys(`SELECT ` + keyColumns + ` FROM api_key ORDER BY created_at, id`)
}

// ListAPIKeysByUser returns the keys of one user.
func (d *DB) ListAPIKeysByUser(userID string) ([]store.APIKey, error) {
	return d.listKeys(`SELECT `+keyColumns+` FROM api_key WHERE user_id = ? ORDER BY created_at, id`, userID)
}

func (d *DB) listKeys(query string, args ...any) ([]store.APIKey, error) {
	rows, err := d.sql.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.APIKey
	for rows.Next() {
		k, err := scanKey(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

func nullableString(v *string) any {
	if v == nil {
		return nil
	}
	return *v
}

func nullableInt(v *int64) any {
	if v == nil {
		return nil
	}
	return *v
}
