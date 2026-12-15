package sqlite

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// Setting returns the runtime value of a configuration key. The statement is
// prepared once so configuration reads never re-parse SQL.
func (d *DB) Setting(key string) (json.RawMessage, bool, error) {
	var raw string
	err := d.getSetting.QueryRow(key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return json.RawMessage(raw), true, nil
}

// SetSetting stores (or replaces) a runtime value.
func (d *DB) SetSetting(key string, value json.RawMessage) error {
	_, err := d.setSetting.Exec(key, string(value), time.Now().UnixMilli())
	return err
}

// DeleteSetting removes a runtime value.
func (d *DB) DeleteSetting(key string) error {
	_, err := d.delSetting.Exec(key)
	return err
}

// AllSettings returns every runtime value.
func (d *DB) AllSettings() (map[string]json.RawMessage, error) {
	rows, err := d.sql.Query("SELECT key, value FROM setting")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]json.RawMessage{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		out[k] = json.RawMessage(v)
	}
	return out, rows.Err()
}
