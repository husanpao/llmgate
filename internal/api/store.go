package api

import "net/http"

// StoreStatus implements GET /api/store: per-cask key counts plus the last
// cleanup result.
func (a *API) StoreStatus(w http.ResponseWriter, _ *http.Request) {
	casks, err := a.logs.Status()
	if err != nil {
		a.internal(w, err)
		return
	}
	cleanup := a.logs.CleanupStatus()
	if cleanup == nil {
		cleanup = a.cleanupDefaults()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"casks":   casks,
		"cleanup": cleanup,
	})
}

// cleanupDefaults renders the janitor status before its first run, so the
// console always sees the same object shape (lg_store_janitor:status/0).
func (a *API) cleanupDefaults() map[string]any {
	return map[string]any{
		"index": int64(0), "at": int64(0), "cache": int64(0), "usage": int64(0),
		"merged": []string{}, "log_retention_days": a.cfg.Int("log_retention_days"),
		"usage_retention_days": a.cfg.Int("usage_retention_days"),
		"sessions":             int64(0), "duration_ms": int64(0), "responses": int64(0),
		"alerts": int64(0), "redact_values": int64(0), "redact_over_limit": int64(0),
		"migration": map[string]any{
			"cache": int64(0), "responses": int64(0), "logs": int64(0), "usage_hours": int64(0),
		},
		"logs": int64(0),
	}
}

// StoreCleanup implements POST /api/store/cleanup.
func (a *API) StoreCleanup(w http.ResponseWriter, _ *http.Request) {
	result, err := a.logs.RunCleanup(a.cfg.Int("log_retention_days"), a.cfg.Int("usage_retention_days"))
	if err != nil {
		a.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}
