CREATE TABLE signature_items (
    repo      TEXT NOT NULL,
    signature TEXT NOT NULL,
    number    INT NOT NULL,
    url       TEXT NOT NULL,
    is_pr     BOOLEAN NOT NULL,
    PRIMARY KEY (repo, signature, number)
);

CREATE TABLE signature_backoff (
    repo      TEXT NOT NULL,
    signature TEXT NOT NULL,
    until_ns  BIGINT NOT NULL,
    PRIMARY KEY (repo, signature)
);

CREATE TABLE signature_occurrences (
    repo       TEXT NOT NULL,
    signature  TEXT NOT NULL,
    first_seen TIMESTAMPTZ NOT NULL,
    last_seen  TIMESTAMPTZ NOT NULL,
    total      BIGINT NOT NULL,
    PRIMARY KEY (repo, signature)
);
