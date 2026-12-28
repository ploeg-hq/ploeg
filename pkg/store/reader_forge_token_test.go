package store

import (
	"context"
	"testing"
	"time"
)

func claimReader(t *testing.T) *ClaimedRun {
	t.Helper()
	ctx := context.Background()
	id, _ := ingestItem(t)
	shiftID, err := testStore.OpenShift(ctx, id, "silver", "agent/vik-585", 10)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := testStore.OpenRound(ctx, shiftID, 0, []Role{{Name: "reviewer", Writes: false, Cap: 1}}); err != nil {
		t.Fatal(err)
	}
	run, err := testStore.ClaimRole(ctx, "silver", "reviewer", time.Minute, 1)
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func TestAReadersForgeCredentialIsSparedWhileItRunsAndReturnedWhenItExpires(t *testing.T) {
	resetTables(t)
	ctx := context.Background()
	run := claimReader(t)
	if err := testStore.RecordForgeToken(ctx, run.RunToken, "read-1"); err != ErrLeaseLost {
		t.Fatalf("a reader recorded a credential on a Lease it does not hold: %v", err)
	}
	if err := testStore.RecordReaderForgeToken(ctx, run.RunToken, "read-1"); err != nil {
		t.Fatal(err)
	}
	if previous, err := testStore.SwapReaderForgeToken(ctx, run.RunToken, "read-2"); err != nil || previous != "read-1" {
		t.Fatalf("swap = %q, %v; want read-1", previous, err)
	}
	asked := []string{run.RunToken[:12], "another-inst"}
	if ended, err := testStore.EndedRuns(ctx, asked); err != nil || len(ended) != 0 {
		t.Fatalf("the sweeps revoke for %v, %v; want the running reader and the unknown Run spared", ended, err)
	}
	if _, err := testStore.pool.Exec(ctx, `UPDATE agent_runs SET expires_at = now() - interval '1 second' WHERE run_token = $1`, run.RunToken); err != nil {
		t.Fatal(err)
	}
	expired, err := testStore.ExpireRuns(ctx)
	if err != nil || len(expired) != 1 || expired[0].ForgeTokenID != "read-2" {
		t.Fatalf("expire = %+v, %v; want the reader's credential read-2 to revoke", expired, err)
	}
	if ended, err := testStore.EndedRuns(ctx, asked); err != nil || len(ended) != 1 || ended[0] != run.RunToken[:12] {
		t.Fatalf("the sweeps revoke for %v, %v after the reader expired; want the reader alone", ended, err)
	}
	if err := testStore.RecordReaderForgeToken(ctx, run.RunToken, "read-3"); err != ErrLeaseLost {
		t.Fatalf("recorded a credential on a finished reader: %v", err)
	}
}

func TestTheSweepsSpareAFinishedRunUntilItsLeaseIsGone(t *testing.T) {
	resetTables(t)
	ctx := context.Background()
	_, shiftID := openShift(t, 10)
	if _, err := testStore.OpenRound(ctx, shiftID, 0, []Role{{Name: "builder", Writes: true, Cap: 1}}); err != nil {
		t.Fatal(err)
	}
	run, err := testStore.ClaimRole(ctx, "silver", "builder", time.Minute, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := testStore.pool.Exec(ctx, `UPDATE agent_runs SET state = 'finished', finished_at = now() WHERE run_token = $1`, run.RunToken); err != nil {
		t.Fatal(err)
	}
	asked := []string{run.RunToken[:12]}
	if ended, err := testStore.EndedRuns(ctx, asked); err != nil || len(ended) != 0 {
		t.Fatalf("the sweeps revoke for %v, %v; want the Run that holds a Lease spared", ended, err)
	}
	if _, err := testStore.pool.Exec(ctx, `DELETE FROM leases WHERE run_token = $1`, run.RunToken); err != nil {
		t.Fatal(err)
	}
	if ended, err := testStore.EndedRuns(ctx, asked); err != nil || len(ended) != 1 {
		t.Fatalf("the sweeps revoke for %v, %v once the Lease is gone; want the Run", ended, err)
	}
}

func TestRunningForgeTokensNamesOnlyWhatRunningRunsHoldOfOneConnection(t *testing.T) {
	resetTables(t)
	ctx := context.Background()
	run := claimReader(t)
	if err := testStore.RecordReaderForgeToken(ctx, run.RunToken, "connection:gl_acme|gitlab:1/7"); err != nil {
		t.Fatal(err)
	}
	for prefix, want := range map[string]int{"connection:gl_acme|": 1, "connection:glXacme|": 0, "connection:gl_acme2|": 0} {
		if held, err := testStore.RunningForgeTokens(ctx, prefix); err != nil || len(held) != want {
			t.Fatalf("%s holds %v, %v; want %d", prefix, held, err, want)
		}
	}
	if _, err := testStore.pool.Exec(ctx, `UPDATE agent_runs SET state = 'finished', finished_at = now() WHERE run_token = $1`, run.RunToken); err != nil {
		t.Fatal(err)
	}
	if held, err := testStore.RunningForgeTokens(ctx, "connection:gl_acme|"); err != nil || len(held) != 0 {
		t.Fatalf("a finished Run still holds %v, %v", held, err)
	}
}
