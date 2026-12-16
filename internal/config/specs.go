package config

// Kind is the value type of a configuration key. It mirrors the Erlang
// implementation's coercion rules (integer / float / boolean / binary / atom
// with a fixed choice list).
type Kind uint8

const (
	KindInt Kind = iota
	KindFloat
	KindBool
	KindString
	KindEnum
)

// Spec describes a single configuration key.
type Spec struct {
	Key     string
	Kind    Kind
	Default any
	Choices []string
}

// Specs holds every supported key, sorted by name. Only keys declared here can
// be read or written; unknown keys are rejected so that typos never take effect
// silently.
var Specs = []Spec{
	{Key: "alert_language", Kind: KindEnum, Default: "zh", Choices: []string{"zh", "en"}},
	{Key: "alert_recover_ms", Kind: KindInt, Default: int64(60000)},
	{Key: "alert_silence_ms", Kind: KindInt, Default: int64(1800000)},
	{Key: "allow_insecure_bind", Kind: KindBool, Default: false},
	{Key: "backup_enabled", Kind: KindBool, Default: false},
	{Key: "backup_interval_h", Kind: KindInt, Default: int64(24)},
	{Key: "backup_keep", Kind: KindInt, Default: int64(14)},
	{Key: "backup_passphrase", Kind: KindString, Default: ""},
	{Key: "balance_poll_interval_ms", Kind: KindInt, Default: int64(1800000)},
	{Key: "catalog_fetch_timeout_ms", Kind: KindInt, Default: int64(900000)},
	{Key: "catalog_import_timeout_ms", Kind: KindInt, Default: int64(900000)},
	{Key: "catalog_sync_interval_ms", Kind: KindInt, Default: int64(0)},
	{Key: "catalog_url", Kind: KindString, Default: "https://models.dev/api.json"},
	{Key: "console_auth", Kind: KindBool, Default: false},
	{Key: "data_dir", Kind: KindString, Default: "data"},
	{Key: "decision_min_prob", Kind: KindFloat, Default: 0.7},
	{Key: "decision_timeout_ms", Kind: KindInt, Default: int64(3000)},
	{Key: "error_explain", Kind: KindBool, Default: true},
	{Key: "error_show_credential", Kind: KindBool, Default: false},
	{Key: "http_bind", Kind: KindString, Default: "127.0.0.1"},
	{Key: "http_max_connections", Kind: KindInt, Default: int64(16384)},
	{Key: "http_port", Kind: KindInt, Default: int64(4000)},
	{Key: "intent_timeout_ms", Kind: KindInt, Default: int64(8000)},
	{Key: "keepalive_ms", Kind: KindInt, Default: int64(15000)},
	{Key: "laya_enabled", Kind: KindBool, Default: true},
	{Key: "laya_min_prob", Kind: KindFloat, Default: 0.7},
	{Key: "laya_timeout_ms", Kind: KindInt, Default: int64(2000)},
	{Key: "laya_url", Kind: KindString, Default: "http://laya:4001"},
	{Key: "live_text_for_users", Kind: KindBool, Default: true},
	{Key: "log_retention_days", Kind: KindInt, Default: int64(30)},
	{Key: "loop_repeat", Kind: KindInt, Default: int64(30)},
	{Key: "max_body_bytes", Kind: KindInt, Default: int64(32 * 1024 * 1024)},
	{Key: "metrics_token", Kind: KindString, Default: ""},
	{Key: "middleware_plugin_dir", Kind: KindString, Default: ""},
	{Key: "otlp_bodies", Kind: KindBool, Default: false},
	{Key: "otlp_enabled", Kind: KindBool, Default: false},
	{Key: "otlp_endpoint", Kind: KindString, Default: ""},
	{Key: "otlp_headers", Kind: KindString, Default: ""},
	{Key: "otlp_metrics_enabled", Kind: KindBool, Default: false},
	{Key: "otlp_metrics_interval_ms", Kind: KindInt, Default: int64(60000)},
	{Key: "otlp_queue_max_bytes", Kind: KindInt, Default: int64(67108864)},
	{Key: "out_rate_enabled", Kind: KindBool, Default: true},
	{Key: "out_rate_factor", Kind: KindFloat, Default: 0.7},
	{Key: "out_rate_min_rpm", Kind: KindInt, Default: int64(6)},
	{Key: "out_rate_recovery_ms", Kind: KindInt, Default: int64(120000)},
	{Key: "out_rate_wait", Kind: KindEnum, Default: "queue", Choices: []string{"queue", "fail"}},
	{Key: "patience_ms", Kind: KindInt, Default: int64(2000)},
	{Key: "patience_rounds", Kind: KindInt, Default: int64(1)},
	{Key: "plan_poll_interval_ms", Kind: KindInt, Default: int64(300000)},
	{Key: "probe_interval_ms", Kind: KindInt, Default: int64(0)},
	{Key: "queue_limit", Kind: KindInt, Default: int64(32)},
	{Key: "queue_wait_ms", Kind: KindInt, Default: int64(30000)},
	{Key: "reasoning_guard_tokens", Kind: KindInt, Default: int64(16000)},
	{Key: "record_messages", Kind: KindBool, Default: true},
	{Key: "redact_config", Kind: KindString, Default: ""},
	{Key: "redact_ner", Kind: KindBool, Default: true},
	{Key: "redact_ner_on_fail", Kind: KindEnum, Default: "rules", Choices: []string{"rules", "block"}},
	{Key: "redact_ner_timeout_ms", Kind: KindInt, Default: int64(3000)},
	{Key: "redact_pii", Kind: KindString, Default: ""},
	{Key: "redact_rules", Kind: KindString, Default: ""},
	{Key: "route_cooldown_ms", Kind: KindInt, Default: int64(10000)},
	{Key: "route_max_attempts", Kind: KindInt, Default: int64(3)},
	{Key: "session_ttl_ms", Kind: KindInt, Default: int64(7 * 24 * 3600 * 1000)},
	{Key: "shutdown_drain_ms", Kind: KindInt, Default: int64(20000)},
	{Key: "slm_concurrency", Kind: KindInt, Default: int64(2)},
	{Key: "slm_enabled", Kind: KindBool, Default: false},
	{Key: "slm_min_prob", Kind: KindFloat, Default: 0.6},
	{Key: "slm_model", Kind: KindString, Default: ""},
	{Key: "slm_timeout_ms", Kind: KindInt, Default: int64(3000)},
	{Key: "slm_url", Kind: KindString, Default: "http://slm:4002"},
	{Key: "sse_max_event_bytes", Kind: KindInt, Default: int64(8 * 1024 * 1024)},
	{Key: "store_queue_hard", Kind: KindInt, Default: int64(50000)},
	{Key: "store_queue_soft", Kind: KindInt, Default: int64(5000)},
	{Key: "stream_hold_max_ms", Kind: KindInt, Default: int64(300000)},
	{Key: "stream_hold_ms", Kind: KindInt, Default: int64(15000)},
	{Key: "stream_idle_timeout_ms", Kind: KindInt, Default: int64(120000)},
	{Key: "stream_max_ms", Kind: KindInt, Default: int64(1800000)},
	{Key: "timezone_offset_min", Kind: KindInt, Default: int64(480)},
	{Key: "tls_cert_file", Kind: KindString, Default: ""},
	{Key: "tls_enabled", Kind: KindBool, Default: false},
	{Key: "tls_key_file", Kind: KindString, Default: ""},
	{Key: "tls_port", Kind: KindInt, Default: int64(443)},
	{Key: "upstream_connect_timeout_ms", Kind: KindInt, Default: int64(10000)},
	{Key: "upstream_max_body_bytes", Kind: KindInt, Default: int64(67108864)},
	{Key: "upstream_pool_idle_max", Kind: KindInt, Default: int64(128)},
	{Key: "upstream_timeout_ms", Kind: KindInt, Default: int64(300000)},
	{Key: "usage_retention_days", Kind: KindInt, Default: int64(400)},
	{Key: "user_agent", Kind: KindString, Default: "BeamAI LiteGate"},
}

// RestartKeys are read once at startup; changing them requires a restart.
var RestartKeys = []string{
	"data_dir", "http_port", "http_bind", "http_max_connections",
	"tls_enabled", "tls_port", "tls_cert_file", "tls_key_file", "slm_concurrency",
}

// ReadOnlyKeys cannot be changed through the API.
var ReadOnlyKeys = []string{"data_dir", "http_port"}

// IsRestartKey reports whether the key is only read at startup.
func IsRestartKey(key string) bool {
	for _, k := range RestartKeys {
		if k == key {
			return true
		}
	}
	return false
}

// IsReadOnlyKey reports whether the key cannot be written through the API.
func IsReadOnlyKey(key string) bool {
	for _, k := range ReadOnlyKeys {
		if k == key {
			return true
		}
	}
	return false
}
