CREATE TABLE run_messages (
    id           BIGSERIAL   PRIMARY KEY,
    run_id       BIGINT      NOT NULL REFERENCES agent_runs (id) ON DELETE CASCADE,
    work_item_id BIGINT      NOT NULL REFERENCES work_items (id) ON DELETE CASCADE,
    message_key  TEXT        NOT NULL CHECK (length(message_key) BETWEEN 1 AND 32),
    addressee    TEXT        NOT NULL CHECK (length(addressee) <= 64),
    text         TEXT        NOT NULL CHECK (length(text) BETWEEN 1 AND 2000),
    said_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (run_id, message_key)
);

CREATE INDEX run_messages_by_work_item ON run_messages (work_item_id, id);
