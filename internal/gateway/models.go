package gateway

import (
	"net/http"
	"time"

	"github.com/husanpao/llmgate/internal/routing"
)

// Models serves /v1/models: the route names the presented key may call.
// An anthropic-version header selects the Anthropic listing shape.
func (h *Handler) Models(w http.ResponseWriter, r *http.Request) {
	f := FormatOpenAI
	if r.Header.Get("anthropic-version") != "" {
		f = FormatAnthropic
	}
	key, apiErr := h.authenticate(r)
	if apiErr != nil {
		apiErr.Message = "Invalid API key"
		w.Header().Set("content-type", "application/json")
		w.WriteHeader(apiErr.Status)
		_, _ = w.Write(renderError(f, apiErr))
		return
	}
	names, err := h.routes.Models(key)
	if err != nil {
		h.log.Error("listing models failed", "error", err)
		w.Header().Set("content-type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write(renderError(f, &APIError{Status: 500, Type: "api_error", Message: "Internal server error"}))
		return
	}
	body := mustEncode(renderModels(f, names, h.routes))
	w.Header().Set("content-type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

func renderModels(f Format, names []string, table *routing.Table) map[string]any {
	if f == FormatAnthropic {
		data := make([]any, 0, len(names))
		for _, name := range names {
			created := int64(0)
			if r, ok := table.Route(name); ok {
				created = r.CreatedAt
			}
			data = append(data, map[string]any{
				"type": "model", "id": name, "display_name": name,
				"created_at": iso8601(created),
			})
		}
		var first, last any
		if len(names) > 0 {
			first = names[0]
			last = names[len(names)-1]
		}
		return map[string]any{"data": data, "has_more": false, "first_id": first, "last_id": last}
	}
	data := make([]any, 0, len(names))
	for _, name := range names {
		created := int64(0)
		if r, ok := table.Route(name); ok {
			created = r.CreatedAt
		}
		data = append(data, map[string]any{
			"id": name, "object": "model", "created": created / 1000, "owned_by": "litegate",
		})
	}
	return map[string]any{"object": "list", "data": data}
}

// iso8601 renders the millisecond timestamp the Anthropic listing uses
// (calendar:system_time_to_rfc3339 with millisecond precision and Z offset).
func iso8601(ms int64) string {
	return time.UnixMilli(ms).UTC().Format("2006-01-02T15:04:05.000Z")
}
