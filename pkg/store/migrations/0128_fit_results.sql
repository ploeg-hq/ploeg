ALTER TABLE pull_request_fits ADD COLUMN asked INT[] NOT NULL DEFAULT '{}';

CREATE INDEX audit_log_pull_request_conflicted ON audit_log (at) WHERE action = 'pull_request.conflicted';
