CREATE INDEX agent_runs_trial ON agent_runs (team, trial) WHERE trial IS NOT NULL;
