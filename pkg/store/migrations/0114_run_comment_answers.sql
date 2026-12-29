ALTER TABLE agent_runs
    ADD COLUMN comment_answers JSONB CHECK (comment_answers IS NULL OR jsonb_typeof(comment_answers) = 'array');
