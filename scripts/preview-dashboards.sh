#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
postgres_image=postgres:17-alpine
grafana_image=grafana/grafana:13.1.8
work=$(mktemp -d)
network=ploeg-dashboards-preview
cleanup() {
  docker rm -f "$network-db" "$network-grafana" > /dev/null 2>&1 || true
  docker network rm "$network" > /dev/null 2>&1 || true
  rm -rf "$work"
}
trap cleanup EXIT
chmod 755 "$work"
docker network create "$network" > /dev/null
docker run -d --name "$network-db" --network "$network" -e POSTGRES_PASSWORD=postgres "$postgres_image" > /dev/null
until docker exec "$network-db" pg_isready -h 127.0.0.1 -U postgres > /dev/null 2>&1; do sleep 1; done
sql() { docker exec -i "$network-db" psql -q -U postgres -v ON_ERROR_STOP=1 -o /dev/null; }
sql <<< "CREATE ROLE ploeg_observer NOLOGIN; CREATE ROLE grafana_ro LOGIN PASSWORD 'preview' IN ROLE ploeg_observer;"
for migration in pkg/store/migrations/*.sql; do
  { echo 'BEGIN;'; cat "$migration"; echo ';COMMIT;'; } | sql
done
sql < internal/dashboards/testdata/invented.sql
mkdir -p "$work/datasources" "$work/dashboards"
cat > "$work/datasources/ploeg.yaml" <<YAML
apiVersion: 1
datasources:
  - name: Ploeg
    uid: ploeg-db
    type: grafana-postgresql-datasource
    url: $network-db:5432
    user: grafana_ro
    jsonData: {database: postgres, sslmode: disable}
    secureJsonData: {password: preview}
YAML
cat > "$work/dashboards/ploeg.yaml" <<YAML
apiVersion: 1
providers:
  - name: ploeg-agents
    folder: Ploeg agents
    type: file
    updateIntervalSeconds: 5
    options: {path: /boards}
YAML
chmod -R a+rX "$work"
docker run -d --name "$network-grafana" --network "$network" -p 127.0.0.1:3000:3000 -e GF_AUTH_ANONYMOUS_ENABLED=true -e GF_AUTH_ANONYMOUS_ORG_ROLE=Admin \
  -e GF_ANALYTICS_REPORTING_ENABLED=false -e GF_ANALYTICS_CHECK_FOR_UPDATES=false \
  -v "$work:/etc/grafana/provisioning:ro" -v "$PWD/ops/helm/ploeg/dashboards:/boards:ro" "$grafana_image" > /dev/null
echo "Open http://localhost:3000/dashboards. Every Run in it is invented. mise run dashboards shows a change within five seconds; Ctrl+C stops the preview."
docker wait "$network-grafana" > /dev/null
