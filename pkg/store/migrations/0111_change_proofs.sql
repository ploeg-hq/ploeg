CREATE TABLE change_proofs (
    shift_id      BIGINT      NOT NULL REFERENCES shifts (id) ON DELETE CASCADE,
    head_sha      TEXT        NOT NULL,
    work_item_id  BIGINT      NOT NULL REFERENCES work_items (id) ON DELETE CASCADE,
    forge         TEXT        NOT NULL,
    repo          TEXT        NOT NULL,
    pull_request  INTEGER     NOT NULL,
    state         TEXT        NOT NULL CHECK (state IN ('described', 'making', 'made', 'missing')),
    job_id        BIGINT,
    job_url       TEXT        NOT NULL DEFAULT '',
    reason        TEXT        NOT NULL DEFAULT '',
    proof         JSONB       NOT NULL,
    waiting_since TIMESTAMPTZ NOT NULL DEFAULT now(),
    settled_at    TIMESTAMPTZ,
    PRIMARY KEY (shift_id, head_sha)
);

CREATE INDEX change_proofs_by_work_item ON change_proofs (work_item_id, waiting_since DESC);
