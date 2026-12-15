-- Schema 2: runtime request logs, full-text search, session summaries and the
-- extra usage counters the console reads.
--
-- request_message (log_id, seq, role, body) was never written by M0. The
-- recorded conversation is one JSON document per request ({request, response}),
-- so it is replaced by log_message. Runtime data may be reset freely: the
-- migration policy only carries configuration over (see the milestone plan).

DROP TABLE IF EXISTS request_message;

CREATE TABLE IF NOT EXISTS log_message (
    log_id TEXT PRIMARY KEY,
    body   TEXT NOT NULL
);

ALTER TABLE request_log ADD COLUMN error TEXT;
ALTER TABLE request_log ADD COLUMN tags TEXT NOT NULL DEFAULT '[]';
ALTER TABLE request_log ADD COLUMN redacted INTEGER NOT NULL DEFAULT 0;
ALTER TABLE request_log ADD COLUMN upstream_model TEXT;

CREATE INDEX IF NOT EXISTS idx_request_log_errors ON request_log (ts) WHERE error IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_request_log_id_asc ON request_log (id);
CREATE INDEX IF NOT EXISTS idx_request_log_client_ts ON request_log (client, ts);
CREATE INDEX IF NOT EXISTS idx_request_log_credential_ts ON request_log (credential, ts);
CREATE INDEX IF NOT EXISTS idx_request_log_model_ts ON request_log (upstream_model, ts);

CREATE TABLE IF NOT EXISTS request_log_tag (
    log_id TEXT NOT NULL,
    tag    TEXT NOT NULL,
    ts     INTEGER NOT NULL,
    PRIMARY KEY (log_id, tag)
);

CREATE INDEX IF NOT EXISTS idx_request_log_tag_tag_ts ON request_log_tag (tag, ts);

ALTER TABLE usage_hour ADD COLUMN cache_read INTEGER NOT NULL DEFAULT 0;
ALTER TABLE usage_hour ADD COLUMN cache_write INTEGER NOT NULL DEFAULT 0;
ALTER TABLE usage_hour ADD COLUMN cache_hits INTEGER NOT NULL DEFAULT 0;
ALTER TABLE usage_hour ADD COLUMN saved_usd REAL NOT NULL DEFAULT 0;
ALTER TABLE usage_hour ADD COLUMN images INTEGER NOT NULL DEFAULT 0;
ALTER TABLE usage_hour ADD COLUMN chars INTEGER NOT NULL DEFAULT 0;
ALTER TABLE usage_hour ADD COLUMN plan_requests INTEGER NOT NULL DEFAULT 0;
ALTER TABLE usage_hour ADD COLUMN plan_usd REAL NOT NULL DEFAULT 0;
ALTER TABLE usage_hour ADD COLUMN streams INTEGER NOT NULL DEFAULT 0;
ALTER TABLE usage_hour ADD COLUMN duration_ms INTEGER NOT NULL DEFAULT 0;
ALTER TABLE usage_hour ADD COLUMN lat_buckets TEXT NOT NULL DEFAULT '';
ALTER TABLE usage_hour ADD COLUMN ttft_buckets TEXT NOT NULL DEFAULT '';

CREATE TABLE IF NOT EXISTS session_summary (
    id        TEXT PRIMARY KEY,
    first_ts  INTEGER NOT NULL,
    last_ts   INTEGER NOT NULL,
    requests  INTEGER NOT NULL DEFAULT 0,
    errors    INTEGER NOT NULL DEFAULT 0,
    key_id    TEXT NOT NULL DEFAULT '',
    user_id   TEXT NOT NULL DEFAULT '',
    client    TEXT NOT NULL DEFAULT '',
    payload   TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_session_summary_last_ts ON session_summary (last_ts, id);

-- Same search fields as lg_store:search_doc/2 (lowercased last user message and
-- response); the unindexed columns carry the filters and the stable log id.
CREATE VIRTUAL TABLE IF NOT EXISTS log_search USING fts5(
    body,
    log_id UNINDEXED,
    ts UNINDEXED,
    route UNINDEXED,
    key_id UNINDEXED,
    user_id UNINDEXED,
    tokenize = 'unicode61'
);
