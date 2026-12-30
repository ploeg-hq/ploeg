package store

import (
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5"

	"github.com/ploeg-hq/ploeg/pkg/work"
)

func recordRunEquipment(ctx context.Context, tx pgx.Tx, runToken string, e work.RunEquipment) error {
	equipment, err := json.Marshal(e.Bounded())
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE agent_runs SET equipment = $2 WHERE run_token = $1 AND equipment IS NULL`, runToken, equipment)
	return err
}
