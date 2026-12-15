package sqlite

import (
	"database/sql"
	"encoding/json"
	"errors"
	"sort"

	"github.com/husanpao/llmgate/internal/route"
)

// RouteRow is one route as stored: the JSON columns keep the same shape as the
// exported configuration.
type RouteRow struct {
	Name      string
	Targets   string
	Fallbacks string
	Access    string
	Options   string
	Enabled   bool
	CreatedAt int64
	UpdatedAt int64
}

const routeColumns = `name, targets, fallbacks, access, options, enabled, created_at, updated_at`

func scanRouteRow(row interface{ Scan(...any) error }) (RouteRow, error) {
	var r RouteRow
	var enabled int
	if err := row.Scan(&r.Name, &r.Targets, &r.Fallbacks, &r.Access, &r.Options,
		&enabled, &r.CreatedAt, &r.UpdatedAt); err != nil {
		return RouteRow{}, err
	}
	r.Enabled = enabled != 0
	return r, nil
}

// RouteRow loads one route by name.
func (d *DB) RouteRow(name string) (RouteRow, error) {
	r, err := scanRouteRow(d.sql.QueryRow(`SELECT `+routeColumns+` FROM route WHERE name = ?`, name))
	if errors.Is(err, sql.ErrNoRows) {
		return RouteRow{}, ErrNotFound
	}
	return r, err
}

// RouteRows returns every route ordered by name (lg_routes:list/0).
func (d *DB) RouteRows() ([]RouteRow, error) {
	rows, err := d.sql.Query(`SELECT ` + routeColumns + ` FROM route ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RouteRow
	for rows.Next() {
		r, err := scanRouteRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// RouteAliases returns the sorted aliases pointing at one route.
func (d *DB) RouteAliases(name string) ([]string, error) {
	rows, err := d.sql.Query(`SELECT alias FROM route_alias WHERE route = ? ORDER BY alias`, name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var alias string
		if err := rows.Scan(&alias); err != nil {
			return nil, err
		}
		out = append(out, alias)
	}
	return out, rows.Err()
}

// RouteAliasOwners groups every alias by route.
func (d *DB) RouteAliasOwners() (map[string][]string, error) {
	rows, err := d.sql.Query(`SELECT alias, route FROM route_alias ORDER BY alias`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var alias, owner string
		if err := rows.Scan(&alias, &owner); err != nil {
			return nil, err
		}
		out[owner] = append(out[owner], alias)
	}
	return out, rows.Err()
}

// RouteByAlias resolves an alias to its route.
func (d *DB) RouteByAlias(alias string) (string, bool, error) {
	return aliasOwner(d.sql.QueryRow(`SELECT route FROM route_alias WHERE alias = ?`, alias))
}

// RoutesUsingCredential lists the routes whose targets reference a credential,
// sorted by route name (lg_credentials:delete/1 in-use check).
func (d *DB) RoutesUsingCredential(id string) ([]string, error) {
	rows, err := d.sql.Query(`SELECT name, targets FROM route`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name, targets string
		if err := rows.Scan(&name, &targets); err != nil {
			return nil, err
		}
		var list []map[string]any
		if json.Unmarshal([]byte(targets), &list) != nil {
			continue
		}
		for _, t := range list {
			if c, ok := t["credential"].(string); ok && c == id {
				out = append(out, name)
				break
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Strings(out)
	return out, nil
}

// WithTx runs fn inside one transaction, rolling back on error.
func (d *DB) WithTx(fn func(*sql.Tx) error) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// PutRoute inserts or rewrites a route row.
func PutRoute(tx *sql.Tx, r RouteRow) error {
	_, err := tx.Exec(`INSERT INTO route
		(name, targets, fallbacks, access, options, enabled, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(name) DO UPDATE SET targets = excluded.targets, fallbacks = excluded.fallbacks,
		  access = excluded.access, options = excluded.options, enabled = excluded.enabled,
		  created_at = excluded.created_at, updated_at = excluded.updated_at`,
		r.Name, r.Targets, r.Fallbacks, r.Access, r.Options, r.Enabled, r.CreatedAt, r.UpdatedAt)
	return err
}

// SyncAliases makes the alias table match aliases exactly (lg_routes:set_aliases).
func SyncAliases(tx *sql.Tx, name string, aliases []string) error {
	keep := make(map[string]bool, len(aliases))
	for _, alias := range aliases {
		keep[alias] = true
	}
	rows, err := tx.Query(`SELECT alias FROM route_alias WHERE route = ?`, name)
	if err != nil {
		return err
	}
	var remove []string
	for rows.Next() {
		var alias string
		if err := rows.Scan(&alias); err != nil {
			rows.Close()
			return err
		}
		if !keep[alias] {
			remove = append(remove, alias)
		}
	}
	rows.Close()
	for _, alias := range remove {
		if _, err := tx.Exec(`DELETE FROM route_alias WHERE alias = ?`, alias); err != nil {
			return err
		}
	}
	for _, alias := range aliases {
		if _, err := tx.Exec(`INSERT INTO route_alias (alias, route) VALUES (?, ?)
			ON CONFLICT(alias) DO UPDATE SET route = excluded.route`, alias, name); err != nil {
			return err
		}
	}
	return nil
}

// DeleteRouteRow removes a route and its aliases.
func DeleteRouteRow(tx *sql.Tx, name string) error {
	if _, err := tx.Exec(`DELETE FROM route_alias WHERE route = ?`, name); err != nil {
		return err
	}
	_, err := tx.Exec(`DELETE FROM route WHERE name = ?`, name)
	return err
}

// CheckRouteGraph rejects cycles and too-deep nesting across the stored routes.
func CheckRouteGraph(tx *sql.Tx) error {
	rows, err := tx.Query(`SELECT name, targets FROM route`)
	if err != nil {
		return err
	}
	defer rows.Close()
	edges := map[string][]string{}
	for rows.Next() {
		var name, targets string
		if err := rows.Scan(&name, &targets); err != nil {
			return err
		}
		var list []map[string]any
		if json.Unmarshal([]byte(targets), &list) != nil {
			continue
		}
		children := make([]string, 0, len(list))
		for _, t := range list {
			if r, ok := t["route"].(string); ok && r != "" {
				children = append(children, r)
			}
		}
		edges[name] = children
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return route.CheckGraph(edges)
}

func aliasOwner(row *sql.Row) (string, bool, error) {
	var owner string
	err := row.Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return owner, true, nil
}

// TxQuery adapts a transaction to route.Query so reference checks see the
// writes of the same transaction.
type TxQuery struct{ Tx *sql.Tx }

// NewTxQuery wraps a transaction.
func NewTxQuery(tx *sql.Tx) *TxQuery { return &TxQuery{Tx: tx} }

// RouteExists reports whether a route with this name exists.
func (q *TxQuery) RouteExists(name string) (bool, error) {
	var one int
	err := q.Tx.QueryRow(`SELECT 1 FROM route WHERE name = ?`, name).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// RouteEnabled reports whether the route exists and is enabled.
func (q *TxQuery) RouteEnabled(name string) (bool, error) {
	var enabled bool
	err := q.Tx.QueryRow(`SELECT enabled FROM route WHERE name = ?`, name).Scan(&enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return enabled, err
}

// CredentialExists reports whether the credential exists.
func (q *TxQuery) CredentialExists(id string) (bool, error) {
	var one int
	err := q.Tx.QueryRow(`SELECT 1 FROM credential WHERE id = ?`, id).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// AliasOwner resolves an alias inside the transaction.
func (q *TxQuery) AliasOwner(alias string) (string, bool, error) {
	return aliasOwner(q.Tx.QueryRow(`SELECT route FROM route_alias WHERE alias = ?`, alias))
}
