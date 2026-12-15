// Package cache stores cached upstream responses for routes with a positive
// cache_ttl_s option (lg_store:cache_get/1 and cache_put/3).
package cache

import (
	"database/sql"
	"encoding/json"
	"time"
)

// Entry is one cached response. Body is the client-facing payload before the
// per-request redaction restore; Cost is what the original request paid, used as
// saved_usd on a hit. Credential and UpstreamModel are restored into the hit
// outcome, exactly like the reference cache entry.
type Entry struct {
	Body          []byte
	Cost          float64
	Credential    string
	UpstreamModel string
	FinishReason  string
	Status        int
	Text          string
}

// Store reads and writes the response cache.
type Store struct{ db *sql.DB }

// New builds a cache over the runtime database.
func New(db *sql.DB) *Store { return &Store{db: db} }

// Get returns the entry when it exists and has not expired. Any read failure is
// a miss, matching the reference hot path (a restarting store must not fail
// requests).
func (s *Store) Get(key string) (Entry, bool) {
	if s == nil || s.db == nil {
		return Entry{}, false
	}
	var body []byte
	var raw string
	var expires int64
	err := s.db.QueryRow(
		`SELECT body, result, expires_at FROM response_cache WHERE key = ?`, key).
		Scan(&body, &raw, &expires)
	if err != nil || expires <= time.Now().UnixMilli() {
		return Entry{}, false
	}
	var meta struct {
		Cost          float64 `json:"cost"`
		Credential    string  `json:"credential"`
		UpstreamModel string  `json:"upstream_model"`
		FinishReason  string  `json:"finish_reason"`
		Status        int     `json:"status"`
		Text          string  `json:"text"`
	}
	if err := json.Unmarshal([]byte(raw), &meta); err != nil {
		return Entry{}, false
	}
	return Entry{
		Body: body, Cost: meta.Cost, Credential: meta.Credential,
		UpstreamModel: meta.UpstreamModel, FinishReason: meta.FinishReason,
		Status: meta.Status, Text: meta.Text,
	}, true
}

// Put stores one entry for ttl seconds. A write failure is ignored: the cache is
// an optimisation and must never fail the request.
func (s *Store) Put(key string, ttl time.Duration, e Entry) {
	if s == nil || s.db == nil || ttl <= 0 {
		return
	}
	meta, err := json.Marshal(map[string]any{
		"cost": e.Cost, "credential": e.Credential, "upstream_model": e.UpstreamModel,
		"finish_reason": e.FinishReason, "status": e.Status, "text": e.Text,
	})
	if err != nil {
		return
	}
	_, _ = s.db.Exec(
		`INSERT INTO response_cache (key, body, result, expires_at) VALUES (?, ?, ?, ?)
		 ON CONFLICT(key) DO UPDATE SET body = excluded.body, result = excluded.result,
		     expires_at = excluded.expires_at`,
		key, e.Body, string(meta), time.Now().UnixMilli()+ttl.Milliseconds())
}

// Purge deletes expired rows.
func (s *Store) Purge() int64 {
	if s == nil || s.db == nil {
		return 0
	}
	res, err := s.db.Exec(`DELETE FROM response_cache WHERE expires_at <= ?`, time.Now().UnixMilli())
	if err != nil {
		return 0
	}
	n, _ := res.RowsAffected()
	return n
}
