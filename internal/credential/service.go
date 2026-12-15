// Package credential implements the upstream credential management API
// (lg_credentials): validation, sealed API keys and the in-use checks.
package credential

import (
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/husanpao/llmgate/internal/platform/id"
	"github.com/husanpao/llmgate/internal/platform/secret"
	"github.com/husanpao/llmgate/internal/route"
	"github.com/husanpao/llmgate/internal/store"
	"github.com/husanpao/llmgate/internal/store/sqlite"
)

// Kind classifies a management failure.
type Kind int

// Failure kinds, mapped to the console error envelope by the API.
const (
	KindInvalid Kind = iota
	KindMissing
	KindNotFound
	KindInUse
	KindUnsupportedProvider
	KindNoBaseURL
)

// Error is a credential management failure.
type Error struct {
	Kind   Kind
	Field  string
	Routes []string
}

func (e *Error) Error() string {
	switch e.Kind {
	case KindMissing:
		return "missing field: " + e.Field
	case KindNotFound:
		return "not_found"
	case KindInUse:
		return "in use by: " + strings.Join(e.Routes, ", ")
	case KindUnsupportedProvider, KindNoBaseURL:
		return e.Field
	default:
		return "invalid field: " + e.Field
	}
}

func invalid(field string) *Error  { return &Error{Kind: KindInvalid, Field: field} }
func missing(field string) *Error  { return &Error{Kind: KindMissing, Field: field} }
func notFound() *Error             { return &Error{Kind: KindNotFound} }
func inUse(routes []string) *Error { return &Error{Kind: KindInUse, Routes: routes} }

// AsError reports whether err is a credential failure.
func AsError(err error) (*Error, bool) {
	e, ok := err.(*Error)
	return e, ok
}

// Service manages upstream credentials.
type Service struct {
	db       *sqlite.DB
	keys     *secret.Keyring
	now      func() int64
	onChange func()
}

// SetOnChange registers a hook run after every successful write (the gateway
// uses it to drop its credential snapshot).
func (s *Service) SetOnChange(fn func()) { s.onChange = fn }

func (s *Service) changed() {
	if s.onChange != nil {
		s.onChange()
	}
}

// New builds the service. keys seals and opens the stored API keys.
func New(db *sqlite.DB, keys *secret.Keyring) *Service {
	return &Service{db: db, keys: keys, now: func() int64 { return time.Now().UnixMilli() }}
}

// List returns every credential ordered by creation time.
func (s *Service) List() ([]store.Credential, error) { return s.db.ListCredentials() }

// Get loads one credential.
func (s *Service) Get(cid string) (store.Credential, error) {
	c, err := s.db.CredentialByID(cid)
	if err == sqlite.ErrNotFound {
		return store.Credential{}, notFound()
	}
	return c, err
}

// Create adds a credential; name, protocol and base_url are required.
func (s *Service) Create(in map[string]any) (store.Credential, error) {
	now := s.now()
	c := store.Credential{
		ID:        id.New("cred"),
		Protocol:  "openai",
		Options:   map[string]any{},
		Enabled:   true,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := s.apply(&c, in, true); err != nil {
		return store.Credential{}, err
	}
	if err := s.db.CreateCredential(c); err != nil {
		return store.Credential{}, err
	}
	s.changed()
	return c, nil
}

// Update partially updates a credential. An omitted api_key keeps the stored
// one; null or "" clears it.
func (s *Service) Update(cid string, in map[string]any) (store.Credential, error) {
	c, err := s.Get(cid)
	if err != nil {
		return store.Credential{}, err
	}
	if err := s.apply(&c, in, false); err != nil {
		return store.Credential{}, err
	}
	c.UpdatedAt = s.now()
	if err := s.db.UpdateCredential(c); err != nil {
		if err == sqlite.ErrNotFound {
			return store.Credential{}, notFound()
		}
		return store.Credential{}, err
	}
	s.changed()
	return c, nil
}

// Delete removes a credential unless a route target uses it.
func (s *Service) Delete(cid string) error {
	users, err := s.db.RoutesUsingCredential(cid)
	if err != nil {
		return err
	}
	if len(users) > 0 {
		return inUse(users)
	}
	if err := s.db.DeleteCredential(cid); err != nil {
		return err
	}
	s.changed()
	return nil
}

// FromProvider creates a credential from the models.dev catalog entry. A few
// well-known providers are mapped explicitly so the shortcut works before the
// catalog has been synced.
func (s *Service) FromProvider(providerID string, apiKey, name *string) (store.Credential, error) {
	providerName, npm, api, found, err := s.db.CatalogProvider(providerID)
	if err != nil {
		return store.Credential{}, err
	}

	var protocol, baseURL string
	ok := false
	switch providerID {
	case "zhipuai":
		// models.dev's SDK mapping does not cover zhipuai; its OpenAI-compatible
		// endpoint is fixed and must not depend on a catalog sync.
		protocol, baseURL, ok = "openai", "https://open.bigmodel.cn/api/paas/v4", true
		providerName = "智谱 AI"
	default:
		if found {
			protocol, baseURL, ok = protocolFromNPM(npm)
			if !ok && api != "" {
				// Providers whose SDK is not mapped but that expose an
				// OpenAI-compatible API still get a usable credential.
				protocol, baseURL, ok = "openai", api, true
			}
			if api != "" {
				baseURL = api
			}
		}
	}
	if !ok {
		return store.Credential{}, &Error{Kind: KindUnsupportedProvider, Field: providerID}
	}
	if baseURL == "" {
		return store.Credential{}, &Error{Kind: KindNoBaseURL, Field: providerID}
	}
	in := map[string]any{
		"protocol": protocol,
		"base_url": baseURL,
		"provider": providerID,
	}
	if name != nil {
		in["name"] = *name
	} else if providerName != "" {
		in["name"] = providerName
	} else {
		in["name"] = providerID
	}
	if apiKey != nil {
		in["api_key"] = *apiKey
	}
	return s.Create(in)
}

// protocolFromNPM mirrors lg_catalog_protocol:from_npm/1.
func protocolFromNPM(npm string) (protocol, baseURL string, ok bool) {
	switch npm {
	case "@ai-sdk/anthropic":
		return "anthropic", "https://api.anthropic.com", true
	case "@ai-sdk/openai":
		return "openai", "https://api.openai.com/v1", true
	case "@ai-sdk/openai-compatible":
		return "openai", "", true
	case "@openrouter/ai-sdk-provider":
		return "openai", "https://openrouter.ai/api/v1", true
	case "@ai-sdk/deepinfra":
		return "openai", "https://api.deepinfra.com/v1/openai", true
	case "@ai-sdk/cerebras":
		return "openai", "https://api.cerebras.ai/v1", true
	case "@ai-sdk/groq":
		return "openai", "https://api.groq.com/openai/v1", true
	case "@ai-sdk/xai":
		return "openai", "https://api.x.ai/v1", true
	case "@ai-sdk/mistral":
		return "openai", "https://api.mistral.ai/v1", true
	case "@ai-sdk/togetherai":
		return "openai", "https://api.together.xyz/v1", true
	case "@ai-sdk/fireworks":
		return "openai", "https://api.fireworks.ai/inference/v1", true
	case "@ai-sdk/perplexity":
		return "openai", "https://api.perplexity.ai", true
	case "@ai-sdk/deepseek":
		return "openai", "https://api.deepseek.com", true
	case "venice-ai-sdk-provider":
		return "openai", "https://api.venice.ai/api/v1", true
	case "@aihubmix/ai-sdk-provider":
		return "openai", "https://aihubmix.com/v1", true
	case "@ai-sdk/google":
		return "openai", "https://generativelanguage.googleapis.com/v1beta/openai", true
	default:
		return "", "", false
	}
}

func (s *Service) apply(c *store.Credential, in map[string]any, create bool) error {
	if raw, ok := in["name"]; ok {
		name, ok := raw.(string)
		if !ok || name == "" {
			return invalid("name")
		}
		c.Name = name
	} else if create {
		return missing("name")
	}
	if raw, ok := in["protocol"]; ok {
		protocol, ok := raw.(string)
		if !ok || (protocol != "openai" && protocol != "anthropic") {
			return invalid("protocol")
		}
		c.Protocol = protocol
	} else if create {
		return missing("protocol")
	}
	if raw, ok := in["base_url"]; ok {
		baseURL, ok := raw.(string)
		if !ok || !httpURL(baseURL) {
			return invalid("base_url")
		}
		c.BaseURL = baseURL
	} else if create {
		return missing("base_url")
	}
	if raw, ok := in["api_key"]; ok {
		switch v := raw.(type) {
		case nil:
			c.APIKeyEnc = nil
		case string:
			if v == "" {
				c.APIKeyEnc = nil
				break
			}
			sealed, err := s.keys.Encrypt(v)
			if err != nil {
				return err
			}
			c.APIKeyEnc = &sealed
		default:
			return invalid("api_key")
		}
	}
	if raw, ok := in["headers"]; ok {
		headers, ok := raw.(map[string]any)
		if !ok {
			return invalid("headers")
		}
		keys := make([]string, 0, len(headers))
		for key := range headers {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		pairs := make([][2]string, 0, len(keys))
		for _, key := range keys {
			value, ok := headers[key].(string)
			if !ok {
				continue
			}
			pairs = append(pairs, [2]string{strings.ToLower(key), value})
		}
		c.Headers = pairs
	}
	if raw, ok := in["provider"]; ok {
		switch v := raw.(type) {
		case nil:
			c.Provider = nil
		case string:
			c.Provider = &v
		default:
			return invalid("provider")
		}
	}
	if raw, ok := in["enabled"]; ok {
		enabled, ok := raw.(bool)
		if !ok {
			return invalid("enabled")
		}
		c.Enabled = enabled
	}
	if raw, ok := in["options"]; ok {
		options, ok := raw.(map[string]any)
		if !ok {
			return invalid("options")
		}
		merged, err := route.MergeOptions(route.CredentialSpec, options, c.Options)
		if err != nil {
			return optionsError(err)
		}
		c.Options = merged
	}
	return nil
}

func optionsError(err error) error {
	var invalidField *route.Error
	if ok := asRouteError(err, &invalidField); ok {
		field := strings.TrimPrefix(invalidField.Msg, "Invalid field: ")
		return invalid(field)
	}
	return err
}

func asRouteError(err error, target **route.Error) bool {
	e, ok := err.(*route.Error)
	if ok {
		*target = e
	}
	return ok
}

func httpURL(s string) bool {
	u, err := url.Parse(s)
	if err != nil {
		return false
	}
	return (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// ToMap renders a credential for the console (lg_credentials:to_map/1). The
// sealed API key is only exposed as a hint.
func (s *Service) ToMap(c store.Credential) map[string]any {
	headers := make(map[string]any, len(c.Headers))
	for _, pair := range c.Headers {
		headers[pair[0]] = pair[1]
	}
	options := c.Options
	if options == nil {
		options = map[string]any{}
	}
	return map[string]any{
		"id":           c.ID,
		"name":         c.Name,
		"protocol":     c.Protocol,
		"base_url":     c.BaseURL,
		"api_key_hint": s.keyHint(c.APIKeyEnc),
		"headers":      headers,
		"provider":     nullable(c.Provider),
		"options":      options,
		"enabled":      c.Enabled,
		"created_at":   c.CreatedAt,
		"updated_at":   c.UpdatedAt,
	}
}

func (s *Service) keyHint(enc *string) any {
	if enc == nil || *enc == "" {
		return nil
	}
	plain, err := s.keys.Decrypt(*enc)
	if err != nil {
		return "(undecryptable)"
	}
	if len(plain) > 8 {
		return "..." + plain[len(plain)-4:]
	}
	return "..."
}

// BalanceSuggest mirrors lg_balance_api:suggest/1: the console uses it to hint
// which balance API a new credential speaks.
func BalanceSuggest(baseURL string) any {
	u, err := url.Parse(baseURL)
	if err != nil || u.Host == "" {
		return nil
	}
	switch strings.ToLower(u.Host) {
	case "api.deepseek.com":
		return "deepseek"
	case "api.moonshot.cn", "api.moonshot.ai":
		return "moonshot"
	case "openrouter.ai":
		return "openrouter"
	default:
		return nil
	}
}

func nullable(v *string) any {
	if v == nil {
		return nil
	}
	return *v
}

// Describe renders a credential failure the way lg_api:describe/2 does.
func Describe(e *Error) string {
	switch e.Kind {
	case KindMissing:
		return "Missing field: " + e.Field
	case KindInvalid:
		return "Invalid field: " + e.Field
	case KindNotFound:
		return "Not found"
	case KindInUse:
		return "In use by: " + strings.Join(e.Routes, ", ")
	case KindUnsupportedProvider:
		return "Provider protocol not supported: " + e.Field
	case KindNoBaseURL:
		return "Provider has no base URL: " + e.Field
	default:
		return fmt.Sprintf("%v", e)
	}
}
