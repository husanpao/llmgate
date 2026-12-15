package sqlite

import (
	"database/sql"
	"errors"

	"github.com/husanpao/llmgate/internal/store"
)

const limitColumns = `scope_type, scope_a, scope_b, rpm, tpm, max_parallel, updated_at`

func scanLimit(row interface{ Scan(...any) error }) (store.Limit, error) {
	var (
		l              store.Limit
		rpm, tpm, para sql.NullInt64
	)
	if err := row.Scan(&l.ScopeType, &l.A, &l.B, &rpm, &tpm, &para, &l.UpdatedAt); err != nil {
		return store.Limit{}, err
	}
	if rpm.Valid {
		v := rpm.Int64
		l.RPM = &v
	}
	if tpm.Valid {
		v := tpm.Int64
		l.TPM = &v
	}
	if para.Valid {
		v := para.Int64
		l.MaxParallel = &v
	}
	return l, nil
}

// ListLimits returns every stored limit (lg_limits:list_limits/0).
func (d *DB) ListLimits() ([]store.Limit, error) {
	rows, err := d.sql.Query(`SELECT ` + limitColumns + ` FROM limit_rule ORDER BY scope_type, scope_a, scope_b`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []store.Limit{}
	for rows.Next() {
		l, err := scanLimit(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// Limit loads one scope (scope_b is "" when unused).
func (d *DB) Limit(scopeType, a, b string) (store.Limit, bool, error) {
	l, err := scanLimit(d.sql.QueryRow(
		`SELECT `+limitColumns+` FROM limit_rule WHERE scope_type = ? AND scope_a = ? AND scope_b = ?`,
		scopeType, a, b))
	if errors.Is(err, sql.ErrNoRows) {
		return store.Limit{}, false, nil
	}
	if err != nil {
		return store.Limit{}, false, err
	}
	return l, true, nil
}

// SetLimit upserts one scope.
func (d *DB) SetLimit(l store.Limit) error {
	_, err := d.sql.Exec(`INSERT INTO limit_rule `+`(`+limitColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(scope_type, scope_a, scope_b) DO UPDATE SET
		  rpm = excluded.rpm, tpm = excluded.tpm, max_parallel = excluded.max_parallel,
		  updated_at = excluded.updated_at`,
		l.ScopeType, l.A, l.B, l.RPM, l.TPM, l.MaxParallel, l.UpdatedAt)
	return err
}

// DeleteLimit removes one scope.
func (d *DB) DeleteLimit(scopeType, a, b string) error {
	_, err := d.sql.Exec(
		`DELETE FROM limit_rule WHERE scope_type = ? AND scope_a = ? AND scope_b = ?`, scopeType, a, b)
	return err
}

// LimitsFor returns the key, route and key_route limits of one request.
func (d *DB) LimitsFor(keyID, route string) ([]store.Limit, error) {
	rows, err := d.sql.Query(`SELECT `+limitColumns+` FROM limit_rule
		WHERE (scope_type = 'key' AND scope_a = ?)
		   OR (scope_type = 'route' AND scope_a = ?)
		   OR (scope_type = 'key_route' AND scope_a = ? AND scope_b = ?)`,
		keyID, route, keyID, route)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.Limit
	for rows.Next() {
		l, err := scanLimit(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// PurgeKeyLimits drops every limit and budget tied to a key.
func (d *DB) PurgeKeyLimits(keyID string) error {
	return d.WithTx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`DELETE FROM budget WHERE scope_type = 'key' AND scope_a = ?`, keyID); err != nil {
			return err
		}
		_, err := tx.Exec(`DELETE FROM limit_rule
			WHERE (scope_type = 'key' AND scope_a = ?) OR (scope_type = 'key_route' AND scope_a = ?)`,
			keyID, keyID)
		return err
	})
}

// PurgeRouteLimits drops every limit tied to a route.
func (d *DB) PurgeRouteLimits(route string) error {
	_, err := d.sql.Exec(`DELETE FROM limit_rule
		WHERE (scope_type = 'route' AND scope_a = ?) OR (scope_type = 'key_route' AND scope_b = ?)`,
		route, route)
	return err
}

// PurgeUserBudget drops the user budget.
func (d *DB) PurgeUserBudget(userID string) error {
	_, err := d.sql.Exec(`DELETE FROM budget WHERE scope_type = 'user' AND scope_a = ?`, userID)
	return err
}

const budgetColumns = `scope_type, scope_a, period, max_usd, updated_at`

func scanBudget(row interface{ Scan(...any) error }) (store.Budget, error) {
	var b store.Budget
	err := row.Scan(&b.ScopeType, &b.A, &b.Period, &b.MaxUSD, &b.UpdatedAt)
	return b, err
}

// ListBudgets returns every stored budget (lg_limits:list_budgets/0).
func (d *DB) ListBudgets() ([]store.Budget, error) {
	rows, err := d.sql.Query(`SELECT ` + budgetColumns + ` FROM budget ORDER BY scope_type, scope_a`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []store.Budget{}
	for rows.Next() {
		b, err := scanBudget(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// Budget loads one scope.
func (d *DB) Budget(scopeType, a string) (store.Budget, bool, error) {
	b, err := scanBudget(d.sql.QueryRow(
		`SELECT `+budgetColumns+` FROM budget WHERE scope_type = ? AND scope_a = ?`, scopeType, a))
	if errors.Is(err, sql.ErrNoRows) {
		return store.Budget{}, false, nil
	}
	if err != nil {
		return store.Budget{}, false, err
	}
	return b, true, nil
}

// SetBudget upserts one scope.
func (d *DB) SetBudget(b store.Budget) error {
	_, err := d.sql.Exec(`INSERT INTO budget (`+budgetColumns+`)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(scope_type, scope_a) DO UPDATE SET
		  period = excluded.period, max_usd = excluded.max_usd, updated_at = excluded.updated_at`,
		b.ScopeType, b.A, b.Period, b.MaxUSD, b.UpdatedAt)
	return err
}

// DeleteBudget removes one scope.
func (d *DB) DeleteBudget(scopeType, a string) error {
	_, err := d.sql.Exec(`DELETE FROM budget WHERE scope_type = ? AND scope_a = ?`, scopeType, a)
	return err
}
