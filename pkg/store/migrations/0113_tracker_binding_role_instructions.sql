ALTER TABLE tracker_bindings
    ADD COLUMN role_instructions JSONB CHECK (jsonb_typeof(role_instructions) = 'object');
