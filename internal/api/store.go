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
	writeJSON(w, http.StatusOK, map[string]any{
		"casks":   casks,
		"cleanup": a.logs.CleanupStatus(),
	})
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
