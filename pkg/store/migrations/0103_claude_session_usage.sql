-- ADR-0084: what the session used, as the runner's hook counted it from
-- Claude Code's own transcript. The Run's outcome copies it to
-- agent_runs.usage, which dashboards read; this column is not granted.
ALTER TABLE claude_sessions ADD COLUMN usage JSONB;
