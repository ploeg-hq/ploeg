-- ADR-0234: a reading of somebody else's pull request can stay in Ploeg, and
-- each Shift keeps the head and the review threads its reader was given.
ALTER TABLE work_items ADD COLUMN silent BOOLEAN NOT NULL DEFAULT false;

CREATE TABLE pull_request_readings (
    shift_id       BIGINT      PRIMARY KEY REFERENCES shifts (id) ON DELETE CASCADE,
    head_sha       TEXT        NOT NULL,
    updated_at     TIMESTAMPTZ NOT NULL,
    threads        JSONB       NOT NULL CHECK (jsonb_typeof(threads) = 'array'),
    threads_unread BOOLEAN     NOT NULL,
    read_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);
