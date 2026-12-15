// Package auth implements console accounts, login sessions and gateway API
// keys, mirroring lg_users / lg_api_keys / lg_login_guard.
package auth

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/husanpao/llmgate/internal/store"
)

// Kind classifies an auth error so the HTTP layer can pick the status code.
type Kind string

const (
	KindMissing   Kind = "missing"
	KindInvalid   Kind = "invalid"
	KindNotFound  Kind = "not_found"
	KindExists    Kind = "already_exists"
	KindBadCreds  Kind = "invalid_credentials"
	KindRateLimit Kind = "rate_limited"
)

// Error is a validation or authentication failure.
type Error struct {
	Kind       Kind
	Field      string
	RetryAfter int // seconds, for KindRateLimit
}

func (e *Error) Error() string {
	switch e.Kind {
	case KindRateLimit:
		return fmt.Sprintf("rate limited; retry after %d seconds", e.RetryAfter)
	case KindMissing:
		return "missing field: " + e.Field
	default:
		return string(e.Kind) + ": " + e.Field
	}
}

func missing(field string) *Error    { return &Error{Kind: KindMissing, Field: field} }
func invalid(field string) *Error    { return &Error{Kind: KindInvalid, Field: field} }
func notFound() *Error               { return &Error{Kind: KindNotFound} }
func exists() *Error                 { return &Error{Kind: KindExists} }
func badCredentials() *Error         { return &Error{Kind: KindBadCreds} }
func rateLimited(seconds int) *Error { return &Error{Kind: KindRateLimit, RetryAfter: seconds} }

// AsError extracts an *Error from err.
func AsError(err error) (*Error, bool) {
	var e *Error
	if errors.As(err, &e) {
		return e, true
	}
	return nil, false
}

// helpers for the JSON-ish maps the API layer decodes (json.Number kept).

func asString(v any) (string, bool) {
	s, ok := v.(string)
	return s, ok
}

func asInt(v any) (int64, bool) {
	switch n := v.(type) {
	case json.Number:
		i, err := n.Int64()
		return i, err == nil
	case int64:
		return n, true
	}
	return 0, false
}

func asBool(v any) (bool, bool) {
	b, ok := v.(bool)
	return b, ok
}

func asStringList(v any) ([]string, bool) {
	list, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		s, ok := item.(string)
		if !ok {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

// UserToMap is the JSON shape of a user (lg_users:to_map/1).
func UserToMap(u store.User) map[string]any {
	return map[string]any{
		"id":         u.ID,
		"username":   u.Username,
		"role":       u.Role,
		"enabled":    u.Enabled,
		"created_at": u.CreatedAt,
	}
}

// KeyToMap is the JSON shape of a gateway key (lg_api_keys:to_map/1).
func KeyToMap(k store.APIKey) map[string]any {
	var allowed any = "all"
	if !k.AllRoutes {
		routes := k.AllowedRoutes
		if routes == nil {
			routes = []string{}
		}
		allowed = routes
	}
	tags := k.Tags
	if tags == nil {
		tags = []string{}
	}
	options := k.Options
	if options == nil {
		options = map[string]any{}
	}
	return map[string]any{
		"id":             k.ID,
		"prefix":         k.Prefix,
		"name":           k.Name,
		"user_id":        nullable(k.UserID),
		"allowed_routes": allowed,
		"max_tokens":     nullable(k.MaxTokens),
		"enabled":        k.Enabled,
		"expires_at":     nullable(k.ExpiresAt),
		"tags":           tags,
		"options":        options,
		"created_at":     k.CreatedAt,
	}
}

func nullable[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}
