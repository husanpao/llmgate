package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/husanpao/llmgate/internal/limits"
)

// Limits implements GET /api/limits.
func (a *API) Limits(w http.ResponseWriter, _ *http.Request) {
	items, err := a.limits.ListLimits()
	if err != nil {
		a.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, items)
}

// SetLimit implements PUT /api/limits.
func (a *API) SetLimit(w http.ResponseWriter, r *http.Request) {
	body, ok := a.readJSON(w, r)
	if !ok {
		return
	}
	raw, ok := body["scope"].(map[string]any)
	if !ok {
		badRequest(w, "Missing field: scope")
		return
	}
	scope, err := limits.ScopeFromMap(raw)
	if err != nil {
		a.limitError(w, err)
		return
	}
	if scope.Type != "key" && scope.Type != "route" && scope.Type != "key_route" {
		badRequest(w, "Invalid field: scope")
		return
	}
	limit, deleted, err := a.limits.SetLimit(scope, body)
	if err != nil {
		a.limitError(w, err)
		return
	}
	if deleted {
		writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
		return
	}
	writeJSON(w, http.StatusOK, limit)
}

// Budgets implements GET /api/budgets.
func (a *API) Budgets(w http.ResponseWriter, _ *http.Request) {
	items, err := a.limits.ListBudgets()
	if err != nil {
		a.internal(w, err)
		return
	}
	for _, item := range items {
		if inner, ok := item["status"].(map[string]any); ok {
			inner["spent_usd"] = budgetUSD(inner["spent_usd"])
		}
	}
	writeJSON(w, http.StatusOK, items)
}

// SetBudget implements PUT /api/budgets.
func (a *API) SetBudget(w http.ResponseWriter, r *http.Request) {
	body, ok := a.readJSON(w, r)
	if !ok {
		return
	}
	raw, ok := body["scope"].(map[string]any)
	if !ok {
		badRequest(w, "Missing field: scope")
		return
	}
	scope, err := limits.ScopeFromMap(raw)
	if err != nil {
		a.limitError(w, err)
		return
	}
	if scope.Type != "key" && scope.Type != "user" && scope.Type != "tag" {
		badRequest(w, "Invalid field: scope")
		return
	}
	status, deleted, err := a.limits.SetBudget(scope, body)
	if err != nil {
		a.limitError(w, err)
		return
	}
	if deleted {
		writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
		return
	}
	// PUT returns the flat budget status (lg_limits:budget_status/1): period,
	// max_usd, spent_usd and resets_at, without the scope/updated_at wrapper the
	// list endpoint carries. spent_usd keeps the reference's float encoding.
	if inner, ok := status["status"].(map[string]any); ok {
		inner["spent_usd"] = budgetUSD(inner["spent_usd"])
		writeJSON(w, http.StatusOK, inner)
		return
	}
	writeJSON(w, http.StatusOK, status)
}

// budgetUSD renders a USD amount as a JSON float so integral values keep the
// decimal point the reference encoder emits (0 -> 0.0).
func budgetUSD(v any) any {
	var f float64
	switch x := v.(type) {
	case float64:
		f = x
	case float32:
		f = float64(x)
	case int:
		f = float64(x)
	case int64:
		f = float64(x)
	case json.Number:
		parsed, err := x.Float64()
		if err != nil {
			return v
		}
		f = parsed
	default:
		return v
	}
	s := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.ContainsAny(s, ".eE") {
		s += ".0"
	}
	return json.Number(s)
}

// limitError renders limits.Error as the console envelope.
func (a *API) limitError(w http.ResponseWriter, err error) {
	var e *limits.Error
	if errors.As(err, &e) {
		badRequest(w, e.Error())
		return
	}
	a.internal(w, err)
}

// CatalogProviders implements GET /api/catalog/providers.
func (a *API) CatalogProviders(w http.ResponseWriter, _ *http.Request) {
	items, err := a.catalog.Providers()
	if err != nil {
		a.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, items)
}

// CatalogModels implements GET /api/catalog/models.
func (a *API) CatalogModels(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	items, err := a.catalog.Models(q.Get("provider"))
	if err != nil {
		a.internal(w, err)
		return
	}
	filtered := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if catalogMatches(item, q.Get("q"), q.Get("source")) {
			filtered = append(filtered, item)
		}
	}
	offset := queryIntValue(q.Get("offset"), 0)
	if offset < 0 {
		offset = 0
	}
	limit := queryIntValue(q.Get("limit"), 50)
	if limit < 1 {
		limit = 1
	}
	if limit > 500 {
		limit = 500
	}
	end := offset + limit
	if offset > len(filtered) {
		offset = len(filtered)
	}
	if end > len(filtered) {
		end = len(filtered)
	}
	writeJSON(w, http.StatusOK, map[string]any{"total": len(filtered), "items": filtered[offset:end]})
}

// CatalogModel implements GET /api/catalog/models/{provider}/{model}.
func (a *API) CatalogModel(w http.ResponseWriter, r *http.Request) {
	provider, model := catalogPath(r.URL.Path)
	info, ok, err := a.catalog.Model(provider, model)
	if err != nil {
		a.internal(w, err)
		return
	}
	if !ok {
		notFound(w)
		return
	}
	overlay, hasOverlay, err := a.catalog.Overlay(provider, model)
	if err != nil {
		a.internal(w, err)
		return
	}
	if !hasOverlay {
		overlay = nil
	}
	info["overlay"] = overlay
	writeJSON(w, http.StatusOK, info)
}

// PutCatalogModel implements PUT /api/catalog/models/{provider}/{model}.
func (a *API) PutCatalogModel(w http.ResponseWriter, r *http.Request) {
	if a.catalogBusy(w) {
		return
	}
	provider, model := catalogPath(r.URL.Path)
	body, ok := a.readJSON(w, r)
	if !ok {
		return
	}
	if err := a.catalog.PutOverlay(provider, model, body); err != nil {
		badRequest(w, err.Error())
		return
	}
	info, _, err := a.catalog.Model(provider, model)
	if err != nil {
		a.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, info)
}

// DeleteCatalogModel implements DELETE /api/catalog/models/{provider}/{model}.
func (a *API) DeleteCatalogModel(w http.ResponseWriter, r *http.Request) {
	provider, model := catalogPath(r.URL.Path)
	if err := a.catalog.DeleteOverlay(provider, model); err != nil {
		a.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// CatalogSyncStatus implements GET /api/catalog/sync.
func (a *API) CatalogSyncStatus(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, a.catalog.Status())
}

// CatalogSync implements POST /api/catalog/sync.
func (a *API) CatalogSync(w http.ResponseWriter, r *http.Request) {
	if a.catalogBusy(w) {
		return
	}
	stats, err := a.catalog.Sync(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, "sync_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, stats)
}

// CatalogImport implements POST /api/catalog/import.
func (a *API) CatalogImport(w http.ResponseWriter, r *http.Request) {
	if a.catalogBusy(w) {
		return
	}
	body, ok := a.readJSON(w, r)
	if !ok {
		return
	}
	valid := len(body) > 0
	for _, v := range body {
		p, ok := v.(map[string]any)
		if !ok {
			valid = false
			break
		}
		if _, ok := p["models"].(map[string]any); !ok {
			valid = false
			break
		}
	}
	if !valid {
		badRequest(w, "Not a models.dev api.json: every top-level value must be a provider with a models object")
		return
	}
	raw, err := json.Marshal(body)
	if err != nil {
		badRequest(w, "Invalid JSON body")
		return
	}
	stats, err := a.catalog.Import(r.Context(), raw)
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, stats)
}

func (a *API) catalogBusy(w http.ResponseWriter) bool {
	status := a.catalog.Status()
	if status["status"] == "running" {
		writeError(w, http.StatusConflict, "catalog_busy", "A catalog sync or import is already running")
		return true
	}
	return false
}

// Plans implements GET /api/plans.
func (a *API) Plans(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"plans":            a.plans.All(),
		"poll_interval_ms": a.cfg.Int("plan_poll_interval_ms"),
	})
}

// PlansRefresh implements POST /api/plans/refresh.
func (a *API) PlansRefresh(w http.ResponseWriter, r *http.Request) {
	a.plans.Refresh(refreshTargets(r))
	writeJSON(w, http.StatusOK, a.plans.All())
}

// Balances implements GET /api/balances.
func (a *API) Balances(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"balances":         a.balance.All(),
		"poll_interval_ms": a.cfg.Int("balance_poll_interval_ms"),
	})
}

// BalancesRefresh implements POST /api/balances/refresh.
func (a *API) BalancesRefresh(w http.ResponseWriter, r *http.Request) {
	a.balance.Refresh(refreshTargets(r))
	writeJSON(w, http.StatusOK, a.balance.All())
}

// RouteCapabilities implements GET /api/routes/{name}/capabilities.
func (a *API) RouteCapabilities(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSuffix(pathParam(r, "/api/routes/"), "/capabilities")
	out, ok := a.caps.Get(name)
	if !ok {
		notFound(w)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// LiveState implements GET /api/live/state.
func (a *API) LiveState(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, a.live.State(r.URL.Query().Get("route")))
}

func (a *API) planStatus(credID string) any {
	if a.plans == nil {
		return nil
	}
	for _, item := range a.plans.All() {
		if item["credential"] == credID {
			return item
		}
	}
	return nil
}

func (a *API) balanceStatus(credID string) any {
	if a.balance == nil {
		return nil
	}
	for _, item := range a.balance.All() {
		if item["credential"] == credID {
			return item
		}
	}
	return nil
}

func (a *API) balanceSuggest(baseURL string) any {
	if a.balance == nil {
		return nil
	}
	if v := a.balance.Suggest(baseURL); v != "" {
		return v
	}
	return nil
}

// LiveStream implements GET /api/live/stream (SSE).
func (a *API) LiveStream(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.Authenticate(w, r); !ok {
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "internal_error", "Streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	events, dropped, cancel := a.live.Subscribe()
	defer cancel()

	if !writeSSE(w, flusher, "state", a.live.State(r.URL.Query().Get("route"))) {
		return
	}
	keepalive := time.NewTicker(15 * time.Second)
	defer keepalive.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case ev, ok := <-events:
			if !ok {
				return
			}
			// Every subscriber renders its own payload: writing dropped/ts into
			// the shared event map races with the other connections.
			payload := make(map[string]any, len(ev.Data)+2)
			for k, v := range ev.Data {
				payload[k] = v
			}
			if n := dropped(); n > 0 {
				payload["dropped"] = n
			}
			payload["ts"] = ev.TS
			if !writeSSE(w, flusher, ev.Type, payload) {
				return
			}
		case <-keepalive.C:
			if _, err := w.Write([]byte(": keepalive\n\n")); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func writeSSE(w http.ResponseWriter, flusher http.Flusher, event string, payload map[string]any) bool {
	data, err := json.Marshal(payload)
	if err != nil {
		return false
	}
	if _, err := w.Write([]byte("event: " + event + "\ndata: ")); err != nil {
		return false
	}
	if _, err := w.Write(data); err != nil {
		return false
	}
	if _, err := w.Write([]byte("\n\n")); err != nil {
		return false
	}
	flusher.Flush()
	return true
}

func refreshTargets(r *http.Request) []string {
	body, err := readRawJSON(r)
	if err != nil {
		return nil
	}
	list, ok := body["credentials"].([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		if id, ok := item.(string); ok && id != "" {
			out = append(out, id)
		}
	}
	if len(out) == 0 {
		return nil
	}
	sort.Strings(out)
	return out
}

func readRawJSON(r *http.Request) (map[string]any, error) {
	var body map[string]any
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	dec.UseNumber()
	if err := dec.Decode(&body); err != nil {
		return nil, err
	}
	if body == nil {
		body = map[string]any{}
	}
	return body, nil
}

func catalogPath(path string) (string, string) {
	rest := strings.TrimPrefix(path, "/api/catalog/models/")
	provider, model, ok := strings.Cut(rest, "/")
	if !ok {
		return provider, ""
	}
	return provider, model
}

func catalogMatches(item map[string]any, text, source string) bool {
	if source != "" && item["source"] != source {
		return false
	}
	if text == "" {
		return true
	}
	needle := strings.ToLower(text)
	for _, field := range []string{"id", "name", "provider", "family"} {
		if v, ok := item[field].(string); ok && strings.Contains(strings.ToLower(v), needle) {
			return true
		}
	}
	return false
}

// queryIntValue parses a query value, ignoring invalid input (lg_api:int_qs/2).
func queryIntValue(raw string, fallback int) int {
	if raw == "" {
		return fallback
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return fallback
	}
	return n
}
