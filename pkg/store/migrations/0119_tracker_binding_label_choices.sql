ALTER TABLE tracker_bindings
    ADD COLUMN label_choices JSONB CHECK (jsonb_typeof(label_choices) = 'array');
