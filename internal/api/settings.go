package api

import (
	"net/http"

	"github.com/husanpao/llmgate/internal/config"
)

// Settings implements GET /api/settings.
func (a *API) Settings(w http.ResponseWriter, _ *http.Request) {
	entries := a.cfg.All()
	out := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		out = append(out, a.settingOut(e))
	}
	writeJSON(w, http.StatusOK, out)
}

// UpdateSetting implements PUT /api/settings/{key}. A missing or null value
// removes the runtime setting so the key falls back to the lower layers.
func (a *API) UpdateSetting(w http.ResponseWriter, r *http.Request) {
	key := pathParam(r, "/api/settings/")
	if _, known := a.cfg.Spec(key); !known || config.IsReadOnlyKey(key) {
		notFound(w)
		return
	}
	body, ok := a.readJSON(w, r)
	if !ok {
		return
	}
	raw, present := body["value"]
	if !present || raw == nil {
		if err := a.cfg.Unset(key); err != nil {
			a.fail(w, err)
			return
		}
	} else {
		value, err := a.cfg.Coerce(key, raw)
		if err != nil {
			badRequest(w, "Invalid field: value")
			return
		}
		if key == "console_auth" {
			if enabled, _ := value.(bool); enabled && !a.auth.HasEnabledAdmin() {
				badRequest(w, "Create an enabled admin user before enabling console login")
				return
			}
		}
		if err := a.cfg.Set(key, value); err != nil {
			a.fail(w, err)
			return
		}
	}
	value, source := a.cfg.Lookup(key)
	writeJSON(w, http.StatusOK, a.settingOut(config.Entry{Key: key, Value: value, Source: source}))
}

func (a *API) settingOut(e config.Entry) map[string]any {
	def := any(nil)
	if spec, ok := a.cfg.Spec(e.Key); ok {
		def = spec.Default
	}
	return map[string]any{
		"key":      e.Key,
		"value":    e.Value,
		"source":   string(e.Source),
		"default":  def,
		"editable": !config.IsReadOnlyKey(e.Key),
		"restart":  config.IsRestartKey(e.Key),
	}
}
