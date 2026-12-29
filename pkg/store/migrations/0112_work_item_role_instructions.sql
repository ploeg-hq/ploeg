ALTER TABLE work_items ADD COLUMN role_instructions JSONB;
ALTER TABLE work_items ADD CONSTRAINT work_items_role_instructions_object CHECK (jsonb_typeof(role_instructions) = 'object') NOT VALID;
ALTER TABLE work_items VALIDATE CONSTRAINT work_items_role_instructions_object;
