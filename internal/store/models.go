// Package store holds the persisted models shared by the storage layer and the
// services built on top of it.
package store

// User is a console account.
type User struct {
	ID           string
	Username     string
	PasswordHash string
	Role         string // admin | user
	Enabled      bool
	CreatedAt    int64
}

// APIKey is a gateway key. Only the SHA-256 hash is stored.
type APIKey struct {
	ID            string
	Hash          string
	Prefix        string
	Name          string
	UserID        *string
	AllowedRoutes []string // empty and All=false means no route
	AllRoutes     bool
	// Unrestricted marks the console playground key, which bypasses the route
	// access list even when a route restricts access to specific keys.
	Unrestricted bool
	MaxTokens    *int64
	Enabled      bool
	ExpiresAt    *int64
	Tags         []string
	Options      map[string]any
	CreatedAt    int64
}

// Session is a console login session, keyed by the token hash.
type Session struct {
	Hash      string
	UserID    string
	ExpiresAt int64
}

// Credential is one upstream account. APIKeyEnc is the sealed API key; Headers
// are the extra request headers in their original order.
type Credential struct {
	ID        string
	Name      string
	Protocol  string // openai | anthropic
	BaseURL   string
	APIKeyEnc *string
	Headers   [][2]string
	Provider  *string
	Options   map[string]any
	Enabled   bool
	CreatedAt int64
	UpdatedAt int64
}

// Limit is one rate limit scope: key, route or key_route (A is the key id, B
// the route name).
type Limit struct {
	ScopeType   string // key | route | key_route
	A           string
	B           string
	RPM         *int64
	TPM         *int64
	MaxParallel *int64
	UpdatedAt   int64
}

// Budget is a spend cap for a key, user or tag scope.
type Budget struct {
	ScopeType string // key | user | tag
	A         string
	Period    string // day | week | month
	MaxUSD    float64
	UpdatedAt int64
}
