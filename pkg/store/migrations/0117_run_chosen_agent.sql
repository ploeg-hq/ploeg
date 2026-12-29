ALTER TABLE agent_runs ADD COLUMN chosen_agent JSONB;
ALTER TABLE agent_runs ADD CONSTRAINT agent_runs_chosen_agent_object CHECK (jsonb_typeof(chosen_agent) = 'object') NOT VALID;
ALTER TABLE agent_runs VALIDATE CONSTRAINT agent_runs_chosen_agent_object;
