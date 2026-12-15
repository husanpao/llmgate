package sqlite

import (
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/husanpao/llmgate/internal/store"
)

const credentialColumns = `id, name, protocol, base_url, api_key_enc, headers, provider, options,
	enabled, created_at, updated_at`

func scanCredential(row interface{ Scan(...any) error }) (store.Credential, error) {
	var (
		c        store.Credential
		apiKey   sql.NullString
		headers  string
		provider sql.NullString
		options  string
		enabled  int
	)
	if err := row.Scan(&c.ID, &c.Name, &c.Protocol, &c.BaseURL, &apiKey, &headers, &provider,
		&options, &enabled, &c.CreatedAt, &c.UpdatedAt); err != nil {
		return store.Credential{}, err
	}
	if apiKey.Valid {
		v := apiKey.String
		c.APIKeyEnc = &v
	}
	if provider.Valid {
		v := provider.String
		c.Provider = &v
	}
	c.Headers = decodeHeaderPairs(headers)
	c.Options = map[string]any{}
	if err := json.Unmarshal([]byte(options), &c.Options); err != nil {
		return store.Credential{}, err
	}
	if c.Options == nil {
		c.Options = map[string]any{}
	}
	c.Enabled = enabled != 0
	return c, nil
}

func decodeHeaderPairs(raw string) [][2]string {
	out := [][2]string{}
	var pairs [][]string
	if raw == "" || json.Unmarshal([]byte(raw), &pairs) != nil {
		return out
	}
	for _, pair := range pairs {
		if len(pair) == 2 {
			out = append(out, [2]string{pair[0], pair[1]})
		}
	}
	return out
}

func credentialArgs(c store.Credential) ([]any, error) {
	headers, err := json.Marshal(c.Headers)
	if err != nil {
		return nil, err
	}
	options := c.Options
	if options == nil {
		options = map[string]any{}
	}
	optionsJSON, err := json.Marshal(options)
	if err != nil {
		return nil, err
	}
	return []any{
		c.ID, c.Name, c.Protocol, c.BaseURL, nullableString(c.APIKeyEnc), string(headers),
		nullableString(c.Provider), string(optionsJSON), boolInt(c.Enabled), c.CreatedAt, c.UpdatedAt,
	}, nil
}

// CreateCredential inserts an upstream credential.
func (d *DB) CreateCredential(c store.Credential) error {
	args, err := credentialArgs(c)
	if err != nil {
		return err
	}
	_, err = d.sql.Exec(`INSERT INTO credential (`+credentialColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, args...)
	if isUniqueViolation(err) {
		return ErrExists
	}
	return err
}

// UpdateCredential rewrites the mutable fields of a credential.
func (d *DB) UpdateCredential(c store.Credential) error {
	args, err := credentialArgs(c)
	if err != nil {
		return err
	}
	res, err := d.sql.Exec(`UPDATE credential SET name = ?, protocol = ?, base_url = ?, api_key_enc = ?,
		headers = ?, provider = ?, options = ?, enabled = ?, updated_at = ? WHERE id = ?`,
		args[1], args[2], args[3], args[4], args[5], args[6], args[7], args[8], args[10], args[0])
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

// DeleteCredential removes a credential.
func (d *DB) DeleteCredential(id string) error {
	_, err := d.sql.Exec(`DELETE FROM credential WHERE id = ?`, id)
	return err
}

// CredentialByID loads one credential.
func (d *DB) CredentialByID(id string) (store.Credential, error) {
	c, err := scanCredential(d.sql.QueryRow(`SELECT `+credentialColumns+` FROM credential WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return store.Credential{}, ErrNotFound
	}
	return c, err
}

// ListCredentials returns every credential ordered by creation time.
func (d *DB) ListCredentials() ([]store.Credential, error) {
	rows, err := d.sql.Query(`SELECT ` + credentialColumns + ` FROM credential ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.Credential
	for rows.Next() {
		c, err := scanCredential(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
