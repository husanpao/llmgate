package api

import (
	"net/http"
	"strings"

	"github.com/husanpao/llmgate/internal/auth"
	"github.com/husanpao/llmgate/internal/store"
)

// ListUsers implements GET /api/users.
func (a *API) ListUsers(w http.ResponseWriter, _ *http.Request) {
	users, err := a.auth.ListUsers()
	if err != nil {
		a.fail(w, err)
		return
	}
	out := make([]map[string]any, 0, len(users))
	for _, u := range users {
		m := auth.UserToMap(u)
		m["budget"] = nil
		out = append(out, m)
	}
	writeJSON(w, http.StatusOK, out)
}

// CreateUser implements POST /api/users.
func (a *API) CreateUser(w http.ResponseWriter, r *http.Request) {
	body, ok := a.readJSON(w, r)
	if !ok {
		return
	}
	u, err := a.auth.CreateUser(body)
	if err != nil {
		a.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, auth.UserToMap(u))
}

// UpdateUser implements PUT /api/users/{id}.
func (a *API) UpdateUser(w http.ResponseWriter, r *http.Request) {
	me, _ := UserFrom(r.Context())
	id := pathParam(r, "/api/users/")
	body, ok := a.readJSON(w, r)
	if !ok {
		return
	}
	if id == me.ID {
		disabled := false
		if v, ok := body["enabled"].(bool); ok {
			disabled = !v
		}
		role := "admin"
		if v, ok := body["role"].(string); ok {
			role = v
		}
		if disabled || role != "admin" {
			badRequest(w, "Cannot demote or disable yourself")
			return
		}
	}
	u, err := a.auth.UpdateUser(id, body)
	if err != nil {
		a.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, auth.UserToMap(u))
}

// DeleteUser implements DELETE /api/users/{id}.
func (a *API) DeleteUser(w http.ResponseWriter, r *http.Request) {
	me, _ := UserFrom(r.Context())
	id := pathParam(r, "/api/users/")
	if id == me.ID {
		badRequest(w, "Cannot delete yourself")
		return
	}
	if err := a.auth.DeleteUser(id); err != nil {
		a.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ListKeys implements GET /api/keys.
func (a *API) ListKeys(w http.ResponseWriter, r *http.Request) {
	me, _ := UserFrom(r.Context())
	userID := ""
	if me.Role != "admin" {
		userID = me.ID
	}
	keys, err := a.auth.ListKeys(userID)
	if err != nil {
		a.fail(w, err)
		return
	}
	out := make([]map[string]any, 0, len(keys))
	for _, k := range keys {
		out = append(out, keyOut(k))
	}
	writeJSON(w, http.StatusOK, out)
}

// CreateKey implements POST /api/keys.
func (a *API) CreateKey(w http.ResponseWriter, r *http.Request) {
	me, _ := UserFrom(r.Context())
	body, ok := a.readJSON(w, r)
	if !ok {
		return
	}
	if me.Role != "admin" {
		body["user_id"] = me.ID
	}
	plain, k, err := a.auth.CreateKey(body)
	if err != nil {
		a.fail(w, err)
		return
	}
	out := keyOut(k)
	out["key"] = plain
	writeJSON(w, http.StatusOK, out)
}

// UpdateKey implements PUT /api/keys/{id}.
func (a *API) UpdateKey(w http.ResponseWriter, r *http.Request) {
	me, _ := UserFrom(r.Context())
	id := pathParam(r, "/api/keys/")
	if !a.ownKey(w, id, me.ID, me.Role) {
		return
	}
	body, ok := a.readJSON(w, r)
	if !ok {
		return
	}
	if me.Role != "admin" {
		delete(body, "user_id")
	}
	k, err := a.auth.UpdateKey(id, body)
	if err != nil {
		a.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, keyOut(k))
}

// DeleteKey implements DELETE /api/keys/{id}.
func (a *API) DeleteKey(w http.ResponseWriter, r *http.Request) {
	me, _ := UserFrom(r.Context())
	id := pathParam(r, "/api/keys/")
	if !a.ownKey(w, id, me.ID, me.Role) {
		return
	}
	if err := a.auth.DeleteKey(id); err != nil {
		a.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ownKey enforces that non-admins only touch their own keys (404 otherwise).
func (a *API) ownKey(w http.ResponseWriter, keyID, userID, role string) bool {
	if role == "admin" {
		return true
	}
	k, err := a.auth.GetKey(keyID)
	if err != nil || k.UserID == nil || *k.UserID != userID {
		notFound(w)
		return false
	}
	return true
}

func keyOut(k store.APIKey) map[string]any {
	out := auth.KeyToMap(k)
	out["limit"] = nil
	out["budget"] = nil
	return out
}

// pathParam returns the remainder of the path after prefix, skipping any empty
// segment; it returns "" for the collection path.
func pathParam(r *http.Request, prefix string) string {
	rest := strings.TrimPrefix(r.URL.Path, prefix)
	rest = strings.Trim(rest, "/")
	return rest
}
