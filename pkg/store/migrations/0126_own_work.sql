CREATE TABLE own_work (
    work_item_id        BIGINT      PRIMARY KEY REFERENCES work_items (id) ON DELETE CASCADE,
    person              TEXT        NOT NULL,
    consumer            TEXT        NOT NULL,
    request_id          TEXT        NOT NULL,
    fingerprint         TEXT        NOT NULL,
    branch              TEXT        NOT NULL,
    review_when_opened  BOOLEAN     NOT NULL DEFAULT false,
    started_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    pull_request        INTEGER     NOT NULL DEFAULT 0,
    pull_request_url    TEXT        NOT NULL DEFAULT '',
    pull_request_at     TIMESTAMPTZ,
    review_requested_at TIMESTAMPTZ,
    handed_over_at      TIMESTAMPTZ,
    UNIQUE (consumer, request_id)
);

CREATE INDEX own_work_without_pull_request ON own_work (work_item_id) WHERE handed_over_at IS NULL AND pull_request = 0;

ALTER TABLE shifts ADD COLUMN reads_own_work BOOLEAN NOT NULL DEFAULT false;
