# Installing with Helm (proposal)

skaffold is deprecated. This is the proposed replacement: two Helm releases.
Until it is proven on a cluster, `skaffold deploy -m soc-alpha` (README) stays
the supported install.

1. **Pixie**, with the Pixie fork's operator chart, in namespace `pl`. The
   operator runs without OLM.
2. **soc**, the chart in `charts/soc`, with:
   - ClickHouse (the Altinity operator chart and the installation),
   - the kubescape sensor (the bob-daemon chart) and its rules,
   - the export in Pixie's namespace `pl` and the daemon in `honey`.

Pixie stays a release of its own for these reasons:
- Vizier comes up minutes after its operator.
- The export and the daemon need Pixie's `pl-cluster-secrets`.

## Install

The cluster needs one node with 8 GiB of memory, for ClickHouse, and 6 GiB on every
other node, with 2 CPUs each. These are the memory requests of the default values:

| on | pods | memory | CPU |
|---|---|---|---|
| every node | Pixie's PEM 2 GiB (`pemMemoryRequest`), the daemon 1 GiB, the sensor 180 MiB, the export 128 MiB | 3.3 GiB | 0.25 |
| one node each | ClickHouse 2 GiB, the sensor's keeper 400 MiB, its operator 100 MiB, ClickHouse Keeper 64 MiB | 2.6 GiB | 1.2 |

The soc install stops with a message when no node has room for ClickHouse. On smaller
nodes, lower the requests: `pemMemoryRequest` in `charts/pixie/values.yaml`, and
`clickhouse.resources` and `aedx.dxDaemon.resources` of the soc chart.

You need `kubectl`, `helm` 3 or 4 and the Pixie CLI, and an account on the SOC cloud.
The keys come from the SOC cloud:

```sh
bash -c "$(curl -fsSL https://withpixie.ai/install.sh)"
export PX_CLOUD_ADDR=soc.k8sstormcenter.com
px auth login --manual
export PIXIE_DEPLOY_KEY=$(px deploy-key create -s)
export PIXIE_API_KEY=$(px api-key create -s -d soc)
```

The images of the sensor, the export and the daemon are private. The two Docker Hub
pull tokens come with access to this branch:

```sh
export ENTLEIN_PULL_TOKEN='<first value>'
export TANZEEE_PULL_TOKEN='<second value>'
```

Get the charts:

```sh
git clone -b lts https://github.com/k8sstormcenter/soc && cd soc
```

Then, in the same shell and in that folder, Pixie, the secrets and soc. The block can be
run again, for example after the size check stopped it and the nodes were made bigger:

```sh
helm upgrade --install pixie pixie-operator-chart \
  --repo https://k8sstormcenter.github.io/pixie/helm_charts/operator --version 0.2.0 \
  -n pl --create-namespace -f charts/pixie/values.yaml --set deployKey="$PIXIE_DEPLOY_KEY"
kubectl -n pl wait --for=jsonpath='{.status.vizierPhase}'=Healthy vizier/pixie --timeout=15m

kubectl -n pl create secret generic pl-adaptive-export-secrets \
  --from-literal=pixie-api-key="$PIXIE_API_KEY" \
  --from-literal=clickhouse-dsn=ingest_writer@clickhouse-forensic-soc-db.clickhouse.svc.cluster.local:9440/forensic_db \
  --dry-run=client -o yaml | kubectl apply -f -

kubectl create namespace honey --dry-run=client -o yaml | kubectl apply -f -
kubectl -n honey create secret docker-registry duckling-pull --docker-server=https://index.docker.io/v1/ \
  --docker-username=entlein --docker-password="$ENTLEIN_PULL_TOKEN" --dry-run=client -o yaml | kubectl apply -f -
kubectl -n honey create secret docker-registry dx-pull --docker-server=https://index.docker.io/v1/ \
  --docker-username=tanzeee --docker-password="$TANZEEE_PULL_TOKEN" --dry-run=client -o yaml | kubectl apply -f -
kubectl -n pl create secret docker-registry adaptive-export-pull --docker-server=https://index.docker.io/v1/ \
  --docker-username=tanzeee --docker-password="$TANZEEE_PULL_TOKEN" --dry-run=client -o yaml | kubectl apply -f -

helm repo add altinity https://helm.altinity.com
helm repo add k8sstormcenter https://k8sstormcenter.github.io/helm-charts
helm dependency build charts/soc
helm upgrade --install soc charts/soc -n honey --timeout 15m
kubectl -n pl rollout status ds/adaptive-export --timeout=10m
kubectl -n honey rollout status ds/bob-daemon --timeout=10m
kubectl -n honey rollout status ds/dx-daemon --timeout=10m
kubectl -n pl wait --for=jsonpath='{.status.vizierPhase}'=Healthy vizier/pixie --timeout=5m
```

On kernels 6.10 and later, uncomment the `patches` entry in `charts/pixie/values.yaml`
before the Pixie install. On kind, mount the host's `/boot` into the node read-only
(`extraMounts`), for Pixie's kernel headers.

The sensor also watches the node's own processes
(`bob-daemon.capabilities.hostProfileService: enable`). Until a profile is bound to a
node, it raises one R1017 for the container `host` in `honey`: the node runs
without a profile. Bind a node by labelling it, as the sensor chart's install notes say:

```sh
kubectl label node <node> sbob/user-defined-profile=<binding>
```

## Settings

| Value | Default | |
|---|---|---|
| `clickhouse.enabled` | `true` | ClickHouse and its certificates |
| `kubescape.enabled` | `true` | the sensor and its rules |
| `aedx.enabled` | `true` | the export and the daemon. Needs Pixie in `pl` and `pl/pl-adaptive-export-secrets`: the install stops with a message if either is missing. |
| `aedx.adaptiveExport.pullSecret`, `aedx.dxDaemon.pullSecret` | `adaptive-export-pull`, `dx-pull` | the pull secrets of the two images |
| `clickhouse.resources` | requests 2Gi / 1 CPU, limits 6Gi / 3 CPU | the ClickHouse pod |
| `aedx.dxDaemon.resources` | requests 1Gi / 50m, limits 3Gi / 2 CPU | the daemon, on every node |
| `clickhouse.tls.days`, `clickhouse.tls.renewDays` | `365`, `30` | how long the ClickHouse certificates are valid, and how many days before the end an upgrade makes them anew |
| `bob-daemon.*` | | the sensor chart's values |

To run the sensor alone, without ClickHouse or Pixie, and send its alerts to an Alertmanager:

```sh
helm install soc charts/soc -n honey --create-namespace \
  --set clickhouse.enabled=false,aedx.enabled=false \
  -f charts/soc/values-standalone.yaml
```

## What the install Jobs do

These are the skaffold hooks, now Helm hook Jobs. Each Job uses its own service
account and roles, which are deleted when the Jobs succeed.

| skaffold | Helm |
|---|---|
| `ensure-tls.sh` | pre-install/pre-upgrade Job, same script; it renews the certificates within `renewDays` of their end |
| `ensure-direct-jwt.sh` | the sensor chart's own pre-install keygen Job. The private key goes to `honey`, where the daemon runs. |
| copy of Pixie's signing key, API key, cluster ID and cloud address to `honey` | pre-install/pre-upgrade Job, same commands |
| `pl-adaptive-export-secrets` from `PIXIE_API_KEY` | made with `kubectl` before the install |
| image check after the deploy | post-install/post-upgrade Job, same commands |
| `resourceSelector` deny, server-side apply flags | not needed |
| `keep-rules-on-handover.sh`, `retire-vector.sh` | not carried over: one-time cleanups |

## Uninstall

`helm uninstall soc -n honey` leaves the following in place:
- the namespaces;
- the ClickHouse installation and keeper, which keep running with their volumes;
- the certificates and the copied Pixie keys.

A new install with the same release name takes them over again.

The sensor chart deletes its store's volume (`bob-keeper` in `honey`), which holds the learned profiles.

To remove ClickHouse and its data as well, delete it while its operator is still running, then uninstall:

```sh
kubectl -n clickhouse delete chi forensic-soc-db
kubectl -n clickhouse delete chk forensic-keeper
helm uninstall soc -n honey
```

If the operator is deleted first, the installation cannot be deleted, because its finalizer is never processed.
