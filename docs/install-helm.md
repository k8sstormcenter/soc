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

Pixie, then the Pixie API key and the pull secrets of the README, then soc:

```sh
helm install pixie pixie-operator-chart \
  --repo https://k8sstormcenter.github.io/pixie/helm_charts/operator --version 0.2.0 \
  -n pl --create-namespace -f charts/pixie/values.yaml --set deployKey=<your deploy key>
kubectl -n pl wait --for=create secret/pl-cluster-secrets --timeout=15m

kubectl -n pl create secret generic pl-adaptive-export-secrets \
  --from-literal=pixie-api-key="$PIXIE_API_KEY" \
  --from-literal=clickhouse-dsn=ingest_writer@clickhouse-forensic-soc-db.clickhouse.svc.cluster.local:9440/forensic_db

helm dependency build charts/soc
helm install soc charts/soc -n honey --create-namespace --timeout 15m
kubectl -n pl rollout status ds/adaptive-export --timeout=10m
kubectl -n honey rollout status ds/bob-daemon --timeout=10m
kubectl -n honey rollout status ds/dx-daemon --timeout=10m
```

`PIXIE_API_KEY` comes from `px api-key create -s -d soc`, as in the README. The
pull secrets `honey/duckling-pull`, `honey/dx-pull` and `pl/adaptive-export-pull`
are made as in the README, before the soc install.

The deploy key comes from the SOC cloud, from its UI or from `px deploy-key create`.

On kernels 6.10 and later, uncomment the `patches` entry in `charts/pixie/values.yaml`.

## Settings

| Value | Default | |
|---|---|---|
| `clickhouse.enabled` | `true` | ClickHouse and its certificates |
| `kubescape.enabled` | `true` | the sensor and its rules |
| `aedx.enabled` | `true` | the export and the daemon. Needs Pixie in `pl` and `pl/pl-adaptive-export-secrets`: the install stops with a message if either is missing. |
| `aedx.adaptiveExport.pullSecret`, `aedx.dxDaemon.pullSecret` | `adaptive-export-pull`, `dx-pull` | the pull secrets of the two images |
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
