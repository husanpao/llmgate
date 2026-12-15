package sqlite

import (
	"database/sql"
	"errors"
)

// CatalogProvider returns the SDK package and API base URL of a models.dev
// provider, used by POST /api/credentials/from-provider.
func (d *DB) CatalogProvider(providerID string) (npm, api string, ok bool, err error) {
	var (
		npmCol, apiCol sql.NullString
	)
	err = d.sql.QueryRow(`SELECT npm, api FROM catalog_provider WHERE id = ?`, providerID).
		Scan(&npmCol, &apiCol)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	return npmCol.String, apiCol.String, true, nil
}
