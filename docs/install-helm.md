# Installing with Helm (proposal)

skaffold is deprecated. This is the proposed replacement: two Helm releases.
Until it is proven on a cluster, `skaffold deploy -m soc-alpha` (docs/install.md)
stays the supported install.

1. **Pixie**, with the Pixie fork's operator chart, in namespace `pl`.
2. **soc**, the chart in `charts/soc`, with:
   - ClickHouse (the Altinity operator chart and the installation),
   - the kubescape sensor (the bob-daemon chart) and its rules,
   - the export and the daemon of the Vizier release, in Pixie's namespace `pl`.

Pixie stays a release of its own for these reasons:
- Vizier comes up minutes after its operator.
- The export and the daemon need Pixie's `pl-cluster-secrets`.

## Install

```sh
helm install pixie pixie-operator-chart \
  --repo https://k8sstormcenter.github.io/pixie/helm_charts/operator --version 0.1.9 \
  -n pl --create-namespace -f charts/pixie/values.yaml --set deployKey=<your deploy key>
kubectl -n pl wait --for=create secret/pl-cluster-secrets --timeout=15m

helm dependency build charts/soc
helm install soc charts/soc -n honey --create-namespace --timeout 15m
kubectl -n pl rollout status deploy/adaptive-export --timeout=10m
kubectl -n honey rollout status ds/bob-daemon --timeout=10m
```

Do not pass `--wait` to the first install. The export needs the schema, and
the schema Job runs after the install, which `--wait` holds back until the
export is ready. The install returns once the schema is loaded; the export
restarts until then. `helm upgrade` can use `--wait`.

The deploy key comes from the SOC cloud, from its UI or from `px deploy-key create`.

On kernels 6.10 and later, uncomment the `patches` entry in `charts/pixie/values.yaml`.

## Settings

| Value | Default | |
|---|---|---|
| `clickhouse.enabled` | `true` | ClickHouse, its certificates and the schema |
| `kubescape.enabled` | `true` | the sensor and its rules |
| `aedx.enabled` | `true` | the export and the daemon. Needs Pixie in `pl`: the install stops with a message if it is missing. |
| `clickhouse.tls.days`, `clickhouse.tls.renewDays` | `365`, `30` | how long the ClickHouse certificates are valid, and how many days before the end an upgrade makes them anew |
| `bob-daemon.*` | | the sensor chart's values |

To run the sensor alone, without ClickHouse or Pixie, and send its alerts to an Alertmanager:

```sh
helm install soc charts/soc -n honey --create-namespace \
  --set clickhouse.enabled=false,aedx.enabled=false \
  --set bob-daemon.nodeAgent.directAlerts.consumerNamespace= \
  -f charts/soc/values-standalone.yaml
```

## What the install Jobs do

These are the skaffold hooks, now Helm hook Jobs. Each Job uses its own service
account and roles, which are deleted when the Jobs succeed.

| skaffold | Helm |
|---|---|
| `ensure-operator-login.sh` | pre-install Job, same script |
| `ensure-tls.sh` | pre-install/pre-upgrade Job, same script; it renews the certificates within `renewDays` of their end |
| `ensure-direct-jwt.sh` | the sensor chart's own pre-install keygen Job. The private key goes straight to `pl`. |
| schema load and image check after the deploy | post-install/post-upgrade Job, same commands |
| port, user and database read from `installation.yaml` with sed | read from the same file when the chart is rendered |
| `aedx-rows-token` | a chart object, kept across upgrades |
| copy of Pixie's signing key | not needed: the daemon runs in `pl` and reads `pl-cluster-secrets` |
| `resourceSelector` deny, server-side apply flags | not needed |
| `retire-vector.sh` | not carried over: a one-time cleanup |

## Uninstall

`helm uninstall soc -n honey` leaves the following in place:
- the namespaces;
- the ClickHouse installation and keeper, which keep running with their volumes;
- the operator's login Secret;
- the rows token;
- the certificates.

A new install with the same release name takes them over again.

The sensor chart deletes its store's volume (`bob-keeper` in `honey`), which holds the learned profiles.

To remove ClickHouse and its data as well, delete it while its operator is still running, then uninstall:

```sh
kubectl -n clickhouse delete chi forensic-soc-db
kubectl -n clickhouse delete chk forensic-keeper
helm uninstall soc -n honey
```

If the operator is deleted first, the installation cannot be deleted, because its finalizer is never processed.
