// Package catalog implements the model catalog: the models.dev reference data
// (L0) merged with user overrides (L1). It mirrors lg_catalog and
// lg_catalog_sync of the Erlang implementation.
package catalog

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/husanpao/llmgate/internal/config"
	"github.com/husanpao/llmgate/internal/store/sqlite"
)

// ErrBusy is returned when a Sync or Import is already running.
var ErrBusy = errors.New("catalog_busy")

// Pricing is a model price in USD per million tokens (Image: per image, TTS:
// per million characters).
type Pricing struct {
	Input      float64
	Output     float64
	CacheRead  float64
	CacheWrite float64
	Image      float64
	TTS        float64
}

// Service reads the catalog and manages the user overlay. It is safe for
// concurrent use; Sync and Import are serialised.
type Service struct {
	db  *sqlite.DB
	cfg *config.Resolver
	log *slog.Logger

	mu sync.Mutex // held by Sync and Import

	cbMu   sync.RWMutex
	onSync func(status map[string]any)
}

// OnSync registers a callback invoked after every status write (the
// catalog_sync_failed alert hook).
func (s *Service) OnSync(f func(status map[string]any)) {
	s.cbMu.Lock()
	s.onSync = f
	s.cbMu.Unlock()
}

// New returns a service over db. Background synchronisation is opt-in via Start.
func New(db *sqlite.DB, cfg *config.Resolver, log *slog.Logger) *Service {
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	s := &Service{db: db, cfg: cfg, log: log}
	s.clearStaleRunning()
	return s
}

// providerRow is one catalog_provider record.
type providerRow struct {
	id       string
	name     string
	npm      sql.NullString
	api      sql.NullString
	env      []string
	doc      sql.NullString
	syncedAt int64
}

// modelKey identifies a model across the L0 and L1 tables.
type modelKey struct {
	provider string
	id       string
}

// modelRow is one catalog_model record.
type modelRow struct {
	key      modelKey
	info     map[string]any
	syncedAt int64
}

// Providers returns L0 plus the custom providers that only exist in L1, sorted
// by id.
func (s *Service) Providers() ([]map[string]any, error) {
	rows, err := s.providerRows()
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(rows))
	known := make(map[string]bool, len(rows))
	for _, r := range rows {
		out = append(out, r.view())
		known[r.id] = true
	}
	custom, err := s.customProviders()
	if err != nil {
		return nil, err
	}
	for _, id := range custom {
		if known[id] {
			continue
		}
		out = append(out, map[string]any{"id": id, "name": id, "source": "custom"})
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i]["id"].(string) < out[j]["id"].(string)
	})
	return out, nil
}

// Provider returns one L0 provider. Custom providers (L1 only) are not visible
// here, matching lg_catalog:provider/1.
func (s *Service) Provider(id string) (map[string]any, bool, error) {
	var r providerRow
	var env string
	err := s.db.SQLDB().QueryRow(
		`SELECT id, name, npm, api, env, doc, synced_at FROM catalog_provider WHERE id = ?`, id).
		Scan(&r.id, &r.name, &r.npm, &r.api, &env, &r.doc, &r.syncedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	r.env = decodeEnv(env)
	return r.view(), true, nil
}

// Protocol maps the provider's npm package to the gateway protocol and base URL.
func (s *Service) Protocol(providerID string) (proto string, baseURL string, ok bool, err error) {
	var npm, api sql.NullString
	err = s.db.SQLDB().QueryRow(
		`SELECT npm, api FROM catalog_provider WHERE id = ?`, providerID).Scan(&npm, &api)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	proto, def, ok := protocolFromNPM(npm.String)
	if !ok {
		return "", "", false, nil
	}
	if api.Valid {
		return proto, api.String, true, nil
	}
	return proto, def, true, nil
}

// Models returns the merged view of one provider, or of every provider when
// provider is empty, ordered by (provider, model_id).
func (s *Service) Models(provider string) ([]map[string]any, error) {
	base, err := s.modelRows(provider)
	if err != nil {
		return nil, err
	}
	over, err := s.overlayRows(provider)
	if err != nil {
		return nil, err
	}
	return mergeViews(base, over), nil
}

// Model returns one merged model with provider/id/source attached.
func (s *Service) Model(provider, id string) (map[string]any, bool, error) {
	base, _, baseOK, err := s.readInfo(`catalog_model`, provider, id)
	if err != nil {
		return nil, false, err
	}
	over, _, overOK, err := s.readInfo(`model_overlay`, provider, id)
	if err != nil {
		return nil, false, err
	}
	if !baseOK && !overOK {
		return nil, false, nil
	}
	return merged(modelKey{provider: provider, id: id}, base, over), true, nil
}

// Overlay returns the raw L1 record (edit form), without provider/id/source.
func (s *Service) Overlay(provider, id string) (map[string]any, bool, error) {
	info, _, ok, err := s.readInfo(`model_overlay`, provider, id)
	if err != nil || !ok {
		return nil, false, err
	}
	return info, true, nil
}

// PutOverlay creates or replaces the override of a model. created_at keeps its
// first value.
func (s *Service) PutOverlay(provider, id string, info map[string]any) error {
	if provider == "" || id == "" {
		return fmt.Errorf("invalid_ref: %q/%q", provider, id)
	}
	clean := make(map[string]any, len(info))
	for k, v := range info {
		switch k {
		case "id", "provider", "source":
			continue
		}
		clean[k] = v
	}
	body, err := json.Marshal(clean)
	if err != nil {
		return err
	}
	now := nowMS()
	_, err = s.db.SQLDB().Exec(`INSERT INTO model_overlay (provider, model_id, info, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(provider, model_id) DO UPDATE SET info = excluded.info, updated_at = excluded.updated_at`,
		provider, id, string(body), now, now)
	return err
}

// DeleteOverlay drops the override; deleting an unknown one succeeds.
func (s *Service) DeleteOverlay(provider, id string) error {
	_, err := s.db.SQLDB().Exec(
		`DELETE FROM model_overlay WHERE provider = ? AND model_id = ?`, provider, id)
	return err
}

// Pricing returns the merged cost of a model. Missing cache prices fall back to
// the input price; a model without cost is free.
func (s *Service) Pricing(provider, id string) (Pricing, bool, error) {
	m, ok, err := s.Model(provider, id)
	if err != nil || !ok {
		return Pricing{}, false, err
	}
	cost, ok := m["cost"].(map[string]any)
	if !ok {
		return Pricing{}, true, nil
	}
	in := num(cost["input"])
	cacheRead, hasRead := cost["cache_read"]
	cacheWrite, hasWrite := cost["cache_write"]
	p := Pricing{
		Input:      in,
		Output:     num(cost["output"]),
		CacheRead:  in,
		CacheWrite: in,
		Image:      num(cost["image"]),
		TTS:        num(cost["tts"]),
	}
	if hasRead {
		p.CacheRead = num(cacheRead)
	}
	if hasWrite {
		p.CacheWrite = num(cacheWrite)
	}
	return p, true, nil
}

// Status reports the last sync/import: the stored JSON plus a running flag.
func (s *Service) Status() map[string]any {
	st, ok := s.storedStatus()
	if !ok {
		return map[string]any{"status": "never", "running": false}
	}
	delete(st, "running")
	st["running"] = st["status"] == "running"
	return st
}

// DeepMerge merges over into base: nested objects merge recursively and a null
// value removes the key.
func DeepMerge(base, over map[string]any) map[string]any {
	out := make(map[string]any, len(base)+len(over))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range over {
		if v == nil {
			delete(out, k)
			continue
		}
		if vm, ok := v.(map[string]any); ok {
			bm, _ := out[k].(map[string]any)
			out[k] = DeepMerge(bm, vm)
			continue
		}
		out[k] = v
	}
	return out
}

// ---------------------------------------------------------------------------
// reads
// ---------------------------------------------------------------------------

func (s *Service) providerRows() ([]providerRow, error) {
	rows, err := s.db.SQLDB().Query(
		`SELECT id, name, npm, api, env, doc, synced_at FROM catalog_provider ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []providerRow
	for rows.Next() {
		var r providerRow
		var env string
		if err := rows.Scan(&r.id, &r.name, &r.npm, &r.api, &env, &r.doc, &r.syncedAt); err != nil {
			return nil, err
		}
		r.env = decodeEnv(env)
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Service) customProviders() ([]string, error) {
	rows, err := s.db.SQLDB().Query(`SELECT DISTINCT provider FROM model_overlay ORDER BY provider`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func (s *Service) modelRows(provider string) (map[modelKey]map[string]any, error) {
	query := `SELECT provider, model_id, info FROM catalog_model`
	args := []any{}
	if provider != "" {
		query += ` WHERE provider = ?`
		args = append(args, provider)
	}
	return s.scanInfos(query, args...)
}

func (s *Service) overlayRows(provider string) (map[modelKey]map[string]any, error) {
	query := `SELECT provider, model_id, info FROM model_overlay`
	args := []any{}
	if provider != "" {
		query += ` WHERE provider = ?`
		args = append(args, provider)
	}
	return s.scanInfos(query, args...)
}

func (s *Service) scanInfos(query string, args ...any) (map[modelKey]map[string]any, error) {
	rows, err := s.db.SQLDB().Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[modelKey]map[string]any)
	for rows.Next() {
		var k modelKey
		var body string
		if err := rows.Scan(&k.provider, &k.id, &body); err != nil {
			return nil, err
		}
		info, err := decodeInfo(body)
		if err != nil {
			return nil, err
		}
		out[k] = info
	}
	return out, rows.Err()
}

// readInfo loads one record of table (a literal supplied by this package).
func (s *Service) readInfo(table, provider, id string) (map[string]any, int64, bool, error) {
	var body string
	err := s.db.SQLDB().QueryRow(
		`SELECT info FROM `+table+` WHERE provider = ? AND model_id = ?`, provider, id).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, false, nil
	}
	if err != nil {
		return nil, 0, false, err
	}
	info, err := decodeInfo(body)
	if err != nil {
		return nil, 0, false, err
	}
	return info, 0, true, nil
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

// view renders the provider in the console shape.
func (r providerRow) view() map[string]any {
	var proto any
	if p, _, ok := protocolFromNPM(r.npm.String); ok {
		proto = p
	}
	env := make([]any, len(r.env))
	for i, e := range r.env {
		env[i] = e
	}
	return map[string]any{
		"id":        r.id,
		"name":      r.name,
		"npm":       nullable(r.npm),
		"api":       nullable(r.api),
		"env":       env,
		"doc":       nullable(r.doc),
		"protocol":  proto,
		"synced_at": r.syncedAt,
		"source":    "synced",
	}
}

func nullable(v sql.NullString) any {
	if !v.Valid {
		return nil
	}
	return v.String
}

func merged(k modelKey, base, over map[string]any) map[string]any {
	out := DeepMerge(base, over)
	out["provider"] = k.provider
	out["id"] = k.id
	switch {
	case base != nil && over != nil:
		out["source"] = "overridden"
	case over != nil:
		out["source"] = "custom"
	default:
		out["source"] = "synced"
	}
	return out
}

func mergeViews(base, over map[modelKey]map[string]any) []map[string]any {
	keys := make([]modelKey, 0, len(base)+len(over))
	seen := make(map[modelKey]bool, len(base)+len(over))
	for k := range base {
		if !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	for k := range over {
		if !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].provider != keys[j].provider {
			return keys[i].provider < keys[j].provider
		}
		return keys[i].id < keys[j].id
	})
	out := make([]map[string]any, 0, len(keys))
	for _, k := range keys {
		out = append(out, merged(k, base[k], over[k]))
	}
	return out
}

func decodeInfo(body string) (map[string]any, error) {
	if body == "" {
		return map[string]any{}, nil
	}
	var info map[string]any
	if err := json.Unmarshal([]byte(body), &info); err != nil {
		return nil, fmt.Errorf("decode catalog info: %w", err)
	}
	if info == nil {
		info = map[string]any{}
	}
	return info, nil
}

func decodeEnv(body string) []string {
	if body == "" {
		return []string{}
	}
	var raw []any
	if err := json.Unmarshal([]byte(body), &raw); err != nil {
		return []string{}
	}
	return envList(raw)
}

// envList keeps the string entries, as lg_catalog_sync does.
func envList(v any) []string {
	raw, ok := v.([]any)
	if !ok {
		return []string{}
	}
	out := make([]string, 0, len(raw))
	for _, e := range raw {
		if s, ok := e.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func num(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case float32:
		return float64(n)
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case json.Number:
		if f, err := n.Float64(); err == nil {
			return f
		}
	}
	return 0
}

func nowMS() int64 { return time.Now().UnixMilli() }
