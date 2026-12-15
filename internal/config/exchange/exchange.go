// Package exchange implements the configuration export and import endpoints.
//
// The file format, KDF parameters, AEAD layout and import validation rules are
// the ones of lg_config_io, so an export taken from an Erlang instance imports
// here and vice versa.
package exchange

import (
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/husanpao/llmgate/internal/config"
	"github.com/husanpao/llmgate/internal/platform/secret"
	"github.com/husanpao/llmgate/internal/route"
	"github.com/husanpao/llmgate/internal/store/sqlite"
	"github.com/husanpao/llmgate/internal/tags"
)

// Error is a validation failure whose message is what the API returns.
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

func fail(format string, args ...any) *Error { return &Error{Msg: fmt.Sprintf(format, args...)} }

// Exchange exports and imports configuration snapshots.
type Exchange struct {
	db   *sqlite.DB
	keys *secret.Keyring
	cfg  *config.Resolver
}

// New builds an exchange service. keys decrypts the stored upstream secrets so
// they can be re-sealed with the export passphrase.
func New(db *sqlite.DB, keys *secret.Keyring, cfg *config.Resolver) *Exchange {
	return &Exchange{db: db, keys: keys, cfg: cfg}
}

// counts is the per-collection result reported by import.
type counts struct {
	New         int64 `json:"new"`
	Overwritten int64 `json:"overwritten"`
	Deleted     int64 `json:"deleted"`
}

// collections are the eleven configuration categories of the export file, in
// the order the reference reports them.
var collections = []string{
	"credentials", "routes", "api_keys", "limits", "budgets",
	"model_overlays", "settings", "users", "alert_channels", "alert_rules", "middleware",
}

func newCounts() map[string]*counts {
	out := make(map[string]*counts, len(collections))
	for _, name := range collections {
		out[name] = &counts{}
	}
	return out
}

// Export builds the export document for a passphrase.
func (e *Exchange) Export(passphrase string) (map[string]any, error) {
	if len(passphrase) < MinPassphrase {
		return nil, fail("Invalid field: passphrase")
	}
	salt, err := randomBytes(16)
	if err != nil {
		return nil, err
	}
	key := derive(passphrase, salt, iter)
	sealedCheck, err := seal(key, check)
	if err != nil {
		return nil, err
	}

	tx, err := e.db.SQLDB().Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	out := map[string]any{
		"format":      Format,
		"version":     Version,
		"exported_at": nowMS(),
		"kdf": map[string]any{
			"alg":  "pbkdf2-sha256",
			"iter": iter,
			"salt": base64Std(salt),
		},
		"check": sealedCheck,
	}
	sections := []struct {
		name string
		load func(*sql.Tx, []byte) ([]any, error)
	}{
		{"credentials", e.exportCredentials},
		{"routes", e.exportRoutes},
		{"api_keys", e.exportAPIKeys},
		{"limits", e.exportLimits},
		{"budgets", e.exportBudgets},
		{"model_overlays", e.exportOverlays},
		{"settings", e.exportSettings},
		{"users", e.exportUsers},
		{"alert_channels", e.exportChannels},
		{"alert_rules", e.exportRules},
		{"middleware", e.exportMiddleware},
	}
	for _, s := range sections {
		items, err := s.load(tx, key)
		if err != nil {
			return nil, err
		}
		out[s.name] = items
	}
	return out, nil
}

func (e *Exchange) exportCredentials(tx *sql.Tx, key []byte) ([]any, error) {
	rows, err := tx.Query(`SELECT id, name, protocol, base_url, api_key_enc, headers, provider, options,
		enabled, created_at, updated_at FROM credential ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []any{}
	for rows.Next() {
		var (
			id, name, protocol, baseURL string
			enc, headers, provider      sql.NullString
			options                     string
			enabled                     bool
			createdAt, updatedAt        int64
		)
		if err := rows.Scan(&id, &name, &protocol, &baseURL, &enc, &headers, &provider, &options,
			&enabled, &createdAt, &updatedAt); err != nil {
			return nil, err
		}
		var sealedKey any
		if enc.Valid && enc.String != "" {
			plain, err := e.keys.Decrypt(enc.String)
			if err != nil {
				return nil, fail("Cannot decrypt the API key of credential %s", id)
			}
			sealed, err := seal(key, plain)
			if err != nil {
				return nil, err
			}
			sealedKey = sealed
		}
		out = append(out, map[string]any{
			"id":         id,
			"name":       name,
			"protocol":   protocol,
			"base_url":   baseURL,
			"api_key":    sealedKey,
			"headers":    headersObject(headers.String),
			"provider":   nullString(provider),
			"options":    decodeObject(options),
			"enabled":    enabled,
			"created_at": createdAt,
			"updated_at": updatedAt,
		})
	}
	return out, rows.Err()
}

func (e *Exchange) exportRoutes(tx *sql.Tx, _ []byte) ([]any, error) {
	rows, err := tx.Query(`SELECT name, targets, fallbacks, access, options, enabled, created_at, updated_at
		FROM route ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	aliases, err := loadAliases(tx)
	if err != nil {
		return nil, err
	}
	out := []any{}
	for rows.Next() {
		var (
			name, targets, fallbacks, access, options string
			enabled                                   bool
			createdAt, updatedAt                      int64
		)
		if err := rows.Scan(&name, &targets, &fallbacks, &access, &options, &enabled,
			&createdAt, &updatedAt); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{
			"name":       name,
			"targets":    decodeAny(targets, []any{}),
			"fallbacks":  decodeAny(fallbacks, []any{}),
			"access":     decodeAny(access, "all"),
			"options":    decodeObject(options),
			"aliases":    aliases[name],
			"enabled":    enabled,
			"created_at": createdAt,
			"updated_at": updatedAt,
		})
	}
	return out, rows.Err()
}

func (e *Exchange) exportAPIKeys(tx *sql.Tx, _ []byte) ([]any, error) {
	rows, err := tx.Query(`SELECT id, hash, prefix, name, user_id, allowed_routes, max_tokens, enabled,
		expires_at, tags, options, created_at FROM api_key ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []any{}
	for rows.Next() {
		var (
			id, hash, prefix, name, allowedRoutes, tagJSON, options string
			userID                                                  sql.NullString
			maxTokens                                               sql.NullInt64
			enabled                                                 bool
			expiresAt                                               sql.NullInt64
			createdAt                                               int64
		)
		if err := rows.Scan(&id, &hash, &prefix, &name, &userID, &allowedRoutes, &maxTokens, &enabled,
			&expiresAt, &tagJSON, &options, &createdAt); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{
			"id":             id,
			"hash":           hash,
			"prefix":         prefix,
			"name":           name,
			"user_id":        nullString(userID),
			"allowed_routes": decodeAny(allowedRoutes, "all"),
			"max_tokens":     nullInt(maxTokens),
			"enabled":        enabled,
			"expires_at":     nullInt(expiresAt),
			"tags":           decodeAny(tagJSON, []any{}),
			"options":        decodeObject(options),
			"created_at":     createdAt,
		})
	}
	return out, rows.Err()
}

func (e *Exchange) exportLimits(tx *sql.Tx, _ []byte) ([]any, error) {
	rows, err := tx.Query(`SELECT scope_type, scope_a, scope_b, rpm, tpm, max_parallel, updated_at
		FROM limit_rule ORDER BY scope_type, scope_a, scope_b`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []any{}
	for rows.Next() {
		var (
			scopeType, scopeA, scopeB string
			rpm, tpm, maxParallel     sql.NullInt64
			updatedAt                 int64
		)
		if err := rows.Scan(&scopeType, &scopeA, &scopeB, &rpm, &tpm, &maxParallel, &updatedAt); err != nil {
			return nil, err
		}
		scope, ok := scopeToMap(scopeType, scopeA, scopeB)
		if !ok {
			continue
		}
		out = append(out, map[string]any{
			"scope":        scope,
			"rpm":          nullInt(rpm),
			"tpm":          nullInt(tpm),
			"max_parallel": nullInt(maxParallel),
			"updated_at":   updatedAt,
		})
	}
	return out, rows.Err()
}

func (e *Exchange) exportBudgets(tx *sql.Tx, _ []byte) ([]any, error) {
	rows, err := tx.Query(`SELECT scope_type, scope_a, period, max_usd, updated_at FROM budget
		ORDER BY scope_type, scope_a`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []any{}
	for rows.Next() {
		var (
			scopeType, scopeA, period string
			maxUSD                    float64
			updatedAt                 int64
		)
		if err := rows.Scan(&scopeType, &scopeA, &period, &maxUSD, &updatedAt); err != nil {
			return nil, err
		}
		scope, ok := scopeToMap(scopeType, scopeA, "")
		if !ok {
			continue
		}
		out = append(out, map[string]any{
			"scope":      scope,
			"period":     period,
			"max_usd":    maxUSD,
			"updated_at": updatedAt,
		})
	}
	return out, rows.Err()
}

func (e *Exchange) exportOverlays(tx *sql.Tx, _ []byte) ([]any, error) {
	rows, err := tx.Query(`SELECT provider, model_id, info, created_at, updated_at FROM model_overlay
		ORDER BY provider, model_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []any{}
	for rows.Next() {
		var (
			provider, modelID, info string
			createdAt, updatedAt    int64
		)
		if err := rows.Scan(&provider, &modelID, &info, &createdAt, &updatedAt); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{
			"provider":   provider,
			"model":      modelID,
			"info":       decodeObject(info),
			"created_at": createdAt,
			"updated_at": updatedAt,
		})
	}
	return out, rows.Err()
}

func (e *Exchange) exportSettings(tx *sql.Tx, _ []byte) ([]any, error) {
	rows, err := tx.Query(`SELECT key, value FROM setting ORDER BY key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []any{}
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{"key": key, "value": decodeAny(value, nil)})
	}
	return out, rows.Err()
}

func (e *Exchange) exportUsers(tx *sql.Tx, _ []byte) ([]any, error) {
	rows, err := tx.Query(`SELECT id, username, password_hash, role, enabled, created_at
		FROM user ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []any{}
	for rows.Next() {
		var (
			id, username, hash, role string
			enabled                  bool
			createdAt                int64
		)
		if err := rows.Scan(&id, &username, &hash, &role, &enabled, &createdAt); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{
			"id":            id,
			"username":      username,
			"password_hash": hash,
			"role":          role,
			"enabled":       enabled,
			"created_at":    createdAt,
		})
	}
	return out, rows.Err()
}

func (e *Exchange) exportChannels(tx *sql.Tx, key []byte) ([]any, error) {
	rows, err := tx.Query(`SELECT id, name, type, url_enc, secret_enc, enabled, created_at, updated_at
		FROM alert_channel ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []any{}
	for rows.Next() {
		var (
			id, name, channelType, urlEnc string
			secretEnc                     sql.NullString
			enabled                       bool
			createdAt, updatedAt          int64
		)
		if err := rows.Scan(&id, &name, &channelType, &urlEnc, &secretEnc, &enabled,
			&createdAt, &updatedAt); err != nil {
			return nil, err
		}
		sealedURL, err := e.reseal(urlEnc, key, id)
		if err != nil {
			return nil, err
		}
		var sealedSecret any
		if secretEnc.Valid && secretEnc.String != "" {
			s, err := e.reseal(secretEnc.String, key, id)
			if err != nil {
				return nil, err
			}
			sealedSecret = s
		}
		out = append(out, map[string]any{
			"id":         id,
			"name":       name,
			"type":       channelType,
			"url":        sealedURL,
			"secret":     sealedSecret,
			"enabled":    enabled,
			"created_at": createdAt,
			"updated_at": updatedAt,
		})
	}
	return out, rows.Err()
}

func (e *Exchange) reseal(stored string, key []byte, id string) (string, error) {
	plain, err := e.keys.Decrypt(stored)
	if err != nil {
		return "", fail("Cannot decrypt the API key of credential %s", id)
	}
	return seal(key, plain)
}

func (e *Exchange) exportRules(tx *sql.Tx, _ []byte) ([]any, error) {
	rows, err := tx.Query(`SELECT id, event, threshold, channels, enabled, created_at, updated_at
		FROM alert_rule ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []any{}
	for rows.Next() {
		var (
			id, event, channels string
			threshold           sql.NullFloat64
			enabled             bool
			createdAt, updateAt int64
		)
		if err := rows.Scan(&id, &event, &threshold, &channels, &enabled, &createdAt, &updateAt); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{
			"id":         id,
			"event":      event,
			"threshold":  nullFloat(threshold),
			"channels":   decodeAny(channels, []any{}),
			"enabled":    enabled,
			"created_at": createdAt,
			"updated_at": updateAt,
		})
	}
	return out, rows.Err()
}

func (e *Exchange) exportMiddleware(tx *sql.Tx, _ []byte) ([]any, error) {
	rows, err := tx.Query(`SELECT id, name, impl, options, routes, position, enabled, created_at, updated_at
		FROM middleware ORDER BY position, name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []any{}
	for rows.Next() {
		var (
			id, name, impl, options, routes string
			position                        int64
			enabled                         bool
			createdAt, updatedAt            int64
		)
		if err := rows.Scan(&id, &name, &impl, &options, &routes, &position, &enabled,
			&createdAt, &updatedAt); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{
			"id":         id,
			"name":       name,
			"impl":       impl,
			"options":    decodeObject(options),
			"routes":     decodeAny(routes, "all"),
			"position":   position,
			"enabled":    enabled,
			"created_at": createdAt,
			"updated_at": updatedAt,
		})
	}
	return out, rows.Err()
}

func loadAliases(tx *sql.Tx) (map[string][]any, error) {
	rows, err := tx.Query(`SELECT alias, route FROM route_alias ORDER BY alias`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]any{}
	for rows.Next() {
		var alias, owner string
		if err := rows.Scan(&alias, &owner); err != nil {
			return nil, err
		}
		out[owner] = append(out[owner], alias)
	}
	return out, rows.Err()
}

// Import applies an export document. mode is "merge" or "replace"; dryRun
// validates and reports without writing anything.
func (e *Exchange) Import(data any, passphrase, mode string, dryRun bool) (map[string]any, error) {
	doc, ok := data.(map[string]any)
	if !ok {
		return nil, fail("Not a LiteGate config file")
	}
	if format, _ := doc["format"].(string); format != Format {
		return nil, fail("Not a LiteGate config file")
	}
	if v, ok := doc["version"]; !ok || !isVersion(v) {
		if ok {
			return nil, fail("Unsupported config version: %s", fmtValue(v))
		}
		return nil, fail("Not a LiteGate config file")
	}
	kdf, ok := doc["kdf"].(map[string]any)
	if !ok {
		return nil, fail("Not a LiteGate config file")
	}
	saltB64, ok := kdf["salt"].(string)
	if !ok {
		return nil, fail("Not a LiteGate config file")
	}
	iterations, ok := toInt(kdf["iter"])
	if !ok || iterations <= 0 {
		return nil, fail("Not a LiteGate config file")
	}
	sealedCheck, ok := doc["check"].(string)
	if !ok {
		return nil, fail("Not a LiteGate config file")
	}
	salt, ok := decodeSalt(saltB64)
	if !ok {
		return nil, fail("Not a LiteGate config file")
	}
	key := derive(passphrase, salt, int(iterations))
	if plain, ok := open(key, sealedCheck); !ok || plain != check {
		return nil, fail("Wrong passphrase")
	}
	if mode != "merge" && mode != "replace" {
		return nil, fail("Invalid field: mode")
	}

	tx, err := e.db.SQLDB().Begin()
	if err != nil {
		return nil, err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()

	stats, err := e.apply(tx, doc, key, mode)
	if err != nil {
		return nil, err
	}
	result := make(map[string]any, len(stats))
	for name, c := range stats {
		result[name] = c
	}
	if dryRun {
		return result, nil
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	committed = true
	e.cfg.InvalidateAll()
	return result, nil
}

func (e *Exchange) apply(tx *sql.Tx, doc map[string]any, key []byte, mode string) (map[string]*counts, error) {
	stats := newCounts()
	list := func(name string) ([]any, error) {
		v, ok := doc[name]
		if !ok || v == nil {
			return []any{}, nil
		}
		items, ok := v.([]any)
		if !ok {
			return nil, fail("Invalid field: %s", name)
		}
		return items, nil
	}

	users, err := list("users")
	if err != nil {
		return nil, err
	}
	if mode == "replace" {
		if err := e.clear(tx, stats, len(users) > 0); err != nil {
			return nil, err
		}
	}

	if err := e.importCredentials(tx, key, stats, list); err != nil {
		return nil, err
	}
	if err := e.importRoutes(tx, stats, list); err != nil {
		return nil, err
	}
	if err := e.importAPIKeys(tx, stats, list); err != nil {
		return nil, err
	}
	if err := e.importLimits(tx, stats, list); err != nil {
		return nil, err
	}
	if err := e.importBudgets(tx, stats, list); err != nil {
		return nil, err
	}
	if err := e.importOverlays(tx, stats, list); err != nil {
		return nil, err
	}
	if err := e.importSettings(tx, stats, list); err != nil {
		return nil, err
	}
	if err := e.importUsers(tx, stats, users); err != nil {
		return nil, err
	}
	if err := e.importChannels(tx, key, stats, list); err != nil {
		return nil, err
	}
	if err := e.importRules(tx, stats, list); err != nil {
		return nil, err
	}
	if err := e.importMiddleware(tx, stats, list); err != nil {
		return nil, err
	}
	return stats, nil
}

// clear empties every configuration table (replace mode). Users are only cleared
// when the file carries users, so a file without them cannot lock an operator
// out of an instance with console_auth enabled.
func (e *Exchange) clear(tx *sql.Tx, stats map[string]*counts, withUsers bool) error {
	type target struct {
		table, collection string
	}
	targets := []target{
		{"credential", "credentials"},
		{"route", "routes"},
		{"route_alias", ""},
		{"api_key", "api_keys"},
		{"limit_rule", "limits"},
		{"budget", "budgets"},
		{"model_overlay", "model_overlays"},
		{"setting", "settings"},
		{"alert_channel", "alert_channels"},
		{"alert_rule", "alert_rules"},
		{"middleware", "middleware"},
	}
	if withUsers {
		targets = append(targets, target{"user", "users"})
	}
	for _, t := range targets {
		res, err := tx.Exec(`DELETE FROM ` + t.table)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if t.collection != "" {
			stats[t.collection].Deleted = n
		}
	}
	return nil
}

func (e *Exchange) exists(tx *sql.Tx, query string, args ...any) (bool, error) {
	var one int
	err := tx.QueryRow(query, args...).Scan(&one)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func bump(c *counts, existed bool) {
	if existed {
		c.Overwritten++
		return
	}
	c.New++
}

func (e *Exchange) importCredentials(tx *sql.Tx, key []byte, stats map[string]*counts, list func(string) ([]any, error)) error {
	items, err := list("credentials")
	if err != nil {
		return err
	}
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			return fail("Invalid field: credentials")
		}
		id, ok1 := m["id"].(string)
		name, ok2 := m["name"].(string)
		baseURL, ok3 := m["base_url"].(string)
		protocol, ok4 := m["protocol"].(string)
		if !ok1 || !ok2 || !ok3 || !ok4 {
			return fail("Invalid field: credentials")
		}
		if protocol != "openai" && protocol != "anthropic" {
			return fail("Invalid field: protocol")
		}
		var encrypted sql.NullString
		if raw, ok := m["api_key"]; ok && raw != nil {
			sealed, ok := raw.(string)
			if !ok {
				return fail("Invalid field: credentials")
			}
			plain, ok := open(key, sealed)
			if !ok {
				return fail("Cannot decrypt the API key of credential %s", id)
			}
			enc, err := e.keys.Encrypt(plain)
			if err != nil {
				return err
			}
			encrypted = sql.NullString{String: enc, Valid: true}
		}
		options, ok := m["options"].(map[string]any)
		if !ok {
			return fail("Invalid field: options")
		}
		merged, err := route.MergeOptions(route.CredentialSpec, options)
		if err != nil {
			return wrapRoute(err)
		}
		optionsJSON, err := json.Marshal(merged)
		if err != nil {
			return err
		}
		existed, err := e.exists(tx, `SELECT 1 FROM credential WHERE id = ?`, id)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO credential
			(id, name, protocol, base_url, api_key_enc, headers, provider, options, enabled, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET name = excluded.name, protocol = excluded.protocol,
			  base_url = excluded.base_url, api_key_enc = excluded.api_key_enc, headers = excluded.headers,
			  provider = excluded.provider, options = excluded.options, enabled = excluded.enabled,
			  created_at = excluded.created_at, updated_at = excluded.updated_at`,
			id, name, protocol, baseURL, encrypted, headersJSON(m["headers"]), nullable(m["provider"]),
			string(optionsJSON), m["enabled"] != false, intOr(m["created_at"]), intOr(m["updated_at"]))
		if err != nil {
			return err
		}
		bump(stats["credentials"], existed)
	}
	return nil
}

func (e *Exchange) importRoutes(tx *sql.Tx, stats map[string]*counts, list func(string) ([]any, error)) error {
	items, err := list("routes")
	if err != nil {
		return err
	}
	type routeIn struct {
		name string
		m    map[string]any
	}
	parsed := make([]routeIn, 0, len(items))
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			return fail("Invalid field: routes")
		}
		name, ok := m["name"].(string)
		if !ok {
			return fail("Invalid field: routes")
		}
		parsed = append(parsed, routeIn{name: name, m: m})
	}
	q := &txQuery{tx: tx}

	// First pass: no fallbacks and no reference checks, because referenced
	// routes and credentials may still be missing at this point.
	for _, in := range parsed {
		first := map[string]any{}
		for _, key := range []string{"targets", "access", "enabled", "options", "aliases"} {
			if v, ok := in.m[key]; ok {
				first[key] = v
			}
		}
		r, aliases, err := route.Build(first, in.name, q, route.Options{CheckRefs: false})
		if err != nil {
			return wrapRoute(err)
		}
		existed, err := e.exists(tx, `SELECT 1 FROM route WHERE name = ?`, in.name)
		if err != nil {
			return err
		}
		if err := writeRoute(tx, r, intOr(in.m["created_at"]), intOr(in.m["updated_at"])); err != nil {
			return err
		}
		if err := writeAliases(tx, in.name, aliases); err != nil {
			return err
		}
		bump(stats["routes"], existed)
	}
	// Second pass: add fallbacks, now that every imported route exists.
	for _, in := range parsed {
		r, aliases, err := route.Build(in.m, in.name, q, route.Options{CheckRefs: true})
		if err != nil {
			return wrapRoute(err)
		}
		if err := writeRoute(tx, r, intOr(in.m["created_at"]), intOr(in.m["updated_at"])); err != nil {
			return err
		}
		if err := writeAliases(tx, in.name, aliases); err != nil {
			return err
		}
	}
	return checkGraph(tx)
}

func writeRoute(tx *sql.Tx, r route.Route, createdAt, updatedAt int64) error {
	targets, err := json.Marshal(wireTargets(r.Targets))
	if err != nil {
		return err
	}
	fallbacks, err := json.Marshal(nonNilStrings(r.Fallbacks))
	if err != nil {
		return err
	}
	access, err := json.Marshal(r.Access)
	if err != nil {
		return err
	}
	options := r.Options
	if options == nil {
		options = map[string]any{}
	}
	optionsJSON, err := json.Marshal(options)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO route
		(name, targets, fallbacks, access, options, enabled, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(name) DO UPDATE SET targets = excluded.targets, fallbacks = excluded.fallbacks,
		  access = excluded.access, options = excluded.options, enabled = excluded.enabled,
		  created_at = excluded.created_at, updated_at = excluded.updated_at`,
		r.Name, string(targets), string(fallbacks), string(access), string(optionsJSON), r.Enabled,
		createdAt, updatedAt)
	return err
}

func writeAliases(tx *sql.Tx, name string, aliases []string) error {
	keep := map[string]bool{}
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

// checkGraph validates nesting depth and cycles over the stored routes.
func checkGraph(tx *sql.Tx) error {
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
	if err := route.CheckGraph(edges); err != nil {
		return wrapRoute(err)
	}
	return nil
}

// wrapRoute turns a route validation failure into an exchange error so every
// import failure uses the same HTTP mapping.
func wrapRoute(err error) error {
	var invalid *route.Error
	if errors.As(err, &invalid) {
		return fail("%s", invalid.Msg)
	}
	return err
}

func (e *Exchange) importAPIKeys(tx *sql.Tx, stats map[string]*counts, list func(string) ([]any, error)) error {
	items, err := list("api_keys")
	if err != nil {
		return err
	}
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			return fail("Invalid field: api_keys")
		}
		id, ok1 := m["id"].(string)
		hash, ok2 := m["hash"].(string)
		prefix, ok3 := m["prefix"].(string)
		name, ok4 := m["name"].(string)
		if !ok1 || !ok2 || !ok3 || !ok4 {
			return fail("Invalid field: api_keys")
		}
		allowed, err := json.Marshal(allowedRoutes(m["allowed_routes"]))
		if err != nil {
			return err
		}
		options, ok := m["options"].(map[string]any)
		if !ok {
			return fail("Invalid field: api_keys")
		}
		merged, err := route.MergeOptions(route.KeySpec, options)
		if err != nil {
			return fail("Invalid field: api_keys")
		}
		optionsJSON, err := json.Marshal(merged)
		if err != nil {
			return err
		}
		tagsJSON, err := json.Marshal(tags.Normalize(stringList(m["tags"])))
		if err != nil {
			return err
		}
		existed, err := e.exists(tx, `SELECT 1 FROM api_key WHERE id = ?`, id)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO api_key
			(id, hash, prefix, name, user_id, allowed_routes, max_tokens, enabled, expires_at, tags, options, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET hash = excluded.hash, prefix = excluded.prefix, name = excluded.name,
			  user_id = excluded.user_id, allowed_routes = excluded.allowed_routes, max_tokens = excluded.max_tokens,
			  enabled = excluded.enabled, expires_at = excluded.expires_at, tags = excluded.tags,
			  options = excluded.options, created_at = excluded.created_at`,
			id, hash, prefix, name, nullable(m["user_id"]), string(allowed), nullIntValue(m["max_tokens"]),
			m["enabled"] != false, nullIntValue(m["expires_at"]), string(tagsJSON), string(optionsJSON),
			intOr(m["created_at"]))
		if err != nil {
			return err
		}
		bump(stats["api_keys"], existed)
	}
	return nil
}

func (e *Exchange) importLimits(tx *sql.Tx, stats map[string]*counts, list func(string) ([]any, error)) error {
	items, err := list("limits")
	if err != nil {
		return err
	}
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			return fail("Invalid field: limits")
		}
		scopeType, scopeA, scopeB, err := scopeFields(m["scope"])
		if err != nil {
			return err
		}
		existed, err := e.exists(tx, `SELECT 1 FROM limit_rule WHERE scope_type = ? AND scope_a = ? AND scope_b = ?`,
			scopeType, scopeA, scopeB)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO limit_rule
			(scope_type, scope_a, scope_b, rpm, tpm, max_parallel, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(scope_type, scope_a, scope_b) DO UPDATE SET rpm = excluded.rpm, tpm = excluded.tpm,
			  max_parallel = excluded.max_parallel, updated_at = excluded.updated_at`,
			scopeType, scopeA, scopeB, nullIntValue(m["rpm"]), nullIntValue(m["tpm"]),
			nullIntValue(m["max_parallel"]), intOr(m["updated_at"]))
		if err != nil {
			return err
		}
		bump(stats["limits"], existed)
	}
	return nil
}

func (e *Exchange) importBudgets(tx *sql.Tx, stats map[string]*counts, list func(string) ([]any, error)) error {
	items, err := list("budgets")
	if err != nil {
		return err
	}
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			return fail("Invalid field: budgets")
		}
		scopeType, scopeA, _, err := scopeFields(m["scope"])
		if err != nil {
			return err
		}
		period, ok := m["period"].(string)
		if !ok || (period != "day" && period != "week" && period != "month") {
			return fail("Invalid field: budgets")
		}
		maxUSD, ok := toFloat(m["max_usd"])
		if !ok {
			return fail("Invalid field: budgets")
		}
		existed, err := e.exists(tx, `SELECT 1 FROM budget WHERE scope_type = ? AND scope_a = ?`, scopeType, scopeA)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO budget (scope_type, scope_a, period, max_usd, updated_at)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(scope_type, scope_a) DO UPDATE SET period = excluded.period,
			  max_usd = excluded.max_usd, updated_at = excluded.updated_at`,
			scopeType, scopeA, period, maxUSD, intOr(m["updated_at"]))
		if err != nil {
			return err
		}
		bump(stats["budgets"], existed)
	}
	return nil
}

func (e *Exchange) importOverlays(tx *sql.Tx, stats map[string]*counts, list func(string) ([]any, error)) error {
	items, err := list("model_overlays")
	if err != nil {
		return err
	}
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			return fail("Invalid field: model_overlays")
		}
		provider, ok1 := m["provider"].(string)
		modelID, ok2 := m["model"].(string)
		info, ok3 := m["info"].(map[string]any)
		if !ok1 || !ok2 || !ok3 {
			return fail("Invalid field: model_overlays")
		}
		infoJSON, err := json.Marshal(info)
		if err != nil {
			return err
		}
		existed, err := e.exists(tx, `SELECT 1 FROM model_overlay WHERE provider = ? AND model_id = ?`,
			provider, modelID)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO model_overlay (provider, model_id, info, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(provider, model_id) DO UPDATE SET info = excluded.info,
			  created_at = excluded.created_at, updated_at = excluded.updated_at`,
			provider, modelID, string(infoJSON), intOr(m["created_at"]), intOr(m["updated_at"]))
		if err != nil {
			return err
		}
		bump(stats["model_overlays"], existed)
	}
	return nil
}

// importSettings writes the known runtime keys whose value coerces; unknown keys
// and values of the wrong type are skipped so a file from another version still
// imports.
func (e *Exchange) importSettings(tx *sql.Tx, stats map[string]*counts, list func(string) ([]any, error)) error {
	items, err := list("settings")
	if err != nil {
		return err
	}
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		key, ok := m["key"].(string)
		if !ok {
			continue
		}
		if _, known := e.cfg.Spec(key); !known {
			continue
		}
		value := m["value"]
		coerced, err := e.cfg.Coerce(key, value)
		if err != nil {
			continue
		}
		raw, err := json.Marshal(coerced)
		if err != nil {
			continue
		}
		existed, err := e.exists(tx, `SELECT 1 FROM setting WHERE key = ?`, key)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO setting (key, value, updated_at) VALUES (?, ?, ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
			key, string(raw), nowMS()); err != nil {
			return err
		}
		bump(stats["settings"], existed)
	}
	return nil
}

func (e *Exchange) importUsers(tx *sql.Tx, stats map[string]*counts, items []any) error {
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			return fail("Invalid field: users")
		}
		id, ok1 := m["id"].(string)
		username, ok2 := m["username"].(string)
		hash, ok3 := m["password_hash"].(string)
		if !ok1 || !ok2 || !ok3 {
			return fail("Invalid field: users")
		}
		role := "user"
		if v, ok := m["role"].(string); ok && v == "admin" {
			role = "admin"
		}
		existed, err := e.exists(tx, `SELECT 1 FROM user WHERE id = ?`, id)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO user (id, username, password_hash, role, enabled, created_at)
			VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET username = excluded.username, password_hash = excluded.password_hash,
			  role = excluded.role, enabled = excluded.enabled, created_at = excluded.created_at`,
			id, username, hash, role, m["enabled"] != false, intOr(m["created_at"]))
		if err != nil {
			return err
		}
		bump(stats["users"], existed)
	}
	return nil
}

func (e *Exchange) importChannels(tx *sql.Tx, key []byte, stats map[string]*counts, list func(string) ([]any, error)) error {
	items, err := list("alert_channels")
	if err != nil {
		return err
	}
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			return fail("Invalid field: alert_channels")
		}
		id, ok1 := m["id"].(string)
		name, ok2 := m["name"].(string)
		channelType, ok3 := m["type"].(string)
		sealedURL, ok4 := m["url"].(string)
		if !ok1 || !ok2 || !ok3 || !ok4 {
			return fail("Invalid field: alert_channels")
		}
		switch channelType {
		case "webhook", "feishu", "dingtalk", "wecom":
		default:
			return fail("Invalid field: alert_channels")
		}
		urlEnc, err := e.reopen(key, sealedURL, id)
		if err != nil {
			return err
		}
		var secretEnc sql.NullString
		if raw, ok := m["secret"]; ok && raw != nil {
			sealed, ok := raw.(string)
			if !ok {
				return fail("Invalid field: alert_channels")
			}
			enc, err := e.reopen(key, sealed, id)
			if err != nil {
				return err
			}
			secretEnc = sql.NullString{String: enc, Valid: true}
		}
		existed, err := e.exists(tx, `SELECT 1 FROM alert_channel WHERE id = ?`, id)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO alert_channel
			(id, name, type, url_enc, secret_enc, enabled, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET name = excluded.name, type = excluded.type,
			  url_enc = excluded.url_enc, secret_enc = excluded.secret_enc, enabled = excluded.enabled,
			  created_at = excluded.created_at, updated_at = excluded.updated_at`,
			id, name, channelType, urlEnc, secretEnc, m["enabled"] != false,
			intOr(m["created_at"]), intOr(m["updated_at"]))
		if err != nil {
			return err
		}
		bump(stats["alert_channels"], existed)
	}
	return nil
}

func (e *Exchange) reopen(key []byte, sealed, id string) (string, error) {
	plain, ok := open(key, sealed)
	if !ok {
		return "", fail("Cannot decrypt the API key of credential %s", id)
	}
	return e.keys.Encrypt(plain)
}

var alertEvents = map[string]bool{
	"budget": true, "upstream_down": true, "plan_quota": true, "catalog_sync_failed": true,
	"balance_low": true, "login_brute_force": true, "redact_ner_failed": true,
}

func (e *Exchange) importRules(tx *sql.Tx, stats map[string]*counts, list func(string) ([]any, error)) error {
	items, err := list("alert_rules")
	if err != nil {
		return err
	}
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			return fail("Invalid field: alert_rules")
		}
		id, ok1 := m["id"].(string)
		event, ok2 := m["event"].(string)
		if !ok1 || !ok2 || !alertEvents[event] {
			return fail("Invalid field: alert_rules")
		}
		channels, err := json.Marshal(stringList(m["channels"]))
		if err != nil {
			return err
		}
		existed, err := e.exists(tx, `SELECT 1 FROM alert_rule WHERE id = ?`, id)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO alert_rule
			(id, event, threshold, channels, enabled, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET event = excluded.event, threshold = excluded.threshold,
			  channels = excluded.channels, enabled = excluded.enabled, created_at = excluded.created_at,
			  updated_at = excluded.updated_at`,
			id, event, nullFloatValue(m["threshold"]), string(channels), m["enabled"] != false,
			intOr(m["created_at"]), intOr(m["updated_at"]))
		if err != nil {
			return err
		}
		bump(stats["alert_rules"], existed)
	}
	return nil
}

// middlewareImpls are the built-in implementations an import may reference.
var middlewareImpls = map[string]bool{
	"system_prompt": true, "word_guard": true, "model_map": true,
	"param_override": true, "remote": true,
}

func (e *Exchange) importMiddleware(tx *sql.Tx, stats map[string]*counts, list func(string) ([]any, error)) error {
	items, err := list("middleware")
	if err != nil {
		return err
	}
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			return fail("Invalid field: middleware")
		}
		id, ok1 := m["id"].(string)
		name, ok2 := m["name"].(string)
		impl, ok3 := m["impl"].(string)
		if !ok1 || !ok2 || !ok3 || !middlewareImpls[impl] {
			return fail("Invalid field: middleware")
		}
		options, ok := m["options"].(map[string]any)
		if !ok {
			options = map[string]any{}
		}
		routesValue := m["routes"]
		routesJSON, err := json.Marshal(allowedRoutes(routesValue))
		if err != nil {
			return err
		}
		position := intOr(m["position"])
		optionsJSON, err := json.Marshal(options)
		if err != nil {
			return err
		}
		existed, err := e.exists(tx, `SELECT 1 FROM middleware WHERE id = ?`, id)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO middleware
			(id, name, impl, options, routes, position, enabled, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET name = excluded.name, impl = excluded.impl,
			  options = excluded.options, routes = excluded.routes, position = excluded.position,
			  enabled = excluded.enabled, created_at = excluded.created_at, updated_at = excluded.updated_at`,
			id, name, impl, string(optionsJSON), string(routesJSON), position,
			m["enabled"] != false, intOr(m["created_at"]), intOr(m["updated_at"]))
		if err != nil {
			return err
		}
		bump(stats["middleware"], existed)
	}
	return nil
}

// txQuery implements route.Query over the import transaction.
type txQuery struct{ tx *sql.Tx }

func (q *txQuery) RouteExists(name string) (bool, error) {
	return existsRow(q.tx, `SELECT enabled FROM route WHERE name = ?`, name)
}

func (q *txQuery) RouteEnabled(name string) (bool, error) {
	var enabled bool
	err := q.tx.QueryRow(`SELECT enabled FROM route WHERE name = ?`, name).Scan(&enabled)
	if err == sql.ErrNoRows {
		return false, nil
	}
	return enabled, err
}

func (q *txQuery) CredentialExists(id string) (bool, error) {
	return existsRow(q.tx, `SELECT enabled FROM credential WHERE id = ?`, id)
}

func (q *txQuery) AliasOwner(alias string) (string, bool, error) {
	var owner string
	err := q.tx.QueryRow(`SELECT route FROM route_alias WHERE alias = ?`, alias).Scan(&owner)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return owner, true, nil
}

func existsRow(tx *sql.Tx, query string, args ...any) (bool, error) {
	var one bool
	err := tx.QueryRow(query, args...).Scan(&one)
	if err == sql.ErrNoRows {
		return false, nil
	}
	return err == nil, err
}

// ---------------------------------------------------------------------------
// value helpers
// ---------------------------------------------------------------------------

func base64Std(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

func nowMS() int64 { return time.Now().UnixMilli() }

func headersObject(raw string) map[string]any {
	var pairs [][]string
	out := map[string]any{}
	if raw == "" || json.Unmarshal([]byte(raw), &pairs) != nil {
		return out
	}
	for _, pair := range pairs {
		if len(pair) == 2 {
			out[pair[0]] = pair[1]
		}
	}
	return out
}

func headersJSON(v any) string {
	switch m := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		pairs := make([][2]string, 0, len(keys))
		for _, k := range keys {
			if s, ok := m[k].(string); ok {
				pairs = append(pairs, [2]string{k, s})
			}
		}
		out, err := json.Marshal(pairs)
		if err != nil {
			return "[]"
		}
		return string(out)
	default:
		return "[]"
	}
}

func decodeObject(raw string) map[string]any {
	out, ok := decodeJSONValue(raw).(map[string]any)
	if !ok {
		return map[string]any{}
	}
	return out
}

func decodeAny(raw string, def any) any {
	if raw == "" {
		return def
	}
	out := decodeJSONValue(raw)
	if out == nil {
		return def
	}
	return out
}

// decodeJSONValue keeps integers integral: a stored "7" must come back as int64
// so it can be coerced into an integer setting, exactly like the Erlang decoder.
func decodeJSONValue(raw string) any {
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var out any
	if err := dec.Decode(&out); err != nil {
		return nil
	}
	return normalizeNumbers(out)
}

func normalizeNumbers(v any) any {
	switch x := v.(type) {
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return n
		}
		if f, err := x.Float64(); err == nil {
			return f
		}
		return nil
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, item := range x {
			out[k] = normalizeNumbers(item)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = normalizeNumbers(item)
		}
		return out
	default:
		return v
	}
}

func nullString(v sql.NullString) any {
	if !v.Valid {
		return nil
	}
	return v.String
}

func nullInt(v sql.NullInt64) any {
	if !v.Valid {
		return nil
	}
	return v.Int64
}

func nullFloat(v sql.NullFloat64) any {
	if !v.Valid {
		return nil
	}
	return v.Float64
}

func nullable(v any) any {
	if v == nil {
		return nil
	}
	if s, ok := v.(string); ok && s == "" {
		return nil
	}
	return v
}

func nullIntValue(v any) any {
	if v == nil {
		return nil
	}
	if n, ok := toInt(v); ok {
		return n
	}
	return nil
}

func nullFloatValue(v any) any {
	if v == nil {
		return nil
	}
	if f, ok := toFloat(v); ok {
		return f
	}
	return nil
}

func intOr(v any) int64 {
	if n, ok := toInt(v); ok {
		return n
	}
	return 0
}

func toInt(v any) (int64, bool) {
	switch x := v.(type) {
	case int:
		return int64(x), true
	case int64:
		return x, true
	case float64:
		if x != float64(int64(x)) {
			return 0, false
		}
		return int64(x), true
	case json.Number:
		n, err := x.Int64()
		return n, err == nil
	default:
		return 0, false
	}
}

func toFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	default:
		return 0, false
	}
}

func isVersion(v any) bool {
	n, ok := toInt(v)
	return ok && n == Version
}

func fmtValue(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64)
	case int64:
		return strconv.FormatInt(x, 10)
	case int:
		return strconv.Itoa(x)
	case nil:
		return "null"
	default:
		return fmt.Sprintf("%v", x)
	}
}

func stringList(v any) []string {
	items, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func allowedRoutes(v any) any {
	if s, ok := v.(string); ok && s == "all" {
		return "all"
	}
	return stringList(v)
}

func nonNilStrings(list []string) []string {
	if list == nil {
		return []string{}
	}
	return list
}

func wireTargets(targets []route.Target) []map[string]any {
	out := make([]map[string]any, 0, len(targets))
	for _, t := range targets {
		if t.Route != "" {
			out = append(out, map[string]any{
				"route":    t.Route,
				"weight":   t.Weight,
				"priority": t.Priority,
				"enabled":  t.Enabled,
			})
			continue
		}
		var ref any
		if t.ModelRef != nil {
			ref = []string{t.ModelRef[0], t.ModelRef[1]}
		}
		out = append(out, map[string]any{
			"credential":     t.Credential,
			"upstream_model": t.UpstreamModel,
			"model_ref":      ref,
			"weight":         t.Weight,
			"priority":       t.Priority,
			"enabled":        t.Enabled,
		})
	}
	return out
}

func scopeToMap(scopeType, a, b string) (map[string]any, bool) {
	switch scopeType {
	case "key":
		return map[string]any{"type": "key", "key_id": a}, true
	case "route":
		return map[string]any{"type": "route", "route": a}, true
	case "key_route":
		return map[string]any{"type": "key_route", "key_id": a, "route": b}, true
	case "user":
		return map[string]any{"type": "user", "user_id": a}, true
	case "tag":
		return map[string]any{"type": "tag", "tag": a}, true
	default:
		return nil, false
	}
}

func scopeFields(v any) (string, string, string, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return "", "", "", fail("Invalid field: scope")
	}
	scopeType, _ := m["type"].(string)
	switch scopeType {
	case "key":
		if id, ok := m["key_id"].(string); ok {
			return "key", id, "", nil
		}
	case "route":
		if r, ok := m["route"].(string); ok {
			return "route", r, "", nil
		}
	case "key_route":
		id, ok1 := m["key_id"].(string)
		r, ok2 := m["route"].(string)
		if ok1 && ok2 {
			return "key_route", id, r, nil
		}
	case "user":
		if id, ok := m["user_id"].(string); ok {
			return "user", id, "", nil
		}
	case "tag":
		if t, ok := m["tag"].(string); ok {
			if normalized := tags.Normalize([]string{t}); len(normalized) == 1 && normalized[0] == t {
				return "tag", t, "", nil
			}
		}
	}
	return "", "", "", fail("Invalid field: scope")
}
