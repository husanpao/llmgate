package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/husanpao/llmgate/internal/alerts"
	"github.com/husanpao/llmgate/internal/backup"
	"github.com/husanpao/llmgate/internal/middleware"
	"github.com/husanpao/llmgate/internal/redact"
)

// ---------------------------------------------------------------- health ----

// AdminHealth implements GET /api/health.
func (a *API) AdminHealth(w http.ResponseWriter, _ *http.Request) {
	targets := []map[string]any{}
	probes := []map[string]any{}
	if a.health != nil {
		targets = a.health.Snapshot()
		probes = a.health.Probes()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"targets":           targets,
		"probes":            probes,
		"probe_interval_ms": a.cfg.Int("probe_interval_ms"),
	})
}

// HealthReset implements POST /api/health/reset.
func (a *API) HealthReset(w http.ResponseWriter, r *http.Request) {
	body, ok := a.readJSON(w, r)
	if !ok {
		return
	}
	cred, credOK := body["credential"].(string)
	model, modelOK := body["upstream_model"].(string)
	switch {
	case credOK && modelOK:
		if a.routesTable != nil {
			a.routesTable.Cooldown().Reset(cred, model)
		}
	case body["credential"] == nil && body["upstream_model"] == nil:
		if a.routesTable != nil {
			a.routesTable.Cooldown().Clear()
		}
	default:
		badRequest(w, "Invalid field: credential/upstream_model")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// HealthProbe implements POST /api/health/probe.
func (a *API) HealthProbe(w http.ResponseWriter, r *http.Request) {
	if a.health == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	body, ok := a.readJSON(w, r)
	if !ok {
		return
	}
	var which []string
	if list, ok := body["credentials"].([]any); ok {
		for _, item := range list {
			if id, ok := item.(string); ok {
				which = append(which, id)
			}
		}
	}
	writeJSON(w, http.StatusOK, a.health.ProbeNow(r.Context(), which))
}

// ---------------------------------------------------------------- unfit ----

// Unfit implements GET /api/unfit.
func (a *API) Unfit(w http.ResponseWriter, _ *http.Request) {
	names := map[string]string{}
	if a.credentials != nil {
		if list, err := a.credentials.List(); err == nil {
			for _, c := range list {
				names[c.ID] = c.Name
			}
		}
	}
	rows, err := a.db.SQLDB().Query(`SELECT credential_id, upstream_model, feature, message, learned_at
		FROM unfit ORDER BY learned_at DESC`)
	if err != nil {
		a.internal(w, err)
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var cred, model, feature, message string
		var learned int64
		if err := rows.Scan(&cred, &model, &feature, &message, &learned); err != nil {
			a.internal(w, err)
			return
		}
		name := names[cred]
		if name == "" {
			name = cred
		}
		out = append(out, map[string]any{
			"credential": cred, "credential_name": name, "upstream_model": model,
			"feature": feature, "message": message, "learned_at": learned,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

// UnfitForget implements POST /api/unfit/forget.
func (a *API) UnfitForget(w http.ResponseWriter, r *http.Request) {
	body, ok := a.readJSON(w, r)
	if !ok {
		return
	}
	cred, credOK := body["credential"].(string)
	model, modelOK := body["upstream_model"].(string)
	feature, featureOK := body["feature"].(string)
	if !credOK || !modelOK || !featureOK {
		if _, err := a.db.SQLDB().Exec(`DELETE FROM unfit`); err != nil {
			a.internal(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	valid := map[string]bool{
		"temperature": true, "top_p": true, "thinking_off": true, "enable_thinking_sync": true,
		"prefill": true, "output_config": true, "json_schema": true, "forced_tool": true,
		"bare_reasoning": true,
	}
	if !valid[feature] {
		badRequest(w, "Invalid field: feature")
		return
	}
	if _, err := a.db.SQLDB().Exec(`DELETE FROM unfit WHERE credential_id = ? AND upstream_model = ? AND feature = ?`,
		cred, model, feature); err != nil {
		a.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ---------------------------------------------------------------- backups ---

// Backups implements GET /api/backups.
func (a *API) Backups(w http.ResponseWriter, _ *http.Request) {
	list := []map[string]any{}
	var status any
	enabled := false
	if a.backups != nil {
		list = a.backups.List()
		status = a.backups.Status()
		enabled = a.backups.Enabled()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"backups": list, "status": status, "enabled": enabled,
	})
}

// BackupRun implements POST /api/backups.
func (a *API) BackupRun(w http.ResponseWriter, _ *http.Request) {
	if a.backups == nil {
		badRequest(w, "Backups are not available")
		return
	}
	info, err := a.backups.Run()
	if err != nil {
		badRequest(w, backup.Message(err))
		return
	}
	writeJSON(w, http.StatusOK, info)
}

// BackupDelete implements DELETE /api/backups/{name}.
func (a *API) BackupDelete(w http.ResponseWriter, r *http.Request) {
	name := pathParam(r, "/api/backups/")
	if a.backups == nil {
		badRequest(w, "Backups are not available")
		return
	}
	if err := a.backups.Delete(name); err != nil {
		badRequest(w, backup.Message(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ---------------------------------------------------------------- alerts ----

// AlertChannels implements GET /api/alerts/channels.
func (a *API) AlertChannels(w http.ResponseWriter, _ *http.Request) {
	channels, err := a.alerts.Channels()
	if err != nil {
		a.internal(w, err)
		return
	}
	out := make([]map[string]any, 0, len(channels))
	for _, c := range channels {
		out = append(out, a.alerts.ChannelToMap(c))
	}
	writeJSON(w, http.StatusOK, out)
}

// AlertChannelCreate implements POST /api/alerts/channels.
func (a *API) AlertChannelCreate(w http.ResponseWriter, r *http.Request) {
	body, ok := a.readJSON(w, r)
	if !ok {
		return
	}
	c, err := a.alerts.CreateChannel(body)
	if err != nil {
		a.alertError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, a.alerts.ChannelToMap(c))
}

// AlertChannelUpdate implements PUT /api/alerts/channels/{id}.
func (a *API) AlertChannelUpdate(w http.ResponseWriter, r *http.Request) {
	id := pathParam(r, "/api/alerts/channels/")
	body, ok := a.readJSON(w, r)
	if !ok {
		return
	}
	c, err := a.alerts.UpdateChannel(id, body)
	if err != nil {
		a.alertError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, a.alerts.ChannelToMap(c))
}

// AlertChannelDelete implements DELETE /api/alerts/channels/{id}.
func (a *API) AlertChannelDelete(w http.ResponseWriter, r *http.Request) {
	id := pathParam(r, "/api/alerts/channels/")
	if err := a.alerts.DeleteChannel(id); err != nil {
		if errors.Is(err, alerts.ErrNotFound) {
			notFound(w)
			return
		}
		a.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// AlertChannelTest implements POST /api/alerts/channels/{id}/test.
func (a *API) AlertChannelTest(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSuffix(pathParam(r, "/api/alerts/channels/"), "/test")
	ok, message, err := a.alerts.TestChannel(id)
	switch {
	case errors.Is(err, alerts.ErrNotFound):
		notFound(w)
		return
	case err != nil:
		a.internal(w, err)
		return
	case !ok:
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": message})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// AlertRules implements GET /api/alerts/rules.
func (a *API) AlertRules(w http.ResponseWriter, _ *http.Request) {
	rules, err := a.alerts.Rules()
	if err != nil {
		a.internal(w, err)
		return
	}
	out := make([]map[string]any, 0, len(rules))
	for _, rule := range rules {
		out = append(out, alerts.RuleToMap(rule))
	}
	writeJSON(w, http.StatusOK, out)
}

// AlertRuleCreate implements POST /api/alerts/rules.
func (a *API) AlertRuleCreate(w http.ResponseWriter, r *http.Request) {
	body, ok := a.readJSON(w, r)
	if !ok {
		return
	}
	rule, err := a.alerts.CreateRule(body)
	if err != nil {
		a.alertError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, alerts.RuleToMap(rule))
}

// AlertRuleUpdate implements PUT /api/alerts/rules/{id}.
func (a *API) AlertRuleUpdate(w http.ResponseWriter, r *http.Request) {
	id := pathParam(r, "/api/alerts/rules/")
	body, ok := a.readJSON(w, r)
	if !ok {
		return
	}
	rule, err := a.alerts.UpdateRule(id, body)
	if err != nil {
		a.alertError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, alerts.RuleToMap(rule))
}

// AlertRuleDelete implements DELETE /api/alerts/rules/{id}.
func (a *API) AlertRuleDelete(w http.ResponseWriter, r *http.Request) {
	id := pathParam(r, "/api/alerts/rules/")
	if err := a.alerts.DeleteRule(id); err != nil {
		if errors.Is(err, alerts.ErrNotFound) {
			notFound(w)
			return
		}
		a.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// AlertHistory implements GET /api/alerts/history.
func (a *API) AlertHistory(w http.ResponseWriter, r *http.Request) {
	limit := int(queryInt(r, "limit"))
	items, err := a.alerts.History(limit)
	if err != nil {
		a.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, items)
}

func (a *API) alertError(w http.ResponseWriter, err error) {
	if errors.Is(err, alerts.ErrNotFound) {
		notFound(w)
		return
	}
	var e *alerts.Error
	if errors.As(err, &e) {
		badRequest(w, e.Error())
		return
	}
	a.internal(w, err)
}

// ------------------------------------------------------------ middleware ----

// MiddlewareList implements GET /api/middleware.
func (a *API) MiddlewareList(w http.ResponseWriter, r *http.Request) {
	items, err := a.middleware.List()
	if err != nil {
		a.internal(w, err)
		return
	}
	stats := a.middleware.Stats()
	out := make([]map[string]any, 0, len(items))
	for _, it := range items {
		item := middleware.ToMap(it)
		item["stats"] = stats[it.ID]
		item["missing_impl"] = !middleware.Exists(it.Impl)
		item["hooks"] = middleware.HooksFor(it.Impl, it.Options)
		out = append(out, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items":      out,
		"impls":      middleware.ImplInfo(lang(r)),
		"plugin_dir": a.middleware.PluginDir(),
	})
}

// MiddlewareCreate implements POST /api/middleware.
func (a *API) MiddlewareCreate(w http.ResponseWriter, r *http.Request) {
	body, ok := a.readJSON(w, r)
	if !ok {
		return
	}
	it, err := a.middleware.Create(body)
	if err != nil {
		a.middlewareError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, middleware.ToMap(it))
}

// MiddlewareUpdate implements PUT /api/middleware/{id}.
func (a *API) MiddlewareUpdate(w http.ResponseWriter, r *http.Request) {
	id := pathParam(r, "/api/middleware/")
	body, ok := a.readJSON(w, r)
	if !ok {
		return
	}
	it, err := a.middleware.Update(id, body)
	if err != nil {
		a.middlewareError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, middleware.ToMap(it))
}

// MiddlewareDelete implements DELETE /api/middleware/{id}.
func (a *API) MiddlewareDelete(w http.ResponseWriter, r *http.Request) {
	id := pathParam(r, "/api/middleware/")
	if err := a.middleware.Delete(id); err != nil {
		if errors.Is(err, middleware.ErrNotFound) {
			notFound(w)
			return
		}
		a.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// MiddlewareRescan implements POST /api/middleware/plugins/rescan.
func (a *API) MiddlewareRescan(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, a.middleware.Rescan())
}

// MiddlewareTest implements POST /api/middleware/test.
func (a *API) MiddlewareTest(w http.ResponseWriter, r *http.Request) {
	body, ok := a.readJSON(w, r)
	if !ok {
		return
	}
	impl := body["impl"]
	options, hasOptions := body["options"].(map[string]any)
	sample, sampleOK := body["body"].(map[string]any)
	implName, implOK := impl.(string)
	if !implOK || !sampleOK {
		badRequest(w, "Missing field: impl, options, body")
		return
	}
	format := "openai"
	if v, ok := body["format"].(string); ok {
		format = v
	}
	if format != "openai" && format != "anthropic" && format != "responses" {
		badRequest(w, "Invalid field: format")
		return
	}
	if !hasOptions {
		options = map[string]any{}
	}
	out, err := a.middleware.Test(implName, options, sample, format)
	if err != nil {
		var e *middleware.Error
		if errors.As(err, &e) {
			badRequest(w, e.Error())
			return
		}
		badRequest(w, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *API) middlewareError(w http.ResponseWriter, err error) {
	if errors.Is(err, middleware.ErrNotFound) {
		notFound(w)
		return
	}
	var e *middleware.Error
	if errors.As(err, &e) {
		badRequest(w, e.Error())
		return
	}
	a.internal(w, err)
}

// ---------------------------------------------------------------- redact ----

// RedactConfig implements GET/PUT /api/redact/config.
func (a *API) RedactConfig(w http.ResponseWriter, _ *http.Request) {
	source, cfg := a.redact.Get()
	writeJSON(w, http.StatusOK, redactConfigOut(source, cfg))
}

// RedactConfigSave implements PUT /api/redact/config.
func (a *API) RedactConfigSave(w http.ResponseWriter, r *http.Request) {
	body, ok := a.readJSON(w, r)
	if !ok {
		return
	}
	normalized, err := a.redact.Save(body)
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, redactConfigOut("saved", normalized))
}

func redactConfigOut(source string, cfg map[string]any) map[string]any {
	return map[string]any{
		"source":           source,
		"config":           cfg,
		"types":            redact.Types(cfg),
		"max_custom_types": redact.MaxCustomTypes,
		"slm_enabled":      false,
	}
}

// RedactTypes implements GET /api/redact/types.
func (a *API) RedactTypes(w http.ResponseWriter, _ *http.Request) {
	_, cfg := a.redact.Get()
	writeJSON(w, http.StatusOK, redact.Types(cfg))
}

// RedactSummary implements GET /api/redact/summary.
func (a *API) RedactSummary(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if flow := q.Get("flow_to"); flow != "" && flow != "credential" && flow != "model" {
		badRequest(w, "flow_to must be credential or model")
		return
	}
	query := redact.SummaryQuery{FlowTo: q.Get("flow_to")}
	query.From = optionalInt(q.Get("from"))
	query.To = optionalInt(q.Get("to"))
	writeJSON(w, http.StatusOK, redact.Summary(a.db, query))
}

// RedactRequests implements GET /api/redact/requests.
func (a *API) RedactRequests(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	group := q.Get("group")
	if group != "" {
		valid := map[string]bool{"secret": true, "pii": true, "network": true, "custom": true, "model": true}
		if !valid[group] {
			badRequest(w, "group must be secret, pii, network, custom or model")
			return
		}
	}
	query := redact.RequestsQuery{
		From: optionalInt(q.Get("from")), To: optionalInt(q.Get("to")),
		Group: group, Limit: int(queryInt(r, "limit")), Cursor: q.Get("cursor"),
		KeyID: q.Get("key_id"), Credential: q.Get("credential"),
		UpstreamModel: q.Get("upstream_model"),
	}
	writeJSON(w, http.StatusOK, redact.Requests(a.db, query))
}

// RedactValues implements GET /api/redact/values.
func (a *API) RedactValues(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	writeJSON(w, http.StatusOK, redact.Values(a.db, redact.ValuesQuery{
		Kind: q.Get("kind"), Q: q.Get("q"), Cursor: q.Get("cursor"), Limit: int(queryInt(r, "limit")),
	}))
}

// RedactPreview implements POST /api/redact/preview.
func (a *API) RedactPreview(w http.ResponseWriter, r *http.Request) {
	body, ok := a.readJSON(w, r)
	if !ok {
		return
	}
	text, ok := body["text"].(string)
	if !ok || len(text) > 102400 {
		badRequest(w, "text must be a string of at most 100 KB")
		return
	}
	var cfg map[string]any
	if raw, present := body["config"]; present && raw != nil {
		m, ok := raw.(map[string]any)
		if !ok {
			badRequest(w, "redaction config must be a JSON object")
			return
		}
		normalized, err := redact.Validate(m)
		if err != nil {
			badRequest(w, err.Error())
			return
		}
		cfg = normalized
	} else {
		_, cfg = a.redact.Get()
	}
	engine := redact.Build(cfg)
	result := engine.RunPreview(text)
	writeJSON(w, http.StatusOK, map[string]any{
		"segments": result.Segments,
		"masked":   result.Masked,
		"restored": result.Restored,
		"stats":    result.Stats.Map(),
	})
}

func optionalInt(raw string) *int64 {
	if raw == "" {
		return nil
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return nil
	}
	return &n
}

var _ = json.Marshal
