-- Schema 1: configuration and metadata (maps the 17 Mnesia tables of the
-- reference implementation) plus the runtime data tables.
--
-- Configuration tables are only written by the management API. Runtime tables
-- (request_log, request_message, usage_hour, alert_history) are written by the
-- gateway pipeline in later milestones; their shape may grow with additive
-- migrations, never with in-place rewrites.

CREATE TABLE IF NOT EXISTS meta (
    key   TEXT PRIMARY KEY,
    value TEXT
);

CREATE TABLE IF NOT EXISTS setting (
    key        TEXT PRIMARY KEY,
    value      TEXT NOT NULL,
    updated_at INTEGER NOT NULL
);

-- models.dev reference catalog (L0)
CREATE TABLE IF NOT EXISTS catalog_provider (
    id        TEXT PRIMARY KEY,
    name      TEXT NOT NULL,
    npm       TEXT,
    api       TEXT,
    env       TEXT NOT NULL DEFAULT '[]',
    doc       TEXT,
    synced_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS catalog_model (
    provider  TEXT NOT NULL,
    model_id  TEXT NOT NULL,
    info      TEXT NOT NULL,
    synced_at INTEGER NOT NULL,
    PRIMARY KEY (provider, model_id)
);

CREATE INDEX IF NOT EXISTS idx_catalog_model_provider ON catalog_model (provider);

-- user overrides (L1)
CREATE TABLE IF NOT EXISTS model_overlay (
    provider   TEXT NOT NULL,
    model_id   TEXT NOT NULL,
    info       TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    PRIMARY KEY (provider, model_id)
);

CREATE INDEX IF NOT EXISTS idx_model_overlay_provider ON model_overlay (provider);

-- upstream credentials (L2)
CREATE TABLE IF NOT EXISTS credential (
    id          TEXT PRIMARY KEY,
    name        TEXT NOT NULL,
    protocol    TEXT NOT NULL,
    base_url    TEXT NOT NULL,
    api_key_enc TEXT,
    headers     TEXT NOT NULL DEFAULT '[]',
    provider    TEXT,
    options     TEXT NOT NULL DEFAULT '{}',
    enabled     INTEGER NOT NULL DEFAULT 1,
    created_at  INTEGER NOT NULL,
    updated_at  INTEGER NOT NULL
);

-- exposed models (L3); targets stay a JSON array to keep the stored shape equal
-- to the exported configuration format
CREATE TABLE IF NOT EXISTS route (
    name       TEXT PRIMARY KEY,
    targets    TEXT NOT NULL DEFAULT '[]',
    fallbacks  TEXT NOT NULL DEFAULT '[]',
    access     TEXT NOT NULL DEFAULT '"all"',
    options    TEXT NOT NULL DEFAULT '{}',
    enabled    INTEGER NOT NULL DEFAULT 1,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS route_alias (
    alias TEXT PRIMARY KEY,
    route TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_route_alias_route ON route_alias (route);

CREATE TABLE IF NOT EXISTS user (
    id            TEXT PRIMARY KEY,
    username      TEXT NOT NULL,
    password_hash TEXT NOT NULL,
    role          TEXT NOT NULL,
    enabled       INTEGER NOT NULL DEFAULT 1,
    created_at    INTEGER NOT NULL
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_user_username ON user (username);

CREATE TABLE IF NOT EXISTS api_key (
    id             TEXT PRIMARY KEY,
    hash           TEXT NOT NULL,
    prefix         TEXT NOT NULL,
    name           TEXT NOT NULL,
    user_id        TEXT,
    allowed_routes TEXT NOT NULL DEFAULT '"all"',
    max_tokens     INTEGER,
    enabled        INTEGER NOT NULL DEFAULT 1,
    expires_at     INTEGER,
    tags           TEXT NOT NULL DEFAULT '[]',
    options        TEXT NOT NULL DEFAULT '{}',
    created_at     INTEGER NOT NULL
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_api_key_hash ON api_key (hash);
CREATE INDEX IF NOT EXISTS idx_api_key_user ON api_key (user_id);

CREATE TABLE IF NOT EXISTS session (
    hash       TEXT PRIMARY KEY,
    user_id    TEXT NOT NULL,
    expires_at INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_session_user ON session (user_id);
CREATE INDEX IF NOT EXISTS idx_session_expires ON session (expires_at);

CREATE TABLE IF NOT EXISTS limit_rule (
    scope_type   TEXT NOT NULL,
    scope_a      TEXT NOT NULL,
    scope_b      TEXT NOT NULL DEFAULT '',
    rpm          INTEGER,
    tpm          INTEGER,
    max_parallel INTEGER,
    updated_at   INTEGER NOT NULL,
    PRIMARY KEY (scope_type, scope_a, scope_b)
);

CREATE TABLE IF NOT EXISTS budget (
    scope_type TEXT NOT NULL,
    scope_a    TEXT NOT NULL,
    period     TEXT NOT NULL,
    max_usd    REAL NOT NULL,
    updated_at INTEGER NOT NULL,
    PRIMARY KEY (scope_type, scope_a)
);

CREATE TABLE IF NOT EXISTS alert_channel (
    id         TEXT PRIMARY KEY,
    name       TEXT NOT NULL,
    type       TEXT NOT NULL,
    url_enc    TEXT NOT NULL,
    secret_enc TEXT,
    enabled    INTEGER NOT NULL DEFAULT 1,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS alert_rule (
    id         TEXT PRIMARY KEY,
    event      TEXT NOT NULL,
    threshold  REAL,
    channels   TEXT NOT NULL DEFAULT '[]',
    enabled    INTEGER NOT NULL DEFAULT 1,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS middleware (
    id         TEXT PRIMARY KEY,
    name       TEXT NOT NULL,
    impl       TEXT NOT NULL,
    options    TEXT NOT NULL DEFAULT '{}',
    routes     TEXT NOT NULL DEFAULT '"all"',
    position   INTEGER NOT NULL DEFAULT 0,
    enabled    INTEGER NOT NULL DEFAULT 1,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS unfit (
    credential_id  TEXT NOT NULL,
    upstream_model TEXT NOT NULL,
    feature        TEXT NOT NULL,
    message        TEXT NOT NULL,
    learned_at     INTEGER NOT NULL,
    PRIMARY KEY (credential_id, upstream_model, feature)
);

-- Runtime data -------------------------------------------------------------

CREATE TABLE IF NOT EXISTS request_log (
    id          TEXT PRIMARY KEY,
    ts          INTEGER NOT NULL,
    route       TEXT,
    model       TEXT,
    provider    TEXT,
    credential  TEXT,
    key_id      TEXT,
    user_id     TEXT,
    session     TEXT,
    client      TEXT,
    status      INTEGER,
    http_status INTEGER,
    stream      INTEGER NOT NULL DEFAULT 0,
    duration_ms INTEGER,
    tokens_in   INTEGER,
    tokens_out  INTEGER,
    cost_usd    REAL,
    payload     TEXT NOT NULL DEFAULT '{}'
);

CREATE INDEX IF NOT EXISTS idx_request_log_ts ON request_log (ts);
CREATE INDEX IF NOT EXISTS idx_request_log_key_ts ON request_log (key_id, ts);
CREATE INDEX IF NOT EXISTS idx_request_log_user_ts ON request_log (user_id, ts);
CREATE INDEX IF NOT EXISTS idx_request_log_route_ts ON request_log (route, ts);
CREATE INDEX IF NOT EXISTS idx_request_log_session ON request_log (session, ts);

CREATE TABLE IF NOT EXISTS request_message (
    log_id TEXT NOT NULL,
    seq    INTEGER NOT NULL,
    role   TEXT,
    body   TEXT NOT NULL,
    PRIMARY KEY (log_id, seq)
);

CREATE TABLE IF NOT EXISTS usage_hour (
    hour       INTEGER NOT NULL,
    key_id     TEXT NOT NULL DEFAULT '',
    user_id    TEXT NOT NULL DEFAULT '',
    route      TEXT NOT NULL DEFAULT '',
    credential TEXT NOT NULL DEFAULT '',
    model      TEXT NOT NULL DEFAULT '',
    tag        TEXT NOT NULL DEFAULT '',
    client     TEXT NOT NULL DEFAULT '',
    requests   INTEGER NOT NULL DEFAULT 0,
    errors     INTEGER NOT NULL DEFAULT 0,
    tokens_in  INTEGER NOT NULL DEFAULT 0,
    tokens_out INTEGER NOT NULL DEFAULT 0,
    cost_usd   REAL NOT NULL DEFAULT 0,
    PRIMARY KEY (hour, key_id, user_id, route, credential, model, tag, client)
);

CREATE TABLE IF NOT EXISTS alert_history (
    id      TEXT PRIMARY KEY,
    ts      INTEGER NOT NULL,
    event   TEXT NOT NULL,
    payload TEXT NOT NULL DEFAULT '{}'
);

CREATE INDEX IF NOT EXISTS idx_alert_history_ts ON alert_history (ts);

CREATE TABLE IF NOT EXISTS redact_value (
    digest     TEXT PRIMARY KEY,
    kind       TEXT NOT NULL,
    first_seen INTEGER NOT NULL,
    last_seen  INTEGER NOT NULL,
    hits       INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS search_doc (
    doc_id TEXT PRIMARY KEY,
    ts     INTEGER NOT NULL,
    body   TEXT NOT NULL
);
