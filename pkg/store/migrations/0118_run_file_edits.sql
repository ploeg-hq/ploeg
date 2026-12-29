CREATE TABLE run_file_edits (
    run_id  BIGINT      NOT NULL REFERENCES agent_runs (id) ON DELETE CASCADE,
    path    TEXT        NOT NULL CHECK (length(path) BETWEEN 1 AND 1000),
    patch   TEXT        NOT NULL CHECK (length(patch) BETWEEN 1 AND 4000),
    seen_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (run_id, path)
);
