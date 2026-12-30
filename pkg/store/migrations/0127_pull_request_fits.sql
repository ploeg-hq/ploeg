CREATE TABLE pull_request_fits (
    work_item_id BIGINT      PRIMARY KEY REFERENCES work_items (id) ON DELETE CASCADE,
    number       INT         NOT NULL CHECK (number > 0),
    head_sha     TEXT        NOT NULL CHECK (length(head_sha) BETWEEN 1 AND 128),
    beside       JSONB       NOT NULL CHECK (jsonb_typeof(beside) = 'array'),
    untried      INT         NOT NULL DEFAULT 0 CHECK (untried >= 0),
    checked_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);
