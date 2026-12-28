ALTER TABLE work_targets DROP CONSTRAINT work_targets_invalid_reason_check;
ALTER TABLE work_targets ADD CONSTRAINT work_targets_invalid_reason_check
    CHECK (invalid_reason IN ('grant_revoked', 'installation_suspended', 'connection_unusable',
        'repository_gone', 'repository_moved', 'excluded'));
