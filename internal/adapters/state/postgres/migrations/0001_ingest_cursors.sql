CREATE TABLE ingest_cursors (
    source     TEXT PRIMARY KEY,
    cursor_ns  BIGINT NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
