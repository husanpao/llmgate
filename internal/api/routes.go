package api

import (
	"errors"
	"github.com/husanpao/llmgate/internal/limits"
	"net/http"
	"strings"

	"github.com/husanpao/llmgate/internal/route"
	"github.com/husanpao/llmgate/internal/routeadmin"
	"github.com/husanpao/llmgate/internal/store/sqlite"
)

// ListRoutes implements GET /api/routes. The embedded limit fields are null /
// empty until the limits milestone stores them.
func (a *API) ListRoutes(w http.ResponseWriter, _ *http.Request) {
	routes, err := a.routes.List()
	if err != nil {
		a.internal(w, err)
		return
	}
	out := make([]map[string]any, 0, len(routes))
	for _, r := range routes {
		m := route.ToMap(r)
		m["limit"] = nil
		m["key_limits"] = []any{}
		if a.limits != nil {
			if limit, ok, err := a.limits.LimitFields(limits.Scope{Type: "route", Route: r.Name}); err == nil && ok {
				m["limit"] = limit
			}
			keyLimits, err := a.limits.KeyLimits(r.Name)
			if err != nil {
				a.internal(w, err)
				return
			}
			m["key_limits"] = keyLimits
		}
		out = append(out, m)
	}
	writeJSON(w, http.StatusOK, out)
}

// CreateRoute implements POST /api/routes.
func (a *API) CreateRoute(w http.ResponseWriter, r *http.Request) {
	body, ok := a.readJSON(w, r)
	if !ok {
		return
	}
	created, err := a.routes.Create(body)
	if err != nil {
		a.routeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, route.ToMap(created))
}

// GetRoute implements GET /api/routes/{name}.
func (a *API) GetRoute(w http.ResponseWriter, r *http.Request) {
	got, err := a.routes.Get(pathParam(r, "/api/routes/"))
	if err != nil {
		a.routeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, route.ToMap(got))
}

// UpdateRoute implements PUT /api/routes/{name}.
func (a *API) UpdateRoute(w http.ResponseWriter, r *http.Request) {
	body, ok := a.readJSON(w, r)
	if !ok {
		return
	}
	updated, err := a.routes.Update(pathParam(r, "/api/routes/"), body)
	if err != nil {
		a.routeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, route.ToMap(updated))
}

// DeleteRoute implements DELETE /api/routes/{name}.
func (a *API) DeleteRoute(w http.ResponseWriter, r *http.Request) {
	name := pathParam(r, "/api/routes/")
	if err := a.routes.Delete(name); err != nil {
		a.routeError(w, r, err)
		return
	}
	if a.limits != nil {
		if err := a.limits.PurgeRoute(name); err != nil {
			a.internal(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// routeError maps a route failure to the console envelope, using the same
// messages as lg_api:describe/2.
func (a *API) routeError(w http.ResponseWriter, r *http.Request, err error) {
	var invalid *route.Error
	if errors.As(err, &invalid) {
		message := invalid.Msg
		if len(invalid.Unknown) > 0 {
			message = unknownFieldsMessage(invalid.Unknown, lang(r))
		}
		badRequest(w, message)
		return
	}
	var used *routeadmin.InUseError
	if errors.As(err, &used) {
		badRequest(w, "In use by: "+strings.Join(used.Routes, ", "))
		return
	}
	switch {
	case errors.Is(err, sqlite.ErrNotFound):
		notFound(w)
	case errors.Is(err, sqlite.ErrExists):
		badRequest(w, "Already exists")
	default:
		a.internal(w, err)
	}
}
