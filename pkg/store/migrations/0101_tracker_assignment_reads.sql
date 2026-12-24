CREATE TABLE tracker_assignment_reads (
    provider text NOT NULL,
    scope_id text NOT NULL,
    assigned text[] NOT NULL,
    read_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (provider, scope_id)
);
