CREATE INDEX work_items_trial ON work_items (team, trial) WHERE trial IS NOT NULL;
