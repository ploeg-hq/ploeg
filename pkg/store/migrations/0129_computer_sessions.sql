ALTER TABLE agent_runs DROP CONSTRAINT agent_runs_carrier_check;
ALTER TABLE agent_runs ADD CONSTRAINT agent_runs_carrier_check CHECK (carrier IN ('client', 'routine', 'own-computer'));

CREATE TABLE computer_sessions (
    id          TEXT PRIMARY KEY,
    run_id      BIGINT NOT NULL REFERENCES agent_runs (id) ON DELETE CASCADE,
    person      TEXT NOT NULL,
    ticket_hash BYTEA NOT NULL UNIQUE,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    claim_by    TIMESTAMPTZ NOT NULL,
    claimed_at  TIMESTAMPTZ,
    ended_at    TIMESTAMPTZ
);

CREATE INDEX computer_sessions_run ON computer_sessions (run_id);
