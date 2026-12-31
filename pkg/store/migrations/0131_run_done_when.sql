ALTER TABLE agent_runs
    ADD COLUMN done_when JSONB CHECK (done_when IS NULL OR jsonb_typeof(done_when) = 'array');
