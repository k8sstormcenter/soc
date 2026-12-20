---
title: Writing export rules
nav_order: 5
---

# Writing your own export rules
{: .no_toc }

1. TOC
{:toc}

The default install writes alerts to `sample_alerts` and Pixie rows to `http_events` (`R0001`), `dns_events` (`R0005`), and `conn_stats` (`R0011`). You can add your own rules and ClickHouse tables without rebuilding any image.

## How cert-based writing works

`adaptive-export` (in namespace `pl`) is the single writer to ClickHouse (`forensic_db`). It authenticates over HTTPS (`:8443`) using the client certificate in Secret `pl/adaptive-export-clickhouse-tls` (`CN=adaptive_export`), with headers `X-ClickHouse-User: adaptive_export` and `X-ClickHouse-SSL-Certificate-Auth: on`.

`dx-daemon` posts `JSONEachRow` batches to `http://adaptive-export:8080/rows?table=<table>` with the bearer token from `pl/aedx-rows-token`. `adaptive-export` writes to **any** valid table name (`^[A-Za-z_][A-Za-z0-9_]*$`) that exists in `forensic_db`.

### Create a custom table using the client certificate

Because `adaptive-export` only creates the four default tables at startup, create any custom table in `forensic_db` first. You can run DDL over `:8443` mTLS from a temporary pod or by extracting `pl/adaptive-export-clickhouse-tls`:

```sh
CH=$(kubectl -n clickhouse get pod -l clickhouse.altinity.com/chi=forensic-soc-db -o name | head -1)
kubectl -n clickhouse exec -i "$CH" -- clickhouse-client --database forensic_db <<'SQL'
CREATE TABLE IF NOT EXISTS http_errors
(
    time_ DateTime64(9, 'UTC'),
    namespace String,
    pod String,
    req_method String,
    req_path String,
    resp_status Int64,
    latency Int64,
    hostname String
)
ENGINE = MergeTree
ORDER BY (hostname, time_, pod)
SQL
```

Or write directly over HTTPS `:8443` with the client certificate from inside the cluster (e.g. a sidecar or Job mounting `pl/adaptive-export-clickhouse-tls` at `/etc/ch-client`):

```sh
curl -sS --fail \
  --cacert /etc/ch-client/ca.crt \
  --cert /etc/ch-client/tls.crt \
  --key /etc/ch-client/tls.key \
  -H 'X-ClickHouse-User: adaptive_export' \
  -H 'X-ClickHouse-SSL-Certificate-Auth: on' \
  --data-binary '{"req_method":"GET","req_path":"/admin","resp_status":403,"hostname":"node-01"}' \
  'https://clickhouse-forensic-soc-db.clickhouse.svc.cluster.local:8443/?query=INSERT%20INTO%20forensic_db.http_errors%20FORMAT%20JSONEachRow'
```

## `rules.json` format

`dx-daemon` reads `/etc/dx-rules/rules.json` (mounted from ConfigMap `pl/dx-rules`) at startup:

| Field | Required | Description |
|---|---|---|
| `table` | yes | Target ClickHouse table in `forensic_db` (`[A-Za-z_][A-Za-z0-9_]*`). |
| `alerts` | no | List of sensor rule IDs (e.g. `["R0001", "R0005"]`). Omit or leave empty to match **every** alert. |
| `script` | no | PxL script template run against the node's `vizier-pem`. Omit to write the raw alert row itself. |
| `window` | no | Time window around the alert (`±window`, default `5m`, max `1h`). Requires `script`. |
| `every` | no | Minimum interval between queries per `(rule, namespace/pod)` (default `1m`). Skipped alerts are covered on the next run. Requires `script`. |

Available template variables in `script`:
- `{{.Namespace}}`, `{{.Pod}}` — validated Kubernetes names of the alerting pod
- `{{.From}}`, `{{.To}}` — window bounds in Unix nanoseconds
- `{{.Lookback}}` — positive seconds for Pixie's `start_time='-{{.Lookback}}s'`

Every column selected in `df[[...]]` must match a column name in the target ClickHouse table.

## Scenarios

### 1. Export only HTTP 4xx/5xx responses into a custom table

After creating `forensic_db.http_errors` above, add a rule to `rules.json`:

```json
{
  "alerts": ["R0001", "R0005"],
  "table": "http_errors",
  "window": "5m",
  "every": "30s",
  "script": "import px\ndf = px.DataFrame(table='http_events', start_time='-{{.Lookback}}s')\ndf.at = px.time_to_int64(df.time_)\ndf = df[(df.at >= {{.From}}) and (df.at <= {{.To}})]\ndf.namespace = df.ctx['namespace']\ndf.pod = df.ctx['pod']\ndf.hostname = px.upid_to_node_name(df.upid)\ndf = df[(df.pod == '{{.Namespace}}/{{.Pod}}') and (df.resp_status >= 400)]\ndf = df[['time_', 'namespace', 'pod', 'req_method', 'req_path', 'resp_status', 'latency', 'hostname']]\npx.display(df)\n"
}
```

### 2. Fan out one alert to multiple tables

Multiple rules may list the same alert ID (`R0001`). Each rule throttles independently by its own `every` interval. For example, keep the default `http_events` rule on `R0001` and add a second rule for `pgsql_events`:

```json
{
  "alerts": ["R0001"],
  "table": "pgsql_events",
  "window": "2m",
  "every": "1m",
  "script": "import px\ndf = px.DataFrame(table='pgsql_events', start_time='-{{.Lookback}}s')\ndf.at = px.time_to_int64(df.time_)\ndf = df[(df.at >= {{.From}}) and (df.at <= {{.To}})]\ndf.namespace = df.ctx['namespace']\ndf.pod = df.ctx['pod']\ndf.hostname = px.upid_to_node_name(df.upid)\ndf = df[df.pod == '{{.Namespace}}/{{.Pod}}']\ndf = df[['time_', 'upid', 'namespace', 'pod', 'remote_addr', 'remote_port', 'req', 'resp', 'latency', 'hostname']]\npx.display(df)\n"
}
```

### 3. Capture telemetry on every alert (catch-all rule)

Omit `"alerts"` on a PxL rule to run it whenever *any* sensor rule fires (still rate-limited per pod by `every`):

```json
{
  "table": "conn_stats",
  "window": "2m",
  "every": "2m",
  "script": "import px\ndf = px.DataFrame(table='conn_stats', start_time='-{{.Lookback}}s')\ndf.at = px.time_to_int64(df.time_)\ndf = df[(df.at >= {{.From}}) and (df.at <= {{.To}})]\ndf.namespace = df.ctx['namespace']\ndf.pod = df.ctx['pod']\ndf.hostname = px.upid_to_node_name(df.upid)\ndf = df[df.pod == '{{.Namespace}}/{{.Pod}}']\ndf = df[['time_', 'upid', 'namespace', 'pod', 'remote_addr', 'remote_port', 'trace_role', 'addr_family', 'protocol', 'ssl', 'conn_open', 'conn_close', 'conn_active', 'bytes_sent', 'bytes_recv', 'hostname']]\npx.display(df)\n"
}
```

## Applying and persisting your rules

Quick test on a live cluster:

```sh
kubectl -n pl create configmap dx-rules --from-file=rules.json=./my-rules.json \
  --dry-run=client -o yaml | kubectl apply -f -
kubectl -n pl rollout restart ds/dx-daemon
kubectl -n pl logs ds/dx-daemon --tail=20
```

`dx-daemon` validates `rules.json` at startup (unknown fields, invalid durations, or bad template keys fail fast in the log).

The next `helm upgrade` puts the chart's rules back. To keep yours, copy `my-rules.json` over `charts/soc/files/aedx/rules.json` and upgrade; the daemon restarts with them:

```sh
cp my-rules.json charts/soc/files/aedx/rules.json
helm upgrade soc charts/soc -n honey --timeout 15m
```

## Extending `dx_daemon` and `adaptive_export` in Go

When `rules.json` is not enough (for example, adding namespace filters, custom alert enrichment, or extra startup DDL), both services are small, standalone Go packages in the [k8sstormcenter/pixie](https://github.com/k8sstormcenter/pixie/tree/release/vizier/v0.14.20-aedx5) fork (branch `build/aedx5`, tag `release/vizier/v0.14.20-aedx5`):

| Path in `k8sstormcenter/pixie` | What it owns |
|---|---|
| [`src/vizier/services/dx_daemon/`](https://github.com/k8sstormcenter/pixie/tree/release/vizier/v0.14.20-aedx5/src/vizier/services/dx_daemon) | Alert stream (`alerts.go`), rule engine (`rules.go`, `engine.go`), `pem-direct` client (`pem.go`), export client (`export.go`). |
| [`src/vizier/services/adaptive_export/`](https://github.com/k8sstormcenter/pixie/tree/release/vizier/v0.14.20-aedx5/src/vizier/services/adaptive_export) | `/rows` HTTP handler (`adaptive_export_server.go`), mTLS ClickHouse client (`clickhouse.go`), embedded DDL (`schema/*.sql`). |
| [`k8s/aedx/`](https://github.com/k8sstormcenter/pixie/tree/release/vizier/v0.14.20-aedx5/k8s/aedx) | Default `rules.json` and Kubernetes manifests (`dx_daemon.yaml`, `adaptive_export.yaml`). |

### Test and compile locally (plain Go, no Bazel needed)

```sh
git clone --branch release/vizier/v0.14.20-aedx5 https://github.com/k8sstormcenter/pixie.git
cd pixie

# Run unit and scenario tests
go test ./src/vizier/services/dx_daemon ./src/vizier/services/adaptive_export

# Compile static Linux binaries
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o dx_daemon ./src/vizier/services/dx_daemon
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o adaptive_export ./src/vizier/services/adaptive_export
```

If you build container images with Bazel (the same targets used by `.github/workflows/vizier_release.yaml`):

```sh
bazel test //src/vizier/services/dx_daemon:dx_daemon_test //src/vizier/services/adaptive_export:adaptive_export_test
bazel build //src/vizier/services/dx_daemon:dx_daemon_image //src/vizier/services/adaptive_export:adaptive_export_server_image
```

### Deploy your custom image

Package the compiled binary in a minimal `FROM gcr.io/distroless/static-debian12:nonroot` image, push it to your registry, and point the chart at your image:

```sh
helm upgrade soc charts/soc -n honey --timeout 15m \
  --set aedx.dxDaemon.image.repository=<your-registry>/dx-daemon,aedx.dxDaemon.image.tag=custom,aedx.dxDaemon.image.digest= \
  --set aedx.adaptiveExport.image.repository=<your-registry>/adaptive-export,aedx.adaptiveExport.image.tag=custom,aedx.adaptiveExport.image.digest=
```

