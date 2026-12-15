-- Response cache (route option cache_ttl_s). Rows expire at expires_at; reads
-- treat expired rows as misses and the janitor deletes them.
CREATE TABLE IF NOT EXISTS response_cache (
    key        TEXT PRIMARY KEY,
    body       BLOB NOT NULL,
    result     TEXT NOT NULL,
    expires_at INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_response_cache_expires ON response_cache (expires_at);
