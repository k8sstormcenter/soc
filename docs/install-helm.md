# Installing with Helm

`soc` deploys ClickHouse, the Kubescape sensor (`bob-daemon`), `adaptive-export` (in `pl`), and `dx-daemon` (in `honey`). Pixie telemetry supports two modes via `pixie.mode`:

- **`standalone-pem`**: self-contained `vizier-pem` DaemonSet deployed directly by the `soc` chart in namespace `pl`. No Vizier Operator, no cloud deploy key, and no `pl-cluster-secrets` sharing.
- **`external`** (default): connects to an existing Pixie Vizier Operator release in namespace `pl`.

Both modes authenticate callers with projected Kubernetes ServiceAccount tokens (audience `px-soc`, verified via `/openid/v1/jwks`). `pl-cluster-secrets` never leaves `pl`.

## Prerequisites

Default resource requests fit 3.8 GiB / 2-vCPU playground nodes (~1.5 GiB requested per node across ClickHouse, PEM, and `dx-daemon`); production clusters can raise `pemMemoryRequest` and ClickHouse resources via values overrides.

Create the namespaces and registry pull secrets (`pl/adaptive-export-pull`, `honey/dx-pull`, and `honey/duckling-pull`) before installing:

```sh
kubectl create namespace pl --dry-run=client -o yaml | kubectl apply -f -
kubectl create namespace honey --dry-run=client -o yaml | kubectl apply -f -

kubectl -n pl create secret docker-registry adaptive-export-pull \
  --docker-server=docker.io --docker-username=<user> --docker-password=<token>
kubectl -n honey create secret docker-registry dx-pull \
  --docker-server=docker.io --docker-username=<user> --docker-password=<token>
kubectl -n honey create secret docker-registry duckling-pull \
  --docker-server=docker.io --docker-username=<user> --docker-password=<token>
```

For `external` mode, also create the Pixie deploy key and `adaptive-export` secrets in `pl` (`pl/pl-cluster-secrets` is created by the Pixie Operator):

```sh
kubectl -n pl create secret generic pl-deploy-secrets \
  --from-literal=deploy-key=<pixie-deploy-key>

kubectl -n pl create secret generic pl-adaptive-export-secrets \
  --from-literal=pixie-api-key=<pixie-api-key> \
  --from-literal=clickhouse-dsn="ingest_writer@clickhouse-forensic-soc-db.clickhouse.svc.cluster.local:9440/forensic_db"
```

Add the chart repositories and fetch dependencies:

```sh
helm repo add altinity https://helm.altinity.com
helm repo add k8sstormcenter https://k8sstormcenter.github.io/helm-charts
helm dependency build charts/soc
```

## Option A: `standalone-pem` (no Operator)

> **Warning:** When upgrading an existing release, always pass `--reset-then-reuse-values` (never `--reuse-values`, which retains old chart image defaults and skips new pinned digests).

```sh
helm upgrade --install soc charts/soc -n honey --timeout 15m \
  --reset-then-reuse-values \
  --set pixie.mode=standalone-pem
kubectl -n pl rollout status ds/vizier-pem --timeout=10m
kubectl -n pl rollout status ds/adaptive-export --timeout=10m
kubectl -n honey rollout status ds/bob-daemon --timeout=10m
kubectl -n honey rollout status ds/dx-daemon --timeout=10m
```

On a fresh install or after a wipe, perform a sequential rolling restart of non-SOC application workloads once `bob-daemon` and `dx-daemon` are `Ready` on all nodes so each workload receives an SBoB:

```sh
kubectl -n <app-namespace> rollout restart deploy/<name>
kubectl -n <app-namespace> rollout status deploy/<name> --timeout=5m
```

If `vizier-pem` requires a registry pull secret, pass `--set pixie.standalonePem.pullSecret=<secret>`.
Optional startup tracepoints can be supplied via `--set pixie.standalonePem.startupTracepointsConfigMap=<name>`.

## Option B: `external` (existing Vizier Operator)

Install Pixie first using `charts/pixie/values.yaml` (runtime defaults including the BPF loop limit live in `k8s/vizier/`).
Prerelease `-alpha.*` / `-beta.*` / `-rc.*` operator tags publish `pixie-operator-chart-<ver>.tgz` to GitHub Releases (`helm_charts/operator/index.yaml` only indexes non-hyphenated tags):

> **Warning:** When upgrading an existing release, always pass `--reset-then-reuse-values` (never `--reuse-values`, which retains old chart image defaults and skips new pinned digests).

```sh
helm upgrade --install pixie \
  https://github.com/k8sstormcenter/pixie/releases/download/release/operator/v0.2.3-intelligence-rc.1/pixie-operator-chart-0.2.3-intelligence-rc.1.tgz \
  -n pl -f charts/pixie/values.yaml --reset-then-reuse-values \
  --set cloudAddr=soc.k8sstormcenter.com:443 \
  --set customDeployKeySecret=pl-deploy-secrets
kubectl -n pl wait --for=condition=DataPlaneReady vizier/pixie --timeout=10m && \
  kubectl -n pl wait --for=jsonpath='{.status.vizierPhase}'=Healthy vizier/pixie --timeout=5m
```

On upgrades, omit `--set cloudAddr=...` so `--reset-then-reuse-values` keeps the cluster's configured `cloudAddr`.

```sh
helm upgrade --install soc charts/soc -n honey --timeout 15m \
  --reset-then-reuse-values
kubectl -n pl rollout status ds/adaptive-export --timeout=10m
kubectl -n honey rollout status ds/bob-daemon --timeout=10m
kubectl -n honey rollout status ds/dx-daemon --timeout=10m
```

On a fresh install or after a wipe, perform a sequential rolling restart of non-SOC application workloads once `bob-daemon` and `dx-daemon` are `Ready` on all nodes so each workload receives an SBoB:

```sh
kubectl -n <app-namespace> rollout restart deploy/<name>
kubectl -n <app-namespace> rollout status deploy/<name> --timeout=5m
```

The `soc` chart checks online that `pl/pl-cluster-secrets` and `pl/pl-adaptive-export-secrets` exist before installing in `external` mode.

## Upgrading an Existing Skaffold Cluster (`soc-alpha` / `soc-stack`) to Helm

If a cluster was previously deployed with `skaffold deploy -m soc-alpha` or `skaffold deploy -m soc-stack`, run the handover script once so the `soc` Helm release adopts existing workloads, CRs, and PVCs (including ClickHouse `forensic-soc-db`) in place with zero data loss, and retires the superseded `bob-daemon` / `kubescape` / `clickhouse-operator` release metadata secrets:

```sh
sh scripts/adopt-skaffold-to-helm.sh
helm upgrade --install soc charts/soc -n honey --reset-then-reuse-values --timeout 15m
```

## Baseline Profile Learning (Clean Run)

EVERY SBOB IS LEARNED IN A CLEAN RUN. HOST PROFILES TOO.
IT IS OUR JOB TO GUARANTEE THAT EVERY SBOB WE USE IS CLEAN.
NO CLEAN RUN, NO SBOB.

### Resetting an Existing Cluster Before a Clean Run

Before starting a clean baseline run on a cluster that has prior learned state:

1. Disable auto-binding with `bob-daemon.bobAutoSBoB.enabled=false` and confirm no `bob-auto-sbob` Job pod is running.
2. Stop the `bob-daemon` pods and wait until all `bob-daemon` pods have terminated so pod `emptyDir` queues and in-memory sent-entry caches are cleared.
3. While zero sensor pods are running, delete prior learned `RuntimeProfile` objects (including host profiles) and generated SBoBs.
4. Start `bob-daemon` and wait until it is `Ready` on every node.
5. Re-enable `bob-daemon.bobAutoSBoB.enabled=true` with `hostProfiles=true` (the default during the isolated clean run).
6. Recreate target workloads only after `bob-daemon` is `Ready`; workloads started earlier are learned only as `partial`.

Host SBoBs have no 3h delay—they are created on the first 15m pass once at least 2 nodes have profiles—so hosts must be isolated and clean from the moment `bob-daemon` starts. Remove any temporary probe or test pods before they reach 3h age; never add them to `excludeNamespaces`.

### Sealing After the Clean Baseline Window

Once the isolated baseline window (`24h` default for containers) ends, transition from the learning state to the sealed state in your persistent `values.yaml` so a later `helm upgrade -f values.yaml` never silently drops the seal:

- **During the isolated clean run:** `bob-daemon.bobAutoSBoB.enabled: true` and `bob-daemon.bobAutoSBoB.hostProfiles: true` (default).
- **After sealing (once host SBoBs exist and all workloads are bound):** persist `bob-daemon.bobAutoSBoB.hostProfiles: false` and `bob-daemon.bobAutoSBoB.maxDuration: 3h` in the cluster's `values.yaml`.

1. Run baseline learning only while the cluster is isolated from untrusted external traffic (no synthetic test/attack traffic).
2. Wait at least 45 minutes after stopping synthetic/setup activity so pending profile flushes settle. Verify that every target workload is already bound (no `SBoBAutoBindDeferredPartial` events).
3. Before opening the cluster to external traffic, seal both host and container learning (while keeping restarted pods bound to their label) by writing both settings directly into the cluster's persistent `values.yaml` (rather than passing one-off `--set` flags that a later `helm upgrade --reset-then-reuse-values -f values.yaml` would overwrite):

```yaml
bob-daemon:
  bobAutoSBoB:
    enabled: true
    hostProfiles: false
    maxDuration: 3h
```

Then apply the updated file:

```bash
helm upgrade soc ./charts/soc -n honey --reset-then-reuse-values -f values.yaml
```

4. Confirm CronJob `bob-auto-sbob` has `AUTO_SBOB_HOST_PROFILES=false` and `MAX_DURATION=3h`, wait for any running `bob-auto-sbob` Job pod to finish, and confirm the next `bob-auto-sbob` Job log does not emit `auto-sbob host profile reconcile complete`.
5. Verify sealing by running a benign new command on a node and checking 1h later that it is absent from the generated host SBoB (`sbob/auto-sbob-managed=true`). Note that the command will still appear in the raw learned host `RuntimeProfile` and emit an alert.
6. Run any post-run network-isolation probe only after that sealing verification passes.

Do **not** re-enable `hostProfiles=true` or raise `maxDuration` afterward on a non-isolated cluster, as the sensor continues recording in the background and re-enabling would fold intervening activity into the profile.

## TLS & CA

`ensure-tls.sh` signs the ClickHouse server certificate and client certificates (`forensic_analyst`, `ingest_writer`, `dx_reader`) from one ephemeral CA whose key is discarded immediately. Client certificates carry `clientAuth` only, while `dx-daemon`'s `:9099` HTTPS endpoint receives a separate `serverAuth` leaf in `honey/dx-server-tls` (SANs for `dx-daemon.honey.svc.<clusterDomain>`, `dx-daemon.honey.svc`, `dx-daemon.honey`, `dx-daemon`, `localhost`, and `127.0.0.1`). The shared CA certificate is mounted from `pl/clickhouse-client-tls` (`ca.crt`) for `PL_P2_SCRUBBER_CA_FILE`.

## Key Settings

| Value | Default | Purpose |
|---|---|---|
| `pixie.mode` | `external` | `external` or `standalone-pem` |
| `pixie.standalonePem.image` | `ghcr.io/k8sstormcenter/pem-direct:0.1.0-kickass-rc.2` | Standalone PEM image |
| `pixie.standalonePem.tableStoreLimitMB` | `384` | Table store memory limit (MiB) |
| `pixie.standalonePem.bpfLoopLimit` | `""` | Optional `--stirling_bpf_loop_limit` override (empty auto-selects highest kernel-supported tier) |
| `pixie.standalonePem.startupTracepointsConfigMap` | `""` | Optional ConfigMap with `tracepoints.json` |
| `aedx.adaptiveExport.clickhouseDsn` | `ingest_writer@clickhouse-forensic-soc-db.clickhouse.svc.cluster.local:9440/forensic_db` | DSN used in `standalone-pem` mode |
| `clickhouse.enabled` | `true` | ClickHouse and its certificates |
| `kubescape.enabled` | `true` | Sensor and default rules |
| `aedx.enabled` | `true` | `adaptive-export` and `dx-daemon` |
| `wipeState.generation` | `""` | Non-empty token to trigger a one-shot state reset Job (recorded durably in `pl/soc-wipe-state-ledger`; same value is a no-op) |
| `wipeState.recorded` | `false` | Must be `true` when `wipeState.generation` is set (confirms Step 1 cluster/DB record is saved outside the cluster) |
| `wipeState.maxDatabaseGiB` | `10` | Refuse to drop `forensic_db` if `bytes_on_disk` exceeds this limit (GiB) |
| `wipeState.forensicDb` | `true` | Drop only `forensic_db`, then restart `adaptive-export` before `dx-daemon` |
| `wipeState.pixieMetadata` | `true` | Wipe `vizier-metadata` PebbleDB and restart Vizier components (or `vizier-pem` in `standalone-pem` mode) |
| `wipeState.learnedProfiles` | `false` | Delete learned `ContainerProfile`s and non-`User` `RuntimeProfile`s |
| `corpusVerifier.enabled` | `false` | Opt-in read-only verifier access for `system:serviceaccount:soc-corpus-check:verifier` (dedicated `forensic_analyst` ClickHouse leaf in `honey/soc-corpus-verifier-clickhouse-tls` + Vizier bound-SA subject) |

## Uninstall

```sh
kubectl -n clickhouse delete chi forensic-soc-db
kubectl -n clickhouse delete chk forensic-keeper
helm uninstall soc -n honey
```
