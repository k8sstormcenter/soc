# Installing with Helm

`soc` deploys ClickHouse, the Kubescape sensor (`bob-daemon`), `adaptive-export` (in `pl`), and `dx-daemon` (in `honey`). Pixie telemetry supports two modes via `pixie.mode`:

- **`standalone-pem`**: self-contained `vizier-pem` DaemonSet deployed directly by the `soc` chart in namespace `pl`. No Vizier Operator, no cloud deploy key, and no `pl-cluster-secrets` sharing.
- **`external`** (default): connects to an existing Pixie Vizier Operator release in namespace `pl`.

Both modes authenticate callers with projected Kubernetes ServiceAccount tokens (audience `px-soc`, verified via `/openid/v1/jwks`). `pl-cluster-secrets` never leaves `pl`.

## Prerequisites

Default resource requests fit 3.8 GiB / 2-vCPU playground nodes (~1.5 GiB requested per node across ClickHouse, PEM, and `dx-daemon`); production clusters can raise `pemMemoryRequest` and ClickHouse resources via values overrides. Create the image pull secrets for `bob-daemon`, `dx-daemon`, and `adaptive-export`:

```sh
kubectl create namespace honey --dry-run=client -o yaml | kubectl apply -f -
kubectl create namespace pl --dry-run=client -o yaml | kubectl apply -f -
kubectl -n honey create secret docker-registry duckling-pull --docker-server=https://index.docker.io/v1/ \
  --docker-username=entlein --docker-password="$ENTLEIN_PULL_TOKEN" --dry-run=client -o yaml | kubectl apply -f -
kubectl -n honey create secret docker-registry dx-pull --docker-server=https://index.docker.io/v1/ \
  --docker-username=tanzeee --docker-password="$TANZEEE_PULL_TOKEN" --dry-run=client -o yaml | kubectl apply -f -
kubectl -n pl create secret docker-registry adaptive-export-pull --docker-server=https://index.docker.io/v1/ \
  --docker-username=tanzeee --docker-password="$TANZEEE_PULL_TOKEN" --dry-run=client -o yaml | kubectl apply -f -
```

Add the chart repositories and fetch dependencies:

```sh
helm repo add altinity https://helm.altinity.com
helm repo add k8sstormcenter https://k8sstormcenter.github.io/helm-charts
helm dependency build charts/soc
```

## Option A: `standalone-pem` (no Operator)

```sh
helm upgrade --install soc charts/soc -n honey --timeout 15m \
  --set pixie.mode=standalone-pem
kubectl -n pl rollout status ds/vizier-pem --timeout=10m
kubectl -n pl rollout status ds/adaptive-export --timeout=10m
kubectl -n honey rollout status ds/bob-daemon --timeout=10m
kubectl -n honey rollout status ds/dx-daemon --timeout=10m
```

If `vizier-pem` requires a registry pull secret, pass `--set pixie.standalonePem.pullSecret=<secret>`.
Optional startup tracepoints can be supplied via `--set pixie.standalonePem.startupTracepointsConfigMap=<name>`.

## Option B: `external` (existing Vizier Operator)

Install Pixie first using `charts/pixie/values.yaml` (runtime defaults including the BPF loop limit live in `k8s/vizier/`).
Prerelease `-alpha.*` / `-beta.*` operator tags publish `pixie-operator-chart-<ver>.tgz` to GitHub Releases (`helm_charts/operator/index.yaml` only indexes non-hyphenated tags):

```sh
helm upgrade --install pixie \
  https://github.com/k8sstormcenter/pixie/releases/download/release/operator/v0.2.3-beta.1/pixie-operator-chart-0.2.3-beta.1.tgz \
  -n pl --create-namespace -f charts/pixie/values.yaml --set deployKey="$PIXIE_DEPLOY_KEY"
kubectl -n pl wait --for=condition=DataPlaneReady vizier/pixie --timeout=10m && \
  kubectl -n pl wait --for=jsonpath='{.status.vizierPhase}'=Healthy vizier/pixie --timeout=5m

kubectl -n pl create secret generic pl-adaptive-export-secrets \
  --from-literal=pixie-api-key="$PIXIE_API_KEY" \
  --from-literal=clickhouse-dsn=ingest_writer@clickhouse-forensic-soc-db.clickhouse.svc.cluster.local:9440/forensic_db \
  --dry-run=client -o yaml | kubectl apply -f -

helm upgrade --install soc charts/soc -n honey --timeout 15m
kubectl -n pl rollout status ds/adaptive-export --timeout=10m
kubectl -n honey rollout status ds/bob-daemon --timeout=10m
kubectl -n honey rollout status ds/dx-daemon --timeout=10m
```

The `soc` chart checks online that `pl/pl-cluster-secrets` and `pl/pl-adaptive-export-secrets` exist before installing in `external` mode.

## TLS & CA

`ensure-tls.sh` signs the ClickHouse server certificate and client certificates (`forensic_analyst`, `ingest_writer`, `dx_reader`) from one ephemeral CA whose key is discarded immediately. Client certificates carry `clientAuth` only, while `dx-daemon`'s `:9099` HTTPS endpoint receives a separate `serverAuth` leaf in `honey/dx-server-tls` (SANs for `dx-daemon.honey.svc.<clusterDomain>`, `dx-daemon.honey.svc`, `dx-daemon.honey`, `dx-daemon`, `localhost`, and `127.0.0.1`). The shared CA certificate is mounted from `pl/clickhouse-client-tls` (`ca.crt`) for `PL_P2_SCRUBBER_CA_FILE`.

## Key Settings

| Value | Default | Purpose |
|---|---|---|
| `pixie.mode` | `external` | `external` or `standalone-pem` |
| `pixie.standalonePem.image` | `ghcr.io/k8sstormcenter/vizier-pem_image:0.14.22-beta.1` | Standalone PEM image |
| `pixie.standalonePem.tableStoreLimitMB` | `384` | Table store memory limit (MiB) |
| `pixie.standalonePem.bpfLoopLimit` | `41` | Stirling BPF loop limit |
| `pixie.standalonePem.startupTracepointsConfigMap` | `""` | Optional ConfigMap with `tracepoints.json` |
| `aedx.adaptiveExport.clickhouseDsn` | `ingest_writer@clickhouse-forensic-soc-db.clickhouse.svc.cluster.local:9440/forensic_db` | DSN used in `standalone-pem` mode |
| `clickhouse.enabled` | `true` | ClickHouse and its certificates |
| `kubescape.enabled` | `true` | Sensor and default rules |
| `aedx.enabled` | `true` | `adaptive-export` and `dx-daemon` |

## Uninstall

```sh
kubectl -n clickhouse delete chi forensic-soc-db
kubectl -n clickhouse delete chk forensic-keeper
helm uninstall soc -n honey
```
