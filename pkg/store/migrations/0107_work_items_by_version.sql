ALTER TABLE work_items VALIDATE CONSTRAINT work_items_version_of_fkey;
ALTER TABLE work_items VALIDATE CONSTRAINT work_items_version_of_another;

CREATE INDEX work_items_by_version_of ON work_items (version_of) WHERE version_of IS NOT NULL;
