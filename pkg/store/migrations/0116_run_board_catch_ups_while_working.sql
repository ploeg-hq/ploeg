ALTER TABLE run_board_catch_ups
    DROP CONSTRAINT run_board_catch_ups_checkpoint_check,
    DROP CONSTRAINT run_board_catch_ups_delivery_check,
    ADD CONSTRAINT run_board_catch_ups_checkpoint_check CHECK (checkpoint IN ('refresh', 'before_finish', 'while_working')) NOT VALID,
    ADD CONSTRAINT run_board_catch_ups_delivery_check CHECK (delivery IN ('file', 'prompt', 'next_round', 'message')) NOT VALID;
