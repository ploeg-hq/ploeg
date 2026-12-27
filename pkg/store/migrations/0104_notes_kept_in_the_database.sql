-- ADR-0212: ploegd keeps Work Item Notes in its own database. settled_seq is
-- the position at which a note was reconciled with the notes on its subject;
-- a Run reads only settled notes, and the highest position is the revision
-- its briefing names. A note that only reached a notes graph has none until
-- ploegd takes it over.
CREATE SEQUENCE work_item_note_settlements;

ALTER TABLE work_item_note_outbox ADD COLUMN settled_seq BIGINT UNIQUE;

CREATE INDEX work_item_note_outbox_by_root ON work_item_note_outbox (root_work_item_id) WHERE settled_seq IS NOT NULL;
CREATE INDEX work_item_note_outbox_by_repository ON work_item_note_outbox (repository) WHERE settled_seq IS NOT NULL AND level = 'repository';
CREATE INDEX work_item_note_outbox_by_subject ON work_item_note_outbox (subject) WHERE settled_seq IS NOT NULL;
CREATE INDEX work_item_note_outbox_to_take_over ON work_item_note_outbox (written_at, id) WHERE written_at IS NOT NULL AND settled_seq IS NULL;
