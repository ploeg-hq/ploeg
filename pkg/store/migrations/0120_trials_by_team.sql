CREATE INDEX work_items_trial ON work_items (team, trial) WHERE trial IS NOT NULL;
CREATE INDEX agent_runs_trial ON agent_runs (team, trial) WHERE trial IS NOT NULL;
