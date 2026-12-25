package main

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/ploeg-hq/ploeg/pkg/config"
	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/provider/clickup"
	"github.com/ploeg-hq/ploeg/pkg/secretstore/secretstoretest"
	"github.com/ploeg-hq/ploeg/pkg/store"
)

func TestStaticClickUpConnectionRegistersListWebhooksWhenASecretStoreExists(t *testing.T) {
	t.Setenv("PLOEG_CLICKUP_WEBHOOK_URL", "")
	t.Setenv("PLOEG_PUBLIC_WEBHOOK_BASE", "https://ploeg.example")
	trackers := map[string]provider.TrackerProvider{"clickup": &clickup.Provider{}}
	cfg := &config.File{Trackers: config.Trackers{Clickup: config.TrackerConfig{Agents: []string{"agent"}}}}

	without := staticTrackerConnections(cfg, trackers, nil)["clickup"]
	if without.Secrets != nil || without.RegisterWebhooks {
		t.Fatalf("without a store: %+v", without)
	}
	with := staticTrackerConnections(cfg, trackers, secretstoretest.NewFake())["clickup"]
	if with.Secrets == nil || !with.RegisterWebhooks || with.WebhookEndpoint != "https://ploeg.example"+clickup.WebhookPath {
		t.Fatalf("with a store: %+v", with)
	}
}

const boundThroughConnections = `connections:
  enabled: true
  allow:
    - {port: forge, kind: gitlab, instance: gitlab-main, methods: [gitlab_service_account]}
    - {port: tracker, kind: clickup, instance: clickup, methods: [token]}
  instances:
    gitlab-main: {kind: gitlab, url: https://gitlab.example.com}
    clickup: {kind: clickup}
targetRegistration:
  enabled: true
  connections: ["*"]
teams:
  silver:
    trackerBindings: {connections: ["*"], max: 20}
`

func TestARestartNeverRecordsABindingToARuntimeTargetAsInvalid(t *testing.T) {
	dbURL := startEmbeddedPostgres(t)
	bootWithConfigUntilReady(t, dbURL, boundThroughConnections)
	execSQL(t, dbURL, `INSERT INTO connections (id, port, kind, instance, method, account_id, state, created_by, updated_by)
		VALUES ('gl-shop', 'forge', 'gitlab', 'gitlab-main', 'gitlab_service_account', '7', 'active', 'ada', 'ada')`)
	execSQL(t, dbURL, `INSERT INTO work_targets (target_key, connection, forge, repository, repository_id, branch, state, created_by, updated_by)
		VALUES ('shop', 'gl-shop', 'gitlab-main', 'acme/shop', '12', 'main', 'active', 'ada', 'ada')`)
	execSQL(t, dbURL, `INSERT INTO tracker_bindings (team, connection, scope_id, default_target, state, webhook_state, webhook_source, created_by, updated_by)
		VALUES ('silver', 'cu-acme', '901', 'shop', 'active', 'present', 'registered', 'ada', 'ada')`)

	bootWithConfigUntilReady(t, dbURL, boundThroughConnections)

	if state := queryText(t, dbURL, `SELECT state FROM tracker_bindings WHERE scope_id = '901'`); state != "active" {
		t.Fatalf("the binding is %s after a restart, want active", state)
	}
	if recorded := queryText(t, dbURL, `SELECT count(*)::text FROM audit_log WHERE action = '`+store.AuditBindingInvalid+`'`); recorded != "0" {
		t.Fatalf("the restart recorded the binding as invalid %s times, want 0", recorded)
	}
}

func queryText(t *testing.T, dbURL, sql string) string {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	var out string
	if err := conn.QueryRow(context.Background(), sql).Scan(&out); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return out
}
