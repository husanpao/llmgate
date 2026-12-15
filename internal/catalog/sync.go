package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"
	"sort"
	"time"
)

const (
	// maxRemoveRatio is the share of existing L0 models a fetched sync may drop.
	maxRemoveRatio = 0.3
	// checkInterval is how often a disabled schedule re-reads its config.
	checkInterval = 60 * time.Second
	// statusKey is the meta row holding the last sync result.
	statusKey = "catalog_sync"
)

// ErrNotCatalog is returned when the body is not a models.dev api.json.
var ErrNotCatalog = errors.New(
	"not a models.dev api.json: every top-level value must be a provider with a models object")

// ErrEmptyCatalog is returned when the body carries no provider.
var ErrEmptyCatalog = errors.New("empty_catalog")

// TooManyRemovalsError aborts a fetched sync that would drop too much of the
// existing catalog, usually because upstream returned a truncated response.
type TooManyRemovalsError struct {
	RemovedModels  int
	ExistingModels int
	NewModels      int
}

func (e *TooManyRemovalsError) Error() string {
	return fmt.Sprintf("too_many_removals: removed_models=%d existing_models=%d new_models=%d",
		e.RemovedModels, e.ExistingModels, e.NewModels)
}

// Sync fetches catalog_url and replaces L0.
func (s *Service) Sync(ctx context.Context) (map[string]any, error) {
	url := s.cfg.Str("catalog_url")
	return s.run(ctx, url, maxRemoveRatio, func() ([]byte, error) {
		return s.fetch(ctx, url)
	})
}

// Import replaces L0 with an already fetched models.dev body; mass removal is
// allowed because the intent is explicit.
func (s *Service) Import(ctx context.Context, body []byte) (map[string]any, error) {
	if ms := s.cfg.Int("catalog_import_timeout_ms"); ms > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(ms)*time.Millisecond)
		defer cancel()
	}
	return s.run(ctx, "import", 1.0, func() ([]byte, error) {
		return body, nil
	})
}

// Start syncs every catalog_sync_interval_ms until ctx is cancelled. A zero
// interval re-reads the config once a minute, so enabling it later takes effect
// without a restart.
func (s *Service) Start(ctx context.Context) {
	for {
		interval := time.Duration(s.cfg.Int("catalog_sync_interval_ms")) * time.Millisecond
		enabled := interval > 0
		if !enabled {
			interval = checkInterval
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		if !enabled {
			continue
		}
		if _, err := s.Sync(ctx); err != nil && !errors.Is(err, ErrBusy) {
			s.log.Error("catalog sync failed", "error", err)
		}
	}
}

// ---------------------------------------------------------------------------
// run
// ---------------------------------------------------------------------------

func (s *Service) run(ctx context.Context, source string, maxRemove float64, fetch func() ([]byte, error)) (map[string]any, error) {
	if !s.mu.TryLock() {
		return nil, ErrBusy
	}
	defer s.mu.Unlock()

	start := nowMS()
	s.markRunning(source, start)

	body, err := fetch()
	var stats map[string]any
	if err == nil {
		stats, err = s.apply(ctx, body, maxRemove)
	}

	if err != nil {
		failed := s.previousStatus()
		failed["status"] = "error"
		failed["error"] = err.Error()
		s.saveStatus(failed, source, start)
		s.log.Error("catalog sync failed", "source", source, "error", err)
		return nil, err
	}

	stats["status"] = "ok"
	s.saveStatus(stats, source, start)
	s.log.Info("catalog synced", "source", source,
		"providers", stats["providers"], "models", stats["models"])
	return stats, nil
}

// markRunning records the in-flight sync while keeping the previous statistics.
func (s *Service) markRunning(source string, at int64) {
	prev := s.previousStatus()
	prev["status"] = "running"
	prev["source"] = source
	prev["at"] = at
	prev["duration_ms"] = int64(0)
	if err := s.writeStatus(prev); err != nil {
		s.log.Warn("catalog status write failed", "error", err)
	}
}

// previousStatus is the stored status without the outcome of the previous run.
func (s *Service) previousStatus() map[string]any {
	st, ok := s.storedStatus()
	if !ok {
		return map[string]any{}
	}
	delete(st, "running")
	delete(st, "error")
	return st
}

func (s *Service) saveStatus(state map[string]any, source string, start int64) {
	out := make(map[string]any, len(state)+3)
	for k, v := range state {
		out[k] = v
	}
	out["at"] = start
	out["source"] = source
	out["duration_ms"] = nowMS() - start
	if err := s.writeStatus(out); err != nil {
		s.log.Warn("catalog status write failed", "error", err)
	}
	s.cbMu.RLock()
	cb := s.onSync
	s.cbMu.RUnlock()
	if cb != nil {
		cb(out)
	}
}

func (s *Service) storedStatus() (map[string]any, bool) {
	var raw string
	err := s.db.SQLDB().QueryRow(`SELECT value FROM meta WHERE key = ?`, statusKey).Scan(&raw)
	if err != nil {
		return nil, false
	}
	var out map[string]any
	if json.Unmarshal([]byte(raw), &out) != nil || out == nil {
		return nil, false
	}
	return out, true
}

func (s *Service) writeStatus(v map[string]any) error {
	body, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = s.db.SQLDB().Exec(`INSERT INTO meta (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, statusKey, string(body))
	return err
}

// clearStaleRunning marks a sync interrupted by a restart as failed.
func (s *Service) clearStaleRunning() {
	st, ok := s.storedStatus()
	if !ok || st["status"] != "running" {
		return
	}
	st["status"] = "error"
	st["error"] = "interrupted"
	if err := s.writeStatus(st); err != nil {
		s.log.Warn("catalog status write failed", "error", err)
	}
}

// ---------------------------------------------------------------------------
// fetch
// ---------------------------------------------------------------------------

func (s *Service) fetch(ctx context.Context, url string) ([]byte, error) {
	client := &http.Client{Timeout: time.Duration(s.cfg.Int("catalog_fetch_timeout_ms")) * time.Millisecond}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if ua := s.cfg.Str("user_agent"); ua != "" {
		req.Header.Set("User-Agent", ua)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("http_status: %d", resp.StatusCode)
	}
	return io.ReadAll(resp.Body)
}

// ---------------------------------------------------------------------------
// apply
// ---------------------------------------------------------------------------

func (s *Service) apply(ctx context.Context, body []byte, maxRemove float64) (map[string]any, error) {
	var data map[string]any
	if err := json.Unmarshal(body, &data); err != nil {
		return nil, fmt.Errorf("bad_json: %w", err)
	}
	if data == nil {
		return nil, errors.New("not_an_object")
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("%w: 0 providers", ErrEmptyCatalog)
	}
	for id, v := range data {
		p, ok := v.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%w: provider %q is not an object", ErrNotCatalog, id)
		}
		if _, ok := p["models"].(map[string]any); !ok {
			return nil, fmt.Errorf("%w: provider %q has no models object", ErrNotCatalog, id)
		}
	}
	providers, models := normalize(data, nowMS())
	return s.replaceL0(ctx, providers, models, maxRemove)
}

// normalize flattens the api.json object into provider and model records.
func normalize(data map[string]any, now int64) ([]providerRow, []modelRow) {
	ids := make([]string, 0, len(data))
	for id := range data {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	providers := make([]providerRow, 0, len(ids))
	var models []modelRow
	for _, id := range ids {
		p, ok := data[id].(map[string]any)
		if !ok {
			continue
		}
		providers = append(providers, providerRow{
			id:       id,
			name:     text(p["name"], id),
			npm:      nullText(p["npm"]),
			api:      nullText(p["api"]),
			env:      envList(p["env"]),
			doc:      nullText(p["doc"]),
			syncedAt: now,
		})
		entries, ok := p["models"].(map[string]any)
		if !ok {
			continue
		}
		modelIDs := make([]string, 0, len(entries))
		for mid := range entries {
			modelIDs = append(modelIDs, mid)
		}
		sort.Strings(modelIDs)
		for _, mid := range modelIDs {
			info, ok := entries[mid].(map[string]any)
			if !ok {
				continue
			}
			clean := make(map[string]any, len(info))
			for k, v := range info {
				if k == "id" {
					continue
				}
				clean[k] = v
			}
			models = append(models, modelRow{key: modelKey{provider: id, id: mid}, info: clean, syncedAt: now})
		}
	}
	return providers, models
}

// replaceL0 swaps the whole L0 catalog in one transaction. Overlays are never
// touched; unchanged records keep their synced_at.
func (s *Service) replaceL0(ctx context.Context, providers []providerRow, models []modelRow, maxRemove float64) (map[string]any, error) {
	if len(providers) == 0 {
		return nil, fmt.Errorf("%w: %d models", ErrEmptyCatalog, len(models))
	}
	tx, err := s.db.SQLDB().BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	existingP, err := loadProviders(ctx, tx)
	if err != nil {
		return nil, err
	}
	existingM, err := loadModels(ctx, tx)
	if err != nil {
		return nil, err
	}

	keepP := make(map[string]bool, len(providers))
	for _, p := range providers {
		keepP[p.id] = true
	}
	keepM := make(map[modelKey]bool, len(models))
	for _, m := range models {
		keepM[m.key] = true
	}

	var staleP []string
	for id := range existingP {
		if !keepP[id] {
			staleP = append(staleP, id)
		}
	}
	sort.Strings(staleP)
	var staleM []modelKey
	for k := range existingM {
		if !keepM[k] {
			staleM = append(staleM, k)
		}
	}
	sort.Slice(staleM, func(i, j int) bool {
		if staleM[i].provider != staleM[j].provider {
			return staleM[i].provider < staleM[j].provider
		}
		return staleM[i].id < staleM[j].id
	})

	// A truncated upstream response must not wipe most of the catalog.
	if total := len(existingM); total > 0 && float64(len(staleM)) > float64(total)*maxRemove {
		return nil, &TooManyRemovalsError{
			RemovedModels:  len(staleM),
			ExistingModels: total,
			NewModels:      len(models),
		}
	}

	for _, id := range staleP {
		if _, err := tx.ExecContext(ctx, `DELETE FROM catalog_provider WHERE id = ?`, id); err != nil {
			return nil, err
		}
	}
	for _, k := range staleM {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM catalog_model WHERE provider = ? AND model_id = ?`, k.provider, k.id); err != nil {
			return nil, err
		}
	}

	changedP := 0
	for _, p := range providers {
		if old, ok := existingP[p.id]; ok && old.sameContent(p) {
			continue
		}
		changedP++
		env, err := json.Marshal(p.env)
		if err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO catalog_provider
			(id, name, npm, api, env, doc, synced_at) VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET name = excluded.name, npm = excluded.npm,
				api = excluded.api, env = excluded.env, doc = excluded.doc,
				synced_at = excluded.synced_at`,
			p.id, p.name, p.npm, p.api, string(env), p.doc, p.syncedAt); err != nil {
			return nil, err
		}
	}

	changedM := 0
	for _, m := range models {
		if old, ok := existingM[m.key]; ok && reflect.DeepEqual(old.info, m.info) {
			continue
		}
		changedM++
		body, err := json.Marshal(m.info)
		if err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO catalog_model
			(provider, model_id, info, synced_at) VALUES (?, ?, ?, ?)
			ON CONFLICT(provider, model_id) DO UPDATE SET info = excluded.info,
				synced_at = excluded.synced_at`,
			m.key.provider, m.key.id, string(body), m.syncedAt); err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return map[string]any{
		"providers":         len(providers),
		"models":            len(models),
		"changed_providers": changedP,
		"changed_models":    changedM,
		"removed_providers": len(staleP),
		"removed_models":    len(staleM),
	}, nil
}

func loadProviders(ctx context.Context, tx *sql.Tx) (map[string]providerRow, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT id, name, npm, api, env, doc, synced_at FROM catalog_provider`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]providerRow)
	for rows.Next() {
		var r providerRow
		var env string
		if err := rows.Scan(&r.id, &r.name, &r.npm, &r.api, &env, &r.doc, &r.syncedAt); err != nil {
			return nil, err
		}
		r.env = decodeEnv(env)
		out[r.id] = r
	}
	return out, rows.Err()
}

func loadModels(ctx context.Context, tx *sql.Tx) (map[modelKey]modelRow, error) {
	rows, err := tx.QueryContext(ctx, `SELECT provider, model_id, info, synced_at FROM catalog_model`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[modelKey]modelRow)
	for rows.Next() {
		var r modelRow
		var body string
		if err := rows.Scan(&r.key.provider, &r.key.id, &body, &r.syncedAt); err != nil {
			return nil, err
		}
		info, err := decodeInfo(body)
		if err != nil {
			return nil, err
		}
		r.info = info
		out[r.key] = r
	}
	return out, rows.Err()
}

// sameContent compares everything but synced_at.
func (r providerRow) sameContent(o providerRow) bool {
	return r.name == o.name && r.npm == o.npm && r.api == o.api && r.doc == o.doc &&
		slices.Equal(r.env, o.env)
}

func text(v any, def string) string {
	if s, ok := v.(string); ok {
		return s
	}
	return def
}

func nullText(v any) sql.NullString {
	if s, ok := v.(string); ok {
		return sql.NullString{String: s, Valid: true}
	}
	return sql.NullString{}
}
