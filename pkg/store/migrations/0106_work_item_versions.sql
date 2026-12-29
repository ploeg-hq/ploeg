ALTER TABLE work_items ADD COLUMN version_of BIGINT;
ALTER TABLE work_items
    ADD CONSTRAINT work_items_version_of_fkey FOREIGN KEY (version_of) REFERENCES work_items (id) ON DELETE SET NULL NOT VALID,
    ADD CONSTRAINT work_items_version_of_another CHECK (version_of <> id) NOT VALID;
