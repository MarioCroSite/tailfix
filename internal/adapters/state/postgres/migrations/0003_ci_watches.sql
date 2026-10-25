CREATE TABLE ci_watches (
    repo        TEXT NOT NULL,
    pr_number   INT NOT NULL,
    signature   TEXT NOT NULL,
    branch      TEXT NOT NULL,
    last_sha    TEXT NOT NULL,
    attempts    INT NOT NULL DEFAULT 0,
    rerun_done  BOOLEAN NOT NULL DEFAULT false,
    state       TEXT NOT NULL,
    started_at  TIMESTAMPTZ NOT NULL,
    checked_at  TIMESTAMPTZ,
    history     JSONB NOT NULL DEFAULT '[]',
    PRIMARY KEY (repo, pr_number)
);

CREATE INDEX ci_watches_state ON ci_watches (state);
