// Package alerts stores notification channels and rules (lg_alerts) and sends
// alert notifications (lg_alert): webhook / Feishu / DingTalk / WeCom, with the
// channel URL and optional signing secret encrypted at rest.
package alerts

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/husanpao/llmgate/internal/platform/id"
	"github.com/husanpao/llmgate/internal/platform/secret"
	"github.com/husanpao/llmgate/internal/store/sqlite"
)

// Events is the closed set of alert events.
var Events = []string{
	"budget", "upstream_down", "plan_quota", "catalog_sync_failed",
	"balance_low", "login_brute_force", "redact_ner_failed",
}

// DefaultThreshold is the event default threshold; nil means "no numeric
// threshold" (the trigger decides).
func DefaultThreshold(event string) *float64 {
	var v float64
	switch event {
	case "budget":
		v = 80
	case "plan_quota":
		v = 90
	case "upstream_down":
		v = 3
	case "redact_ner_failed":
		v = 3
	default:
		return nil
	}
	return &v
}

// Error is a validation failure rendered as a 400 by the API.
type Error struct {
	Missing string
	Invalid string
	Message string
}

func (e *Error) Error() string {
	if e.Missing != "" {
		return "Missing field: " + e.Missing
	}
	if e.Invalid != "" {
		return "Invalid field: " + e.Invalid
	}
	return e.Message
}

func invalid(field string) error { return &Error{Invalid: field} }
func missing(field string) error { return &Error{Missing: field} }

// ErrNotFound reports a missing channel or rule.
var ErrNotFound = errors.New("not_found")

// Channel is one notification destination.
type Channel struct {
	ID        string
	Name      string
	Type      string
	URLEnc    string
	SecretEnc *string
	Enabled   bool
	CreatedAt int64
	UpdatedAt int64
}

// Rule binds one event to channels.
type Rule struct {
	ID        string
	Event     string
	Threshold *float64
	Channels  []string
	Enabled   bool
	CreatedAt int64
	UpdatedAt int64
}

// Service is the alert store and sender.
type Service struct {
	db      *sqlite.DB
	keyring *secret.Keyring
	log     *slog.Logger
	client  *http.Client
	now     func() int64

	mu   sync.Mutex
	send chan notification
	down map[string]int

	// fired / plan / low deduplicate threshold events; catalogAt stamps the
	// last failing sync that was reported.
	fired     map[string]int64
	plan      map[string]bool
	low       map[string]bool
	catalogAt int64

	// observer feeds the dashboard; it sees every event even without rules.
	observerMu sync.RWMutex
	observer   func(event, level, title, text string, data map[string]any)

	ruleMu     sync.RWMutex
	cachedRule []Rule
	ruleLoaded bool
}

// SetObserver registers a dashboard sink for alert events.
func (s *Service) SetObserver(fn func(event, level, title, text string, data map[string]any)) {
	s.observerMu.Lock()
	s.observer = fn
	s.observerMu.Unlock()
}

func (s *Service) notifyObserver(event, level, title, text string, data map[string]any) {
	s.observerMu.RLock()
	fn := s.observer
	s.observerMu.RUnlock()
	if fn != nil {
		fn(event, level, title, text, data)
	}
}

type notification struct {
	Event string
	Level string
	Title string
	Text  string
	Data  map[string]any
}

// New builds the service.
func New(db *sqlite.DB, keyring *secret.Keyring, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	s := &Service{
		db: db, keyring: keyring, log: log,
		client: &http.Client{Timeout: 10 * time.Second},
		now:    func() int64 { return time.Now().UnixMilli() },
		down:   map[string]int{},
		fired:  map[string]int64{},
		plan:   map[string]bool{},
		low:    map[string]bool{},
	}
	s.refreshRules()
	return s
}

// refreshRules reloads the in-memory rule snapshot used on hot paths.
func (s *Service) refreshRules() {
	rules, err := s.Rules()
	if err != nil {
		return
	}
	s.ruleMu.Lock()
	s.cachedRule = rules
	s.ruleLoaded = true
	s.ruleMu.Unlock()
}

// rulesCached returns the enabled rules without touching the database.
func (s *Service) rulesCached() []Rule {
	s.ruleMu.RLock()
	defer s.ruleMu.RUnlock()
	if !s.ruleLoaded {
		return nil
	}
	return s.cachedRule
}

// HasRules reports whether an event has at least one enabled rule.
func (s *Service) HasRules(event string) bool {
	for _, r := range s.rulesCached() {
		if r.Enabled && r.Event == event {
			return true
		}
	}
	return false
}

// Start launches the delivery worker; it stops when ctx is done.
func (s *Service) Start(ctx context.Context) {
	s.mu.Lock()
	if s.send != nil {
		s.mu.Unlock()
		return
	}
	s.send = make(chan notification, 1000)
	ch := s.send
	s.mu.Unlock()
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case n := <-ch:
				s.deliver(n)
			}
		}
	}()
}

// ChannelToMap renders a channel without exposing the URL.
func (s *Service) ChannelToMap(c Channel) map[string]any {
	return map[string]any{
		"id":         c.ID,
		"name":       c.Name,
		"type":       c.Type,
		"url_hint":   s.urlHint(c.URLEnc),
		"has_secret": c.SecretEnc != nil,
		"enabled":    c.Enabled,
		"created_at": c.CreatedAt,
		"updated_at": c.UpdatedAt,
	}
}

func (s *Service) urlHint(enc string) string {
	plain, err := s.decrypt(enc)
	if err != nil {
		return "(undecryptable)"
	}
	u, err := url.Parse(plain)
	if err != nil || u.Scheme == "" || u.Host == "" || len(plain) <= 4 {
		return "…"
	}
	return u.Scheme + "://" + u.Host + "/…" + plain[len(plain)-4:]
}

func (s *Service) encrypt(v string) (string, error) {
	if s.keyring == nil {
		return "", errors.New("no keyring configured")
	}
	return s.keyring.Encrypt(v)
}

func (s *Service) decrypt(v string) (string, error) {
	if s.keyring == nil {
		return "", errors.New("no keyring configured")
	}
	return s.keyring.Decrypt(v)
}

// Channels lists channels by creation time.
func (s *Service) Channels() ([]Channel, error) {
	rows, err := s.db.SQLDB().Query(`SELECT id, name, type, url_enc, secret_enc, enabled, created_at, updated_at
		FROM alert_channel ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Channel{}
	for rows.Next() {
		var c Channel
		var secretEnc *string
		var enabled int
		if err := rows.Scan(&c.ID, &c.Name, &c.Type, &c.URLEnc, &secretEnc, &enabled, &c.CreatedAt, &c.UpdatedAt); err != nil {
			return nil, err
		}
		c.SecretEnc = secretEnc
		c.Enabled = enabled != 0
		out = append(out, c)
	}
	return out, rows.Err()
}

// Channel loads one channel.
func (s *Service) Channel(cid string) (Channel, error) {
	var c Channel
	var secretEnc *string
	var enabled int
	err := s.db.SQLDB().QueryRow(`SELECT id, name, type, url_enc, secret_enc, enabled, created_at, updated_at
		FROM alert_channel WHERE id = ?`, cid).
		Scan(&c.ID, &c.Name, &c.Type, &c.URLEnc, &secretEnc, &enabled, &c.CreatedAt, &c.UpdatedAt)
	if err != nil {
		return Channel{}, ErrNotFound
	}
	c.SecretEnc = secretEnc
	c.Enabled = enabled != 0
	return c, nil
}

// ChannelTypes are the accepted channel types.
var ChannelTypes = []string{"webhook", "feishu", "dingtalk", "wecom"}

// CreateChannel validates and stores a channel.
func (s *Service) CreateChannel(in map[string]any) (Channel, error) {
	now := s.now()
	c := Channel{ID: id.New("ch"), Enabled: true, CreatedAt: now, UpdatedAt: now}
	if err := s.applyChannel(&c, in, true); err != nil {
		return Channel{}, err
	}
	if err := s.saveChannel(c); err != nil {
		return Channel{}, err
	}
	return c, nil
}

// UpdateChannel applies a partial update.
func (s *Service) UpdateChannel(cid string, in map[string]any) (Channel, error) {
	c, err := s.Channel(cid)
	if err != nil {
		return Channel{}, err
	}
	if err := s.applyChannel(&c, in, false); err != nil {
		return Channel{}, err
	}
	c.UpdatedAt = s.now()
	if err := s.saveChannel(c); err != nil {
		return Channel{}, err
	}
	return c, nil
}

// DeleteChannel removes a channel and drops it from every rule.
func (s *Service) DeleteChannel(cid string) error {
	if _, err := s.Channel(cid); err != nil {
		return err
	}
	if _, err := s.db.SQLDB().Exec(`DELETE FROM alert_channel WHERE id = ?`, cid); err != nil {
		return err
	}
	rules, err := s.Rules()
	if err != nil {
		return err
	}
	for _, r := range rules {
		filtered := make([]string, 0, len(r.Channels))
		for _, id := range r.Channels {
			if id != cid {
				filtered = append(filtered, id)
			}
		}
		if len(filtered) != len(r.Channels) {
			r.Channels = filtered
			if err := s.saveRule(r); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Service) applyChannel(c *Channel, in map[string]any, create bool) error {
	if raw, ok := in["name"]; ok {
		name, ok := raw.(string)
		if !ok || name == "" {
			return invalid("name")
		}
		c.Name = name
	} else if create {
		return missing("name")
	}
	if raw, ok := in["type"]; ok {
		typ, ok := raw.(string)
		if !ok || !contains(ChannelTypes, typ) {
			return invalid("type")
		}
		c.Type = typ
	} else if create {
		return missing("type")
	}
	if raw, ok := in["url"]; ok {
		text, ok := raw.(string)
		if !ok {
			return invalid("url")
		}
		u, err := url.Parse(text)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return invalid("url")
		}
		enc, err := s.encrypt(text)
		if err != nil {
			return err
		}
		c.URLEnc = enc
	} else if create {
		return missing("url")
	}
	if raw, ok := in["secret"]; ok {
		switch v := raw.(type) {
		case nil:
			c.SecretEnc = nil
		case string:
			if v == "" {
				c.SecretEnc = nil
			} else {
				enc, err := s.encrypt(v)
				if err != nil {
					return err
				}
				c.SecretEnc = &enc
			}
		default:
			return invalid("secret")
		}
	}
	if raw, ok := in["enabled"]; ok {
		v, ok := raw.(bool)
		if !ok {
			return invalid("enabled")
		}
		c.Enabled = v
	}
	return nil
}

func (s *Service) saveChannel(c Channel) error {
	_, err := s.db.SQLDB().Exec(`INSERT INTO alert_channel
		(id, name, type, url_enc, secret_enc, enabled, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET name = excluded.name, type = excluded.type,
		  url_enc = excluded.url_enc, secret_enc = excluded.secret_enc, enabled = excluded.enabled,
		  updated_at = excluded.updated_at`,
		c.ID, c.Name, c.Type, c.URLEnc, c.SecretEnc, c.Enabled, c.CreatedAt, c.UpdatedAt)
	return err
}

// RuleToMap renders a rule.
func RuleToMap(r Rule) map[string]any {
	var threshold any
	if r.Threshold != nil {
		threshold = *r.Threshold
	}
	channels := r.Channels
	if channels == nil {
		channels = []string{}
	}
	return map[string]any{
		"id":         r.ID,
		"event":      r.Event,
		"threshold":  threshold,
		"channels":   channels,
		"enabled":    r.Enabled,
		"created_at": r.CreatedAt,
		"updated_at": r.UpdatedAt,
	}
}

// Rules lists rules by creation time.
func (s *Service) Rules() ([]Rule, error) {
	rows, err := s.db.SQLDB().Query(`SELECT id, event, threshold, channels, enabled, created_at, updated_at
		FROM alert_rule ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Rule{}
	for rows.Next() {
		var r Rule
		var threshold *float64
		var channels string
		var enabled int
		if err := rows.Scan(&r.ID, &r.Event, &threshold, &channels, &enabled, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, err
		}
		r.Threshold = threshold
		r.Enabled = enabled != 0
		_ = json.Unmarshal([]byte(channels), &r.Channels)
		if r.Channels == nil {
			r.Channels = []string{}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Service) rule(rid string) (Rule, error) {
	rules, err := s.Rules()
	if err != nil {
		return Rule{}, err
	}
	for _, r := range rules {
		if r.ID == rid {
			return r, nil
		}
	}
	return Rule{}, ErrNotFound
}

// CreateRule validates and stores a rule.
func (s *Service) CreateRule(in map[string]any) (Rule, error) {
	now := s.now()
	r := Rule{ID: id.New("rule"), Enabled: true, CreatedAt: now, UpdatedAt: now}
	if err := s.applyRule(&r, in, true); err != nil {
		return Rule{}, err
	}
	if err := s.saveRule(r); err != nil {
		return Rule{}, err
	}
	s.refreshRules()
	return r, nil
}

// UpdateRule applies a partial update.
func (s *Service) UpdateRule(rid string, in map[string]any) (Rule, error) {
	r, err := s.rule(rid)
	if err != nil {
		return Rule{}, err
	}
	if err := s.applyRule(&r, in, false); err != nil {
		return Rule{}, err
	}
	r.UpdatedAt = s.now()
	if err := s.saveRule(r); err != nil {
		return Rule{}, err
	}
	s.refreshRules()
	return r, nil
}

// DeleteRule removes a rule.
func (s *Service) DeleteRule(rid string) error {
	if _, err := s.rule(rid); err != nil {
		return err
	}
	if _, err := s.db.SQLDB().Exec(`DELETE FROM alert_rule WHERE id = ?`, rid); err != nil {
		return err
	}
	s.refreshRules()
	return nil
}

func (s *Service) applyRule(r *Rule, in map[string]any, create bool) error {
	if raw, ok := in["event"]; ok {
		event, ok := raw.(string)
		if !ok || !contains(Events, event) {
			return invalid("event")
		}
		r.Event = event
		r.Threshold = DefaultThreshold(event)
	} else if create {
		return missing("event")
	}
	if raw, ok := in["threshold"]; ok {
		if raw == nil {
			r.Threshold = DefaultThreshold(r.Event)
		} else {
			value, ok := toFloat(raw)
			if !ok || value <= 0 {
				return invalid("threshold")
			}
			r.Threshold = &value
		}
	}
	if raw, ok := in["channels"]; ok {
		list, ok := raw.([]any)
		if !ok {
			return invalid("channels")
		}
		out := make([]string, 0, len(list))
		for _, item := range list {
			cid, ok := item.(string)
			if !ok {
				return invalid("channels")
			}
			if _, err := s.Channel(cid); err != nil {
				return invalid("channels")
			}
			out = append(out, cid)
		}
		sort.Strings(out)
		r.Channels = dedupe(out)
	}
	if raw, ok := in["enabled"]; ok {
		v, ok := raw.(bool)
		if !ok {
			return invalid("enabled")
		}
		r.Enabled = v
	}
	return nil
}

func (s *Service) saveRule(r Rule) error {
	channels, _ := json.Marshal(r.Channels)
	_, err := s.db.SQLDB().Exec(`INSERT INTO alert_rule
		(id, event, threshold, channels, enabled, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET event = excluded.event, threshold = excluded.threshold,
		  channels = excluded.channels, enabled = excluded.enabled, updated_at = excluded.updated_at`,
		r.ID, r.Event, r.Threshold, string(channels), r.Enabled, r.CreatedAt, r.UpdatedAt)
	return err
}

// History returns the latest notifications, newest first (lg_store:alerts).
func (s *Service) History(limit int) ([]map[string]any, error) {
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	rows, err := s.db.SQLDB().Query(`SELECT payload FROM alert_history ORDER BY ts DESC, id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var payload string
		if err := rows.Scan(&payload); err != nil {
			return nil, err
		}
		var rec map[string]any
		if json.Unmarshal([]byte(payload), &rec) == nil {
			out = append(out, rec)
		}
	}
	return out, rows.Err()
}

// TestChannel sends one test notification without retrying or recording it.
func (s *Service) TestChannel(cid string) (bool, string, error) {
	c, err := s.Channel(cid)
	if err != nil {
		return false, "", err
	}
	if err := s.sendChannel(context.Background(), c, notification{
		Event: "test", Level: "info", Title: "LiteGate test alert",
		Text: "This is a test alert from LiteGate.", Data: map[string]any{},
	}); err != nil {
		return false, err.Error(), nil
	}
	return true, "", nil
}

// Notify queues one event notification if an enabled rule matches it.
func (s *Service) Notify(event, level, title, text string, data map[string]any) {
	s.notifyObserver(event, level, title, text, data)
	if !s.HasRules(event) {
		return
	}
	channels := []string{}
	for _, r := range s.rulesCached() {
		if r.Enabled && r.Event == event {
			channels = append(channels, r.Channels...)
		}
	}
	if len(channels) == 0 {
		return
	}
	rec := notification{Event: event, Level: level, Title: title, Text: text, Data: data}
	s.mu.Lock()
	ch := s.send
	s.mu.Unlock()
	if ch == nil {
		go s.deliver(rec)
		return
	}
	select {
	case ch <- rec:
	default:
		s.log.Warn("alert sender queue full, dropping notification", "event", event)
	}
}

// Threshold reports the first enabled rule threshold for an event.
func (s *Service) Threshold(event string) (float64, bool) {
	for _, r := range s.rulesCached() {
		if r.Enabled && r.Event == event && r.Threshold != nil {
			return *r.Threshold, true
		}
	}
	return 0, false
}

// TargetResult feeds one upstream attempt into the upstream_down rule.
func (s *Service) TargetResult(credential, model, outcome, message string) {
	if outcome == "client" || outcome == "client_closed" {
		return
	}
	key := credential + "\x00" + model
	threshold, ok := s.Threshold("upstream_down")
	if !ok {
		return
	}
	s.mu.Lock()
	if outcome == "ok" {
		s.down[key] = 0
		s.mu.Unlock()
		return
	}
	s.down[key]++
	n := s.down[key]
	s.mu.Unlock()
	if float64(n) != threshold {
		return
	}
	s.Notify("upstream_down", "critical",
		"Upstream target failing",
		fmt.Sprintf("%s / %s failed %d consecutive times: %s", credential, model, n, message),
		map[string]any{"credential": credential, "upstream_model": model, "failures": n})
}

func (s *Service) deliver(n notification) {
	targets := []string{}
	for _, r := range s.rulesCached() {
		if r.Enabled && r.Event == n.Event {
			targets = append(targets, r.Channels...)
		}
	}
	targets = dedupe(targets)
	if len(targets) == 0 {
		return
	}
	rec := map[string]any{
		"id": id.New("alert"), "ts": s.now(), "event": n.Event, "level": n.Level,
		"title": n.Title, "text": n.Text, "data": n.Data,
	}
	deliveries := make([]map[string]any, 0, len(targets))
	for _, cid := range targets {
		c, err := s.Channel(cid)
		if err != nil {
			continue
		}
		status := "sent"
		var sendErr string
		for attempt := 0; attempt < 3; attempt++ {
			if sendErr = s.trySend(c, n); sendErr == "" {
				status = "sent"
				break
			}
			status = "failed"
			time.Sleep(time.Duration(attempt+1) * time.Second)
		}
		d := map[string]any{"channel": cid, "status": status}
		if sendErr != "" {
			d["error"] = sendErr
		}
		deliveries = append(deliveries, d)
	}
	rec["deliveries"] = deliveries
	raw, _ := json.Marshal(rec)
	_, _ = s.db.SQLDB().Exec(`INSERT INTO alert_history (id, ts, event, payload) VALUES (?, ?, ?, ?)`,
		rec["id"], rec["ts"], n.Event, string(raw))
}

func (s *Service) trySend(c Channel, n notification) string {
	err := s.sendChannel(context.Background(), c, n)
	if err != nil {
		return err.Error()
	}
	return ""
}

func (s *Service) sendChannel(ctx context.Context, c Channel, n notification) error {
	plain, err := s.decrypt(c.URLEnc)
	if err != nil {
		return errors.New("channel URL is not decryptable")
	}
	secretPlain := ""
	if c.SecretEnc != nil {
		if secretPlain, err = s.decrypt(*c.SecretEnc); err != nil {
			return errors.New("channel secret is not decryptable")
		}
	}
	text := n.Title
	if n.Text != "" {
		text += "\n" + n.Text
	}
	var payload map[string]any
	switch c.Type {
	case "feishu":
		payload = map[string]any{
			"msg_type": "text",
			"content":  map[string]any{"text": text},
		}
		if secretPlain != "" {
			ts := fmt.Sprint(time.Now().Unix())
			payload["timestamp"] = ts
			payload["sign"] = feishuSign(ts, secretPlain)
		}
	case "dingtalk":
		payload = map[string]any{
			"msgtype": "text",
			"text":    map[string]any{"content": text},
		}
		if secretPlain != "" {
			ts := time.Now().UnixMilli()
			payload["timestamp"] = ts
			payload["sign"] = dingtalkSign(ts, secretPlain, plain)
		}
	case "wecom":
		payload = map[string]any{
			"msgtype": "text",
			"text":    map[string]any{"content": text},
		}
	default:
		payload = map[string]any{
			"event": n.Event, "level": n.Level, "title": n.Title, "text": n.Text, "data": n.Data,
			"ts": time.Now().UnixMilli(),
		}
	}
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, plain, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("content-type", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("channel returned HTTP %d", resp.StatusCode)
	}
	return nil
}

func feishuSign(ts, secret string) string {
	mac := hmac.New(sha256.New, []byte(ts+"\n"+secret))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func dingtalkSign(ts int64, secret, webhook string) string {
	_ = webhook
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(fmt.Sprintf("%d\n%s", ts, secret)))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func contains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func dedupe(list []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(list))
	for _, s := range list {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func toFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case json.Number:
		n, err := x.Float64()
		return n, err == nil
	default:
		return 0, false
	}
}

// Describe renders any validation error for the API envelope.
func Describe(err error) string {
	if err == nil {
		return ""
	}
	var e *Error
	if errors.As(err, &e) {
		return e.Error()
	}
	if errors.Is(err, ErrNotFound) {
		return "Not found"
	}
	return strings.TrimSpace(err.Error())
}
