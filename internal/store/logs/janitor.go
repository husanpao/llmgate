package logs

import (
	"encoding/json"
	"sync"
	"time"
)

// janitorMu serialises cleanups; the reference runs them inside one gen_server.
var janitorMu sync.Mutex

const janitorMetaKey = "store_janitor"

// caskTables maps the reference casks to the tables that back them. The Go
// implementation keeps everything in one SQLite file, so "cask" is only a
// reporting label here.
var caskTables = []struct {
	cask  string
	table string
}{
	{"logs", "request_log"},
	{"msgs", "log_message"},
	{"idx", "request_log_tag"},
	{"usage", "usage_hour"},
	{"search", "log_search"},
	{"cache", ""},
	{"responses", ""},
	{"alerts", "alert_history"},
	{"sessions", "session_summary"},
	{"redact", "redact_value"},
}

// Status reports per-cask key counts and disk usage (lg_store:status/0).
func (w *Writer) Status() ([]map[string]any, error) {
	out := make([]map[string]any, 0, len(caskTables))
	for _, c := range caskTables {
		keys := int64(0)
		bytes := int64(0)
		if c.table != "" {
			if err := w.db.SQLDB().QueryRow(`SELECT COUNT(*) FROM ` + c.table).Scan(&keys); err != nil {
				return nil, err
			}
			bytes = w.tableBytes(c.table)
		}
		out = append(out, map[string]any{
			"cask":        c.cask,
			"keys":        keys,
			"bytes":       bytes,
			"needs_merge": false,
		})
	}
	return out, nil
}

// tableBytes uses dbstat when it is available; SQLite builds without it (or a
// table that never held a page) report zero.
func (w *Writer) tableBytes(table string) int64 {
	var n int64
	if err := w.db.SQLDB().QueryRow(`SELECT COALESCE(SUM(pgsize), 0) FROM dbstat WHERE name = ?`, table).Scan(&n); err != nil {
		return 0
	}
	return n
}

// CleanupStatus returns the last cleanup result, or nil when it never ran.
func (w *Writer) CleanupStatus() map[string]any {
	var raw string
	err := w.db.SQLDB().QueryRow(`SELECT value FROM meta WHERE key = ?`, janitorMetaKey).Scan(&raw)
	if err != nil {
		return nil
	}
	var out map[string]any
	if json.Unmarshal([]byte(raw), &out) != nil {
		return nil
	}
	return out
}

// RunCleanup deletes expired runtime data and records the result, mirroring
// lg_store_janitor:run/0.
func (w *Writer) RunCleanup(logDays, usageDays int64) (map[string]any, error) {
	janitorMu.Lock()
	defer janitorMu.Unlock()

	start := nowMS()
	stats := map[string]any{
		"logs":                 int64(0),
		"index":                int64(0),
		"usage":                int64(0),
		"responses":            int64(0),
		"sessions":             int64(0),
		"redact_values":        int64(0),
		"alerts":               int64(0),
		"cache":                int64(0),
		"redact_over_limit":    int64(0),
		"merged":               []string{},
		"migration":            nil,
		"log_retention_days":   logDays,
		"usage_retention_days": usageDays,
	}

	if err := w.Flush(); err != nil {
		return nil, err
	}

	if logDays > 0 {
		cutoff := start - logDays*dayMS
		n, idx, err := w.purgeLogs(cutoff)
		if err != nil {
			return nil, err
		}
		stats["logs"], stats["index"] = n, idx
		if n, err := w.exec(`DELETE FROM session_summary WHERE last_ts < ?`, cutoff); err != nil {
			return nil, err
		} else {
			stats["sessions"] = n
		}
		if n, err := w.exec(`DELETE FROM redact_value WHERE last_seen < ?`, cutoff); err != nil {
			return nil, err
		} else {
			stats["redact_values"] = n
		}
		if n, err := w.exec(`DELETE FROM alert_history WHERE ts < ?`, cutoff); err != nil {
			return nil, err
		} else {
			stats["alerts"] = n
		}
	}
	if usageDays > 0 {
		if n, err := w.exec(`DELETE FROM usage_hour WHERE hour < ?`, hourOf(start-usageDays*dayMS)); err != nil {
			return nil, err
		} else {
			stats["usage"] = n
		}
	}

	stats["at"] = start
	stats["duration_ms"] = nowMS() - start
	if err := w.saveCleanup(stats); err != nil {
		return nil, err
	}
	return stats, nil
}

// purgeLogs removes expired log rows and their conversations, tags and search
// documents; the returned counts match the reference's logs and index counters.
func (w *Writer) purgeLogs(cutoff int64) (int64, int64, error) {
	tx, err := w.db.SQLDB().Begin()
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = tx.Rollback() }()

	const expired = `SELECT id FROM request_log WHERE ts < ?`
	var idx int64
	if err := tx.QueryRow(`SELECT COUNT(*) FROM request_log_tag WHERE log_id IN (`+expired+`)`, cutoff).Scan(&idx); err != nil {
		return 0, 0, err
	}
	for _, stmt := range []string{
		`DELETE FROM request_log_tag WHERE log_id IN (` + expired + `)`,
		`DELETE FROM log_message WHERE log_id IN (` + expired + `)`,
		`DELETE FROM log_search WHERE log_id IN (` + expired + `)`,
	} {
		if _, err := tx.Exec(stmt, cutoff); err != nil {
			return 0, 0, err
		}
	}
	res, err := tx.Exec(`DELETE FROM request_log WHERE ts < ?`, cutoff)
	if err != nil {
		return 0, 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, err
	}
	return n, idx, nil
}

func (w *Writer) exec(query string, args ...any) (int64, error) {
	res, err := w.db.SQLDB().Exec(query, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (w *Writer) saveCleanup(stats map[string]any) error {
	body, err := json.Marshal(stats)
	if err != nil {
		return err
	}
	_, err = w.db.SQLDB().Exec(`INSERT INTO meta (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, janitorMetaKey, string(body))
	return err
}

// StartJanitor runs a cleanup every 24h until stop is closed.
func (w *Writer) StartJanitor(stop <-chan struct{}, logDays, usageDays func() int64) {
	go func() {
		ticker := time.NewTicker(24 * time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				if _, err := w.RunCleanup(logDays(), usageDays()); err != nil {
					w.log.Error("store cleanup failed", "error", err)
				}
			}
		}
	}()
}
