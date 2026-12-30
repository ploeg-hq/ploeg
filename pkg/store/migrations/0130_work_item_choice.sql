ALTER TABLE work_items
    ADD COLUMN chosen_at TIMESTAMPTZ,
    ADD COLUMN chosen_by TEXT;
