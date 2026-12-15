package auth

import (
	"os"
	"regexp"
	"sync"
	"time"

	"github.com/husanpao/llmgate/internal/platform/id"
	"github.com/husanpao/llmgate/internal/platform/secret"
	"github.com/husanpao/llmgate/internal/store"
	"github.com/husanpao/llmgate/internal/store/sqlite"
)

const (
	minPassword = 8
	maxPassword = 256
	localAdmin  = "local"
	sessionTTL  = int64(7 * 24 * 3600 * 1000)
)

var usernamePattern = regexp.MustCompile(`^[A-Za-z0-9_.@-]{2,64}$`)

// Service provides users, sessions and API keys.
type Service struct {
	db    *sqlite.DB
	guard *Guard

	now    func() int64
	ttl    func() int64
	getenv func(string) (string, bool)

	dummyOnce sync.Once
	dummyHash string

	warn func(format string, args ...any)
}

// Option customises the service.
type Option func(*Service)

// WithClock replaces the wall clock (tests).
func WithClock(fn func() time.Time) Option {
	return func(s *Service) {
		if fn != nil {
			s.now = func() int64 { return fn().UnixMilli() }
		}
	}
}

// WithTTL replaces the session lifetime source (normally session_ttl_ms).
func WithTTL(fn func() int64) Option {
	return func(s *Service) {
		if fn != nil {
			s.ttl = fn
		}
	}
}

// WithEnv replaces the environment lookup (tests).
func WithEnv(fn func(string) (string, bool)) Option {
	return func(s *Service) {
		if fn != nil {
			s.getenv = fn
		}
	}
}

// WithLogger replaces the notice sink.
func WithLogger(fn func(format string, args ...any)) Option {
	return func(s *Service) {
		if fn != nil {
			s.warn = fn
		}
	}
}

// New builds a Service.
func New(db *sqlite.DB, opts ...Option) *Service {
	s := &Service{
		db:     db,
		now:    func() int64 { return time.Now().UnixMilli() },
		ttl:    func() int64 { return sessionTTL },
		getenv: os.LookupEnv,
		warn:   func(string, ...any) {},
	}
	s.guard = newGuard(func() int64 { return s.now() })
	for _, o := range opts {
		o(s)
	}
	return s
}

// Now returns the service clock in milliseconds.
func (s *Service) Now() int64 { return s.now() }

// LocalAdminID is the identity used when console login is disabled.
const LocalAdminID = localAdmin

// LocalAdmin returns the implicit administrator used when console_auth=false.
func LocalAdmin() store.User {
	return store.User{ID: localAdmin, Username: "admin", Role: "admin", Enabled: true}
}

// ---------------------------------------------------------------- users ----

// CreateUser adds an account. in holds the decoded JSON body.
func (s *Service) CreateUser(in map[string]any) (store.User, error) {
	rawName, nameOK := in["username"]
	rawPass, passOK := in["password"]
	username, uOK := asString(rawName)
	password, pOK := asString(rawPass)
	if !nameOK || !passOK || !uOK || !pOK {
		return store.User{}, missing("username/password")
	}
	if !usernamePattern.MatchString(username) {
		return store.User{}, invalid("username")
	}
	if !validPassword(password) {
		return store.User{}, invalid("password")
	}
	role := "user"
	if v, ok := in["role"]; ok {
		r, ok := asString(v)
		if !ok || (r != "admin" && r != "user") {
			return store.User{}, invalid("role")
		}
		role = r
	}
	hash, err := secret.HashPassword(password)
	if err != nil {
		return store.User{}, err
	}
	u := store.User{
		ID:           id.New("user"),
		Username:     username,
		PasswordHash: hash,
		Role:         role,
		Enabled:      true,
		CreatedAt:    s.now(),
	}
	if err := s.db.CreateUser(u); err != nil {
		if err == sqlite.ErrExists {
			return store.User{}, exists()
		}
		return store.User{}, err
	}
	return u, nil
}

// UpdateUser changes password / role / enabled. Changing the password or
// disabling the account drops its sessions.
func (s *Service) UpdateUser(userID string, in map[string]any) (store.User, error) {
	u, err := s.db.UserByID(userID)
	if err != nil {
		if err == sqlite.ErrNotFound {
			return store.User{}, notFound()
		}
		return store.User{}, err
	}
	passwordChanged := false
	if v, ok := in["password"]; ok {
		p, ok := asString(v)
		if !ok || !validPassword(p) {
			return store.User{}, invalid("password")
		}
		hash, err := secret.HashPassword(p)
		if err != nil {
			return store.User{}, err
		}
		u.PasswordHash = hash
		passwordChanged = true
	}
	if v, ok := in["role"]; ok {
		r, ok := asString(v)
		if !ok || (r != "admin" && r != "user") {
			return store.User{}, invalid("role")
		}
		u.Role = r
	}
	if v, ok := in["enabled"]; ok {
		b, ok := asBool(v)
		if !ok {
			return store.User{}, invalid("enabled")
		}
		u.Enabled = b
	}
	if err := s.db.UpdateUser(u); err != nil {
		if err == sqlite.ErrNotFound {
			return store.User{}, notFound()
		}
		return store.User{}, err
	}
	if passwordChanged || !u.Enabled {
		_ = s.db.DeleteSessionsForUser(u.ID)
	}
	return u, nil
}

// DeleteUser removes an account and its sessions.
func (s *Service) DeleteUser(userID string) error {
	_ = s.db.DeleteSessionsForUser(userID)
	return s.db.DeleteUser(userID)
}

// GetUser loads an account.
func (s *Service) GetUser(userID string) (store.User, error) {
	u, err := s.db.UserByID(userID)
	if err == sqlite.ErrNotFound {
		return store.User{}, notFound()
	}
	return u, err
}

// ListUsers returns every account ordered by creation time.
func (s *Service) ListUsers() ([]store.User, error) {
	return s.db.ListUsers()
}

// HasEnabledAdmin reports whether at least one enabled admin exists.
func (s *Service) HasEnabledAdmin() bool {
	users, err := s.db.ListUsers()
	if err != nil {
		return false
	}
	for _, u := range users {
		if u.Role == "admin" && u.Enabled {
			return true
		}
	}
	return false
}

// EnsureAdmin creates the initial administrator when no account exists.
// The password comes from LITEGATE_ADMIN_PASSWORD (>= 8 bytes) or is generated;
// generated is true when the password was generated and must be logged.
func (s *Service) EnsureAdmin() (created, generated bool, password string, err error) {
	n, err := s.db.CountUsers()
	if err != nil {
		return false, false, "", err
	}
	if n > 0 {
		return false, false, "", nil
	}
	if v, ok := s.getenv("LITEGATE_ADMIN_PASSWORD"); ok && len(v) >= minPassword {
		password = v
	} else {
		token, err := secret.RandomToken("")
		if err != nil {
			return false, false, "", err
		}
		if len(token) > 16 {
			token = token[:16]
		}
		password = token
		generated = true
	}
	if _, err := s.CreateUser(map[string]any{
		"username": "admin",
		"password": password,
		"role":     "admin",
	}); err != nil {
		return false, false, "", err
	}
	if !generated {
		password = ""
	}
	return true, generated, password, nil
}

// ------------------------------------------------------------- sessions ----

// Login authenticates a console user and creates a session token. peerIP may be
// empty to skip the login guard (internal callers).
func (s *Service) Login(username, password, peerIP string) (string, store.User, error) {
	if peerIP != "" {
		if retry, limited := s.guard.Check(username, peerIP); limited {
			return "", store.User{}, rateLimited(retry)
		}
	}
	u, err := s.db.UserByUsername(username)
	if err != nil || !u.Enabled {
		// Verify against a dummy hash so timing does not reveal whether the
		// username exists.
		_ = secret.VerifyPassword(password, s.dummy())
		if peerIP != "" {
			s.guard.Failure(username, peerIP)
		}
		return "", store.User{}, badCredentials()
	}
	if !secret.VerifyPassword(password, u.PasswordHash) {
		if peerIP != "" {
			s.guard.Failure(username, peerIP)
		}
		return "", store.User{}, badCredentials()
	}
	if peerIP != "" {
		s.guard.Success(username, peerIP)
	}
	token, err := secret.RandomToken("lgs-")
	if err != nil {
		return "", store.User{}, err
	}
	if err := s.db.CreateSession(store.Session{
		Hash:      secret.HashToken(token),
		UserID:    u.ID,
		ExpiresAt: s.now() + s.ttl(),
	}); err != nil {
		return "", store.User{}, err
	}
	return token, u, nil
}

// Session resolves a session token to its user.
func (s *Service) Session(token string) (store.User, error) {
	if token == "" {
		return store.User{}, notFound()
	}
	hash := secret.HashToken(token)
	sess, err := s.db.SessionByHash(hash)
	if err != nil {
		if err == sqlite.ErrNotFound {
			return store.User{}, notFound()
		}
		return store.User{}, err
	}
	if sess.ExpiresAt <= s.now() {
		_ = s.db.DeleteSession(hash)
		return store.User{}, notFound()
	}
	u, err := s.db.UserByID(sess.UserID)
	if err != nil || !u.Enabled {
		return store.User{}, notFound()
	}
	return u, nil
}

// Logout deletes a session token.
func (s *Service) Logout(token string) error {
	if token == "" {
		return nil
	}
	return s.db.DeleteSession(secret.HashToken(token))
}

// SweepExpiredSessions removes expired rows.
func (s *Service) SweepExpiredSessions() (int64, error) {
	return s.db.DeleteExpiredSessions(s.now())
}

// Guard exposes the login guard for tests.
func (s *Service) Guard() *Guard { return s.guard }

func (s *Service) dummy() string {
	s.dummyOnce.Do(func() {
		h, err := secret.HashPassword("dummy-password")
		if err != nil {
			h = ""
		}
		s.dummyHash = h
	})
	return s.dummyHash
}

func validPassword(p string) bool {
	return len(p) >= minPassword && len(p) <= maxPassword
}

// ----------------------------------------------------------------- keys ----

// CreateKey creates a gateway key and returns the plaintext once.
func (s *Service) CreateKey(in map[string]any) (string, store.APIKey, error) {
	plain, err := secret.RandomToken("lgk-")
	if err != nil {
		return "", store.APIKey{}, err
	}
	k := store.APIKey{
		ID:        id.New("key"),
		Hash:      secret.HashToken(plain),
		Prefix:    plain[:12],
		AllRoutes: true,
		Enabled:   true,
		Tags:      []string{},
		Options:   map[string]any{},
		CreatedAt: s.now(),
	}
	if err := s.applyKeyParams(&k, in, true); err != nil {
		return "", store.APIKey{}, err
	}
	if err := s.db.CreateAPIKey(k); err != nil {
		if err == sqlite.ErrExists {
			return "", store.APIKey{}, exists()
		}
		return "", store.APIKey{}, err
	}
	return plain, k, nil
}

// UpdateKey partially updates a gateway key.
func (s *Service) UpdateKey(keyID string, in map[string]any) (store.APIKey, error) {
	k, err := s.db.APIKeyByID(keyID)
	if err != nil {
		if err == sqlite.ErrNotFound {
			return store.APIKey{}, notFound()
		}
		return store.APIKey{}, err
	}
	if err := s.applyKeyParams(&k, in, false); err != nil {
		return store.APIKey{}, err
	}
	if err := s.db.UpdateAPIKey(k); err != nil {
		if err == sqlite.ErrNotFound {
			return store.APIKey{}, notFound()
		}
		return store.APIKey{}, err
	}
	return k, nil
}

// GetKey loads a gateway key.
func (s *Service) GetKey(keyID string) (store.APIKey, error) {
	k, err := s.db.APIKeyByID(keyID)
	if err == sqlite.ErrNotFound {
		return store.APIKey{}, notFound()
	}
	return k, err
}

// DeleteKey removes a gateway key.
func (s *Service) DeleteKey(keyID string) error {
	return s.db.DeleteAPIKey(keyID)
}

// ListKeys returns every key, or only one user's keys when userID is not empty.
func (s *Service) ListKeys(userID string) ([]store.APIKey, error) {
	if userID == "" {
		return s.db.ListAPIKeys()
	}
	return s.db.ListAPIKeysByUser(userID)
}

// AuthenticateKey resolves a gateway key presented by a client.
func (s *Service) AuthenticateKey(plain string) (store.APIKey, error) {
	k, err := s.db.APIKeyByHash(secret.HashToken(plain))
	if err != nil {
		return store.APIKey{}, invalid("api_key")
	}
	if !k.Enabled {
		return store.APIKey{}, invalid("disabled")
	}
	if k.ExpiresAt != nil && *k.ExpiresAt <= s.now() {
		return store.APIKey{}, invalid("expired")
	}
	return k, nil
}

func (s *Service) applyKeyParams(k *store.APIKey, in map[string]any, create bool) error {
	if v, ok := in["name"]; ok {
		name, ok := asString(v)
		if !ok || name == "" {
			return invalid("name")
		}
		k.Name = name
	} else if create {
		return missing("name")
	}
	if v, ok := in["user_id"]; ok {
		if v == nil {
			k.UserID = nil
		} else if s, ok := asString(v); ok {
			k.UserID = &s
		} else {
			return invalid("user_id")
		}
	}
	if v, ok := in["allowed_routes"]; ok {
		if s, ok := asString(v); ok {
			if s != "all" {
				return invalid("allowed_routes")
			}
			k.AllRoutes = true
			k.AllowedRoutes = nil
		} else if list, ok := asStringList(v); ok {
			k.AllRoutes = false
			k.AllowedRoutes = dedupeSort(list)
		} else {
			return invalid("allowed_routes")
		}
	}
	if v, ok := in["max_tokens"]; ok {
		if v == nil {
			k.MaxTokens = nil
		} else if n, ok := asInt(v); ok && n > 0 {
			k.MaxTokens = &n
		} else {
			return invalid("max_tokens")
		}
	}
	if v, ok := in["expires_at"]; ok {
		if v == nil {
			k.ExpiresAt = nil
		} else if n, ok := asInt(v); ok && n > 0 {
			k.ExpiresAt = &n
		} else {
			return invalid("expires_at")
		}
	}
	if v, ok := in["enabled"]; ok {
		b, ok := asBool(v)
		if !ok {
			return invalid("enabled")
		}
		k.Enabled = b
	}
	if v, ok := in["tags"]; ok {
		list, ok := asStringList(v)
		if !ok {
			return invalid("tags")
		}
		tags := NormalizeTags(list)
		if len(tags) != len(dedupeSort(list)) {
			return invalid("tags")
		}
		k.Tags = tags
	}
	if v, ok := in["options"]; ok {
		opts, ok := v.(map[string]any)
		if !ok {
			return invalid("options")
		}
		merged := map[string]any{}
		for key, val := range k.Options {
			merged[key] = val
		}
		for key, val := range opts {
			if key != "redact" {
				return invalid("options." + key)
			}
			if val == nil {
				delete(merged, key)
				continue
			}
			if _, ok := val.(bool); !ok {
				return invalid("options." + key)
			}
			merged[key] = val
		}
		k.Options = merged
	}
	return nil
}

// NormalizeTags filters invalid tags, de-duplicates and keeps the first 8.
func NormalizeTags(list []string) []string {
	out := make([]string, 0, len(list))
	seen := map[string]bool{}
	for _, t := range list {
		if !validTag(t) || seen[t] {
			continue
		}
		seen[t] = true
		out = append(out, t)
		if len(out) == 8 {
			break
		}
	}
	if out == nil {
		out = []string{}
	}
	return out
}

func validTag(t string) bool {
	if t == "" || len(t) > 64 {
		return false
	}
	for _, r := range t {
		switch {
		case r >= 'A' && r <= 'Z':
		case r >= 'a' && r <= 'z':
		case r >= '0' && r <= '9':
		case r == '_' || r == '.' || r == ':' || r == '/' || r == '-':
		default:
			return false
		}
	}
	return true
}

func dedupeSort(list []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(list))
	for _, s := range list {
		if seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	// Erlang uses lists:usort/1: sorted, unique.
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}
