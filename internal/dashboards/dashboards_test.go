package dashboards

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	embeddedpostgres "github.com/fergusstrange/embedded-postgres"
	"github.com/jackc/pgx/v5"

	"github.com/ploeg-hq/ploeg/pkg/store"
)

const shipped = "../../ops/helm/ploeg/dashboards"

func TestTheChartShipsTheDashboardsAsGenerated(t *testing.T) {
	var want []string
	for _, b := range All() {
		content, err := b.JSON()
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, b.UID+".json")
		got, err := os.ReadFile(filepath.Join(shipped, b.UID+".json"))
		if err != nil || !bytes.Equal(got, content) {
			t.Errorf("%s differs from what the code makes (%v); run `mise run dashboards`", b.UID, err)
		}
	}
	files, err := os.ReadDir(shipped)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if !slices.Contains(want, f.Name()) {
			t.Errorf("%s is shipped and no code makes it", f.Name())
		}
	}
}

// mayBeEmpty are the panels that tell of something the invented Runs do not
// hold.
var mayBeEmpty = []string{"Opened, but not on the list of what was offered"}

// slowest is far more than any query needs, and far less than a query that
// compares every call with every Run takes.
const slowest = 10 * time.Second

func TestEveryQueryWorksForTheRoleDashboardsReadWith(t *testing.T) {
	db := inventedRuns(t)
	period := [2]time.Time{time.Now().AddDate(0, 0, -14), time.Now()}
	var run string
	if err := db.QueryRow(t.Context(), `SELECT run_id::text FROM run_tool_calls WHERE skill <> '' AND run_id IN (SELECT run_id FROM run_facts WHERE result = 'finished') ORDER BY run_id LIMIT 1`).Scan(&run); err != nil {
		t.Fatal(err)
	}
	everything := map[string]string{"agent": "agent", "model": "model", "team": "team", "role": "role", "per": "day", "first": "'claude-code'", "second": "'opencode'", "run": "'" + run + "'"}
	chosen := map[string]string{"agent": "'pi','codex'", "model": "'local-medium'", "team": "'shop'", "role": "'builder'", "per": "hour", "first": "'pi'", "second": "'codex'", "run": "'" + run + "'"}
	for _, board := range All() {
		for title, sql := range queries(t, board) {
			for _, c := range []struct {
				name      string
				variables map[string]string
				period    [2]time.Time
				rows      bool
			}{
				{"every Run", everything, period, !slices.Contains(mayBeEmpty, title)},
				{"a choice", chosen, period, false},
				{"a time without Runs", everything, [2]time.Time{period[0].AddDate(-1, 0, 0), period[0].AddDate(0, -6, 0)}, false},
			} {
				t.Run(board.UID+"/"+title+"/"+c.name, func(t *testing.T) {
					n, err := count(t.Context(), db, filled(sql, c.variables, c.period))
					if err != nil {
						t.Fatalf("%v\n%s", err, sql)
					}
					if c.rows && n == 0 {
						t.Errorf("answers nothing for the invented Runs\n%s", sql)
					}
				})
			}
		}
	}
}

func count(ctx context.Context, db *pgx.Conn, sql string) (int, error) {
	rows, err := db.Query(ctx, sql)
	if err != nil {
		return 0, err
	}
	n := 0
	for rows.Next() {
		n++
	}
	return n, rows.Err()
}

// queries are the queries of every panel and choice of a board, by title.
func queries(t *testing.T, b Board) map[string]string {
	t.Helper()
	content, err := b.JSON()
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Templating struct {
			List []struct{ Name, Type, Query string }
		}
		Panels []struct {
			Title   string
			Targets []struct{ RawSQL string }
		}
	}
	if err := json.Unmarshal(content, &parsed); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, v := range parsed.Templating.List {
		if v.Type == "query" {
			out["choice "+v.Name] = v.Query
		}
	}
	for _, p := range parsed.Panels {
		for _, target := range p.Targets {
			if _, double := out[p.Title]; double {
				t.Errorf("%s has two panels called %q", b.UID, p.Title)
			}
			out[p.Title] = target.RawSQL
		}
	}
	return out
}

var timeFilter = regexp.MustCompile(`\$__timeFilter\(([^)]+)\)`)

// filled is sql as Grafana sends it to the database.
func filled(sql string, variables map[string]string, period [2]time.Time) string {
	for name, value := range variables {
		sql = strings.NewReplacer("${"+name+":sqlstring}", value, "${"+name+":raw}", value).Replace(sql)
	}
	return timeFilter.ReplaceAllString(sql, fmt.Sprintf("$1 BETWEEN '%s' AND '%s'", period[0].UTC().Format(time.RFC3339), period[1].UTC().Format(time.RFC3339)))
}

func inventedRuns(t *testing.T) *pgx.Conn {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := uint32(l.Addr().(*net.TCPAddr).Port)
	_ = l.Close()
	postgres := embeddedpostgres.NewDatabase(embeddedpostgres.DefaultConfig().Encoding("UTF8").Port(port).RuntimePath(t.TempDir()))
	if err := postgres.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = postgres.Stop() })
	ctx := context.Background()
	dsn := fmt.Sprintf("postgresql://postgres:postgres@localhost:%d/postgres?sslmode=disable", port)
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(ctx) })
	if _, err := db.Exec(ctx, `CREATE ROLE ploeg_observer NOLOGIN`); err != nil {
		t.Fatal(err)
	}
	s, err := store.New(ctx, dsn, store.PoolConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	invented, err := os.ReadFile("testdata/invented.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{string(invented), `ANALYZE`, `SET ROLE ploeg_observer`, fmt.Sprintf(`SET statement_timeout = %d`, slowest.Milliseconds())} {
		if _, err := db.Exec(ctx, sql, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatal(err)
		}
	}
	return db
}
