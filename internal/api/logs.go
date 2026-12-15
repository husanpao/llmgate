package api

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/husanpao/llmgate/internal/store"
	"github.com/husanpao/llmgate/internal/store/logs"
)

// ListLogs implements GET /api/logs.
func (a *API) ListLogs(w http.ResponseWriter, r *http.Request) {
	user, _ := UserFrom(r.Context())
	q := logs.LogQuery{
		From:       queryInt(r, "from"),
		To:         queryInt(r, "to"),
		Limit:      int(queryInt(r, "limit")),
		Cursor:     r.URL.Query().Get("cursor"),
		KeyID:      r.URL.Query().Get("key_id"),
		Route:      r.URL.Query().Get("route"),
		UserID:     r.URL.Query().Get("user_id"),
		Tag:        r.URL.Query().Get("tag"),
		Client:     r.URL.Query().Get("client"),
		Session:    r.URL.Query().Get("session"),
		Credential: r.URL.Query().Get("credential"),
		Upstream:   r.URL.Query().Get("upstream_model"),
		Query:      r.URL.Query().Get("q"),
		ErrorsOnly: r.URL.Query().Get("errors_only") == "true",
	}
	if user.Role != "admin" {
		q.UserID = user.ID
	}
	page, err := a.logs.Logs(q)
	if err != nil {
		a.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items":       cleanList(page.Items),
		"next_cursor": page.NextCursor,
	})
}

// GetLog implements GET /api/logs/{id}: the log, its recorded conversation and
// the narration lines the console highlights.
func (a *API) GetLog(w http.ResponseWriter, r *http.Request) {
	user, _ := UserFrom(r.Context())
	id := pathParam(r, "/api/logs/")
	log, found, err := a.logs.Log(id)
	if err != nil {
		a.internal(w, err)
		return
	}
	if !found || !visible(log, user) {
		notFound(w)
		return
	}
	msgs, ok, err := a.logs.Messages(id)
	if err != nil {
		a.internal(w, err)
		return
	}
	var messages any
	if ok {
		messages = msgs
	}
	out := make(map[string]any, len(log)+2)
	for k, v := range log {
		out[k] = v
	}
	out["messages"] = messages
	// Narration is generated from the log fields by lg_narrate; the console
	// renders an empty list when there is nothing to say.
	out["narrative"] = []any{}
	writeJSON(w, http.StatusOK, out)
}

// ListSessions implements GET /api/sessions.
func (a *API) ListSessions(w http.ResponseWriter, r *http.Request) {
	user, _ := UserFrom(r.Context())
	q := logs.LogQuery{
		From:   queryInt(r, "from"),
		To:     queryInt(r, "to"),
		Limit:  int(queryInt(r, "limit")),
		Cursor: r.URL.Query().Get("cursor"),
		KeyID:  r.URL.Query().Get("key_id"),
		UserID: r.URL.Query().Get("user_id"),
		Client: r.URL.Query().Get("client"),
	}
	if user.Role != "admin" {
		q.UserID = user.ID
	}
	page, err := a.logs.Sessions(q)
	if err != nil {
		a.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items":       cleanList(page.Items),
		"next_cursor": page.NextCursor,
	})
}

// GetSession implements GET /api/sessions/{id}: the summary plus the requests of
// the session, oldest first.
func (a *API) GetSession(w http.ResponseWriter, r *http.Request) {
	user, _ := UserFrom(r.Context())
	id := pathParam(r, "/api/sessions/")
	session, found, err := a.logs.Session(id)
	if err != nil {
		a.internal(w, err)
		return
	}
	if !found || !visible(session, user) {
		notFound(w)
		return
	}
	page, err := a.logs.Logs(logs.LogQuery{Session: id, Limit: 500, UserID: scopeUserID(user, "")})
	if err != nil {
		a.internal(w, err)
		return
	}
	list := make([]map[string]any, 0, len(page.Items))
	for i := len(page.Items) - 1; i >= 0; i-- {
		item := page.Items[i]
		item["narrative"] = []any{}
		list = append(list, item)
	}
	out := make(map[string]any, len(session)+2)
	for k, v := range session {
		out[k] = v
	}
	out["logs"] = list
	out["truncated"] = page.NextCursor != nil
	writeJSON(w, http.StatusOK, out)
}

// Usage implements GET /api/usage.
func (a *API) Usage(w http.ResponseWriter, r *http.Request) {
	user, _ := UserFrom(r.Context())
	q := logs.UsageQuery{
		From:   queryInt(r, "from"),
		To:     queryInt(r, "to"),
		KeyID:  r.URL.Query().Get("key_id"),
		Route:  r.URL.Query().Get("route"),
		UserID: r.URL.Query().Get("user_id"),
		Tag:    r.URL.Query().Get("tag"),
		Client: r.URL.Query().Get("client"),
	}
	if user.Role != "admin" {
		q.UserID = user.ID
	}
	if raw := r.URL.Query().Get("group_by"); raw != "" {
		parts := strings.Split(raw, ",")
		groups := make([]string, 0, len(parts))
		for _, part := range parts {
			if part == "" {
				continue
			}
			if !validGroup(part) {
				badRequest(w, "Invalid field: group_by: "+part)
				return
			}
			groups = append(groups, part)
		}
		q.GroupBy = groups
	}
	rows, err := a.logs.Usage(q)
	if err != nil {
		a.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rows)
}

var validGroups = map[string]bool{
	"hour": true, "day": true, "key_id": true, "user_id": true,
	"route": true, "credential": true, "model": true, "tag": true, "client": true,
}

func validGroup(v string) bool { return validGroups[v] }

// Overview implements GET /api/overview.
func (a *API) Overview(w http.ResponseWriter, r *http.Request) {
	user, _ := UserFrom(r.Context())
	now := nowMS()
	scope := func(q logs.UsageQuery) logs.UsageQuery {
		if user.Role != "admin" {
			q.UserID = user.ID
		}
		return q
	}
	day, err := a.logs.Usage(scope(logs.UsageQuery{From: now - 86400000, To: now + 1}))
	if err != nil {
		a.internal(w, err)
		return
	}
	hourly, err := a.logs.Usage(scope(logs.UsageQuery{From: now - 15*86400000, To: now + 1,
		GroupBy: []string{"hour"}}))
	if err != nil {
		a.internal(w, err)
		return
	}
	usage24h := map[string]any{}
	if len(day) > 0 {
		usage24h = day[0]
	}
	out := map[string]any{
		"usage_24h": usage24h,
		"hourly":    hourly,
	}
	if user.Role == "admin" {
		counts, err := a.counts()
		if err != nil {
			a.internal(w, err)
			return
		}
		out["counts"] = counts
		// The catalog synchroniser lands with the catalog milestone; the console
		// treats a missing status as "never synced".
		out["catalog_sync"] = nil
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *API) counts() (map[string]any, error) {
	tables := map[string]string{
		"routes": "route", "credentials": "credential", "keys": "api_key",
		"catalog_models": "catalog_model",
	}
	out := map[string]any{}
	for name, table := range tables {
		var n int64
		if err := a.db.SQLDB().QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
			return nil, err
		}
		out[name] = n
	}
	return out, nil
}

// visible mirrors lg_api:visible/2: users only see their own records.
func visible(record map[string]any, user store.User) bool {
	if user.Role == "admin" {
		return true
	}
	id, _ := record["user_id"].(string)
	return id == user.ID
}

func scopeUserID(user store.User, requested string) string {
	if user.Role == "admin" {
		return requested
	}
	return user.ID
}

// queryInt reads an integer query parameter, returning 0 for absent or invalid
// values (lg_api:int_qs/2).
func queryInt(r *http.Request, key string) int64 {
	raw := r.URL.Query().Get(key)
	if raw == "" {
		return 0
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0
	}
	return n
}

func cleanList(items []map[string]any) []map[string]any {
	if items == nil {
		return []map[string]any{}
	}
	return items
}
