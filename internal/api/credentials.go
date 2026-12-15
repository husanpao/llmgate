package api

import (
	"errors"
	"net/http"

	"github.com/husanpao/llmgate/internal/credential"
)

// ListCredentials implements GET /api/credentials. plan_status / balance_status
// stay null until the plan and balance pollers land; balance_suggest mirrors
// lg_balance_api:suggest/1.
func (a *API) ListCredentials(w http.ResponseWriter, _ *http.Request) {
	creds, err := a.credentials.List()
	if err != nil {
		a.internal(w, err)
		return
	}
	out := make([]map[string]any, 0, len(creds))
	for _, c := range creds {
		m := a.credentials.ToMap(c)
		m["plan_status"] = a.planStatus(c.ID)
		m["balance_status"] = a.balanceStatus(c.ID)
		m["balance_suggest"] = a.balanceSuggest(c.BaseURL)
		out = append(out, m)
	}
	writeJSON(w, http.StatusOK, out)
}

// CreateCredential implements POST /api/credentials.
func (a *API) CreateCredential(w http.ResponseWriter, r *http.Request) {
	body, ok := a.readJSON(w, r)
	if !ok {
		return
	}
	created, err := a.credentials.Create(body)
	if err != nil {
		a.credentialError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, a.credentials.ToMap(created))
}

// CredentialFromProvider implements POST /api/credentials/from-provider.
func (a *API) CredentialFromProvider(w http.ResponseWriter, r *http.Request) {
	body, ok := a.readJSON(w, r)
	if !ok {
		return
	}
	provider, _ := body["provider"].(string)
	apiKey, keyOK := optionalString(body, "api_key")
	name, nameOK := optionalString(body, "name")
	if !keyOK {
		badRequest(w, "Invalid field: api_key")
		return
	}
	if !nameOK {
		badRequest(w, "Invalid field: name")
		return
	}
	created, err := a.credentials.FromProvider(provider, apiKey, name)
	if err != nil {
		a.credentialError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, a.credentials.ToMap(created))
}

// GetCredential implements GET /api/credentials/{id}.
func (a *API) GetCredential(w http.ResponseWriter, r *http.Request) {
	c, err := a.credentials.Get(pathParam(r, "/api/credentials/"))
	if err != nil {
		a.credentialError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, a.credentials.ToMap(c))
}

// UpdateCredential implements PUT /api/credentials/{id}.
func (a *API) UpdateCredential(w http.ResponseWriter, r *http.Request) {
	body, ok := a.readJSON(w, r)
	if !ok {
		return
	}
	updated, err := a.credentials.Update(pathParam(r, "/api/credentials/"), body)
	if err != nil {
		a.credentialError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, a.credentials.ToMap(updated))
}

// DeleteCredential implements DELETE /api/credentials/{id}.
func (a *API) DeleteCredential(w http.ResponseWriter, r *http.Request) {
	if err := a.credentials.Delete(pathParam(r, "/api/credentials/")); err != nil {
		a.credentialError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// credentialError maps a credential failure to the console envelope.
func (a *API) credentialError(w http.ResponseWriter, err error) {
	var failure *credential.Error
	if errors.As(err, &failure) {
		if failure.Kind == credential.KindNotFound {
			notFound(w)
			return
		}
		badRequest(w, credential.Describe(failure))
		return
	}
	a.internal(w, err)
}

// optionalString reads a nullable string field: nil when absent or null, and
// ok=false when the value has any other type.
func optionalString(body map[string]any, key string) (*string, bool) {
	raw, present := body[key]
	if !present || raw == nil {
		return nil, true
	}
	s, ok := raw.(string)
	if !ok {
		return nil, false
	}
	return &s, true
}
