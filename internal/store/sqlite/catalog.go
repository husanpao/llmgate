package sqlite

import (
	"database/sql"
	"errors"
)

// CatalogProvider returns the SDK package and API base URL of a models.dev
// provider, used by POST /api/credentials/from-provider.
// CatalogProvider returns one provider's display name, npm package and API base
// URL. ok is false when the id is not in the catalog.
func (d *DB) CatalogProvider(providerID string) (name, npm, api string, ok bool, err error) {
	var (
		nameCol, npmCol, apiCol sql.NullString
	)
	err = d.sql.QueryRow(`SELECT name, npm, api FROM catalog_provider WHERE id = ?`, providerID).
		Scan(&nameCol, &npmCol, &apiCol)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", "", false, nil
	}
	if err != nil {
		return "", "", "", false, err
	}
	return nameCol.String, npmCol.String, apiCol.String, true, nil
}
