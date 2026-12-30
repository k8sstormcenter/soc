---
title: Install
nav_order: 2
---

# Install
{: .no_toc }

1. TOC
{:toc}

{: .warning }
Alpha software. Install it on a test cluster. The stack needs a lot of memory and disk and is not optimised yet: with many events, pods can run out of memory.

## What you need

- A Kubernetes cluster. The stack is tested on k3s.
- x86-64 (amd64) nodes. ARM64 nodes are untested.
- At least 7 GiB of memory per node. Pixie reserves 2 GiB on every node, and ClickHouse 2 GiB on one node.
- About 60 GB of disk in a small setup. To use less, lower the ClickHouse volume size in `charts/soc/files/clickhouse/installation.yaml`.
- The kernel headers for the running kernel on every node (Pixie needs them).
- On your workstation: `kubectl`, `helm` 3.16 or newer, `git` and `gpg`. An older `helm` (3.11 for one) renders the charts for a Kubernetes version they do not accept and stops.
- Outbound HTTPS (port 443) from the cluster to the Pixie cloud and to the container registries.

## 1. Install Pixie

Pixie registers with a Pixie cloud. The commands below use the public SOC cloud at `soc.k8sstormcenter.com`, where you create your own account on first login.

Install the Pixie CLI, log in and make a deploy key. The CLI is built from the [Pixie fork](https://github.com/k8sstormcenter/pixie/releases) and signed by its build bot. On a Mac, use `cli_darwin_arm64_unsigned` or `cli_darwin_amd64_unsigned` in place of `cli_linux_amd64`.

```sh
PX=https://github.com/k8sstormcenter/pixie/releases/download/release%2Fcli%2Fv0.8.9-pre-r0.8/cli_linux_amd64
curl -fsSL "$PX" -o px && curl -fsSL "$PX.asc" -o px.asc
curl -fsSL https://github.com/k8sstormcenter-buildbot.gpg | gpg --import
gpg --verify px.asc px && sudo install -m 0755 px /usr/local/bin/px
export PX_CLOUD_ADDR=soc.k8sstormcenter.com
px auth login --manual
export PIXIE_DEPLOY_KEY=$(px deploy-key create -s)
```

Get the charts, then install Pixie with the Pixie fork's operator chart. The operator runs without OLM.

```sh
git clone https://github.com/k8sstormcenter/soc && cd soc
helm upgrade --install pixie pixie-operator-chart \
  --repo https://k8sstormcenter.github.io/pixie/helm_charts/operator --version 0.2.0 \
  -n pl --create-namespace -f charts/pixie/values.yaml --set deployKey="$PIXIE_DEPLOY_KEY"
kubectl -n pl wait --for=jsonpath='{.status.vizierPhase}'=Healthy vizier/pixie --timeout=15m
```

`charts/pixie/values.yaml` sets the Vizier version, `0.14.20-aedx5`, the release that also publishes the export and the daemon of the next step, so Pixie and the two are one release. It also sets the cloud address and the PEM memory, 2 GiB requested and 4 GiB at most. To use your own Pixie cloud, add `--set cloudAddr=<its address>:443`.

On kernels 6.10 or newer (`uname -r`), uncomment the `patches` entry in `charts/pixie/values.yaml` before the install. It lowers a Pixie eBPF loop limit so that newer kernels load its programs.

## 2. Install the stack

In the same folder:

```sh
helm repo add altinity https://helm.altinity.com
helm repo add k8sstormcenter https://k8sstormcenter.github.io/helm-charts
helm dependency build charts/soc
helm upgrade --install soc charts/soc -n honey --create-namespace --timeout 15m
kubectl -n pl rollout status deploy/adaptive-export --timeout=10m
kubectl -n pl rollout status ds/dx-daemon --timeout=10m
kubectl -n honey rollout status ds/bob-daemon --timeout=10m
```

This installs:

| Component | Namespace |
|---|---|
| ClickHouse operator and the database `forensic-soc-db`, with its TLS ports and the certificates for them | `clickhouse` |
| Runtime sensor (k8sstormcenter build of the chart) with the SOC rule set and rule binding | `honey` |
| The export (one Deployment) and the daemon (one per node) of the Vizier release | `pl` |

The install stops with a message if Pixie is not installed in `pl`.

Do not pass `--wait` to the first install. The export needs the schema, and the schema Job runs after the install, which `--wait` holds back until the export is ready. The install returns once the schema is loaded; the export restarts until then. Later upgrades can use `--wait`.

Running `helm upgrade --install` again changes nothing.

## 3. Check

```sh
kubectl get pods -n pl; kubectl get pods -n honey; kubectl get pods -n clickhouse
kubectl -n pl logs ds/dx-daemon --tail=20
CH=$(kubectl -n clickhouse get pod -l clickhouse.altinity.com/chi=forensic-soc-db -o name | head -1)
kubectl -n clickhouse exec "$CH" -- clickhouse-client -q "SELECT count() FROM forensic_db.sample_alerts"
```

All pods should be `Running`. The count grows once the sensor raises alerts.

The tables stay empty until the first alert fires. That is expected: the daemon only collects for alerts. See [How it works](how-it-works.html).

## Settings

| Value | Default | |
|---|---|---|
| `clickhouse.enabled` | `true` | ClickHouse, its certificates and the schema |
| `kubescape.enabled` | `true` | the sensor and its rules |
| `aedx.enabled` | `true` | the export and the daemon. Needs Pixie in `pl`. |
| `clickhouse.tls.days`, `clickhouse.tls.renewDays` | `365`, `30` | how long the ClickHouse certificates are valid, and how many days before the end an upgrade makes them anew |
| `clusterDomain` | `cluster.local` | the cluster's DNS domain, for the server certificate's names |
| `bob-daemon.*` | | the sensor chart's values |

## Sensor only

To run detection without ClickHouse and Pixie:

```sh
helm upgrade --install soc charts/soc -n honey --create-namespace \
  --set clickhouse.enabled=false,aedx.enabled=false \
  --set bob-daemon.nodeAgent.directAlerts.consumerNamespace= \
  -f charts/soc/values-standalone.yaml
```

The node-agent then sends alerts to an Alertmanager at `alertmanager.honey.svc.cluster.local:9093` (set in `charts/soc/values-standalone.yaml`). The stack does not install Alertmanager; run your own there or change the address.

## What the install Jobs do

Each Job uses its own service account and roles, which are deleted when the Jobs succeed.

| Job | When | What |
|---|---|---|
| ClickHouse operator login | before the install | makes a random password for the ClickHouse operator's account |
| ClickHouse certificates | before the install and every upgrade | makes the certificates, and makes them anew within `renewDays` of their end |
| sensor keygen | before the install | the sensor chart's own Job; it makes the key pair of the alert stream, and the private key goes to `pl` |
| schema and image check | after the install and every upgrade | loads the schema and checks that ClickHouse runs the images it was given |

## Certificate logins

The ClickHouse users this stack defines have no password. A client logs in with a client certificate on one of ClickHouse's two TLS ports, 8443 for https and 9440 for the native protocol, and ClickHouse takes the user from the certificate's CN.

The certificate Job (`charts/soc/files/clickhouse/ensure-tls.sh`) makes them on every install and upgrade that needs them:

| Secret | Holds | Used by |
|---|---|---|
| `clickhouse/forensic-soc-db-tls` | server certificate, its key, the authority's certificate | ClickHouse, both TLS ports |
| `pl/adaptive-export-clickhouse-tls` | client certificate with CN `adaptive_export`, its key, the authority's certificate | the export; it may make its tables in the `default` database and insert into them |
| `pl/clickhouse-client-tls` | client certificate with CN `forensic_analyst`, its key, the authority's certificate | the Pixie views, through the Vizier pods that mount it, and you, to read; the user is read-only |

One authority signs all certificates and its key is deleted after signing. A further login therefore needs a new set: when one of the Secrets is missing, or the server's certificate ends within the renewal window, the script makes all of them anew and restarts ClickHouse and the export. An upgrade with every Secret in place and inside its validity changes nothing.

If no upgrade runs inside the renewal window, the certificates end and the logins fail. Run an upgrade to make a new set:

```sh
helm upgrade soc charts/soc -n honey --timeout 15m
kubectl -n clickhouse get secret forensic-soc-db-tls -o jsonpath='{.data.tls\.crt}' | base64 -d | openssl x509 -noout -enddate
```

### Read as the analyst

```sh
S="kubectl -n pl get secret clickhouse-client-tls -o"
$S 'jsonpath={.data.tls\.crt}' | base64 -d > analyst-tls.crt
$S 'jsonpath={.data.tls\.key}' | base64 -d > analyst-tls.key
$S 'jsonpath={.data.ca\.crt}' | base64 -d > analyst-ca.crt
CH=$(kubectl -n clickhouse get pod -l clickhouse.altinity.com/chi=forensic-soc-db -o name | head -1)
kubectl -n clickhouse port-forward "$CH" 8443:8443 &
H=clickhouse-forensic-soc-db.clickhouse.svc.cluster.local
curl --cacert analyst-ca.crt --cert analyst-tls.crt --key analyst-tls.key --resolve "$H:8443:127.0.0.1" \
  -H 'X-ClickHouse-User: forensic_analyst' -H 'X-ClickHouse-SSL-Certificate-Auth: on' \
  "https://$H:8443/?query=SELECT%20count()%20FROM%20forensic_db.sample_alerts"
```

The key file is a login. Delete it when you are done.

### The Pixie views

The views that read ClickHouse take a `clickhouse_dsn` argument. Its default is `forensic_analyst@clickhouse-forensic-soc-db.clickhouse.svc.cluster.local:9440/forensic_db` and holds no password. The Vizier of step 1 mounts the Secret `pl/clickhouse-client-tls` when it exists and logs in with that certificate, so the views need no setting. The views expect columns that the export's tables do not have. To read those tables, see [Read as the analyst](#read-as-the-analyst).

### Settings

In `charts/soc/files/clickhouse/installation.yaml`:

| Setting | Value | Meaning |
|---|---|---|
| `https_port` | `8443` | The https port of the certificate logins. Without the server's Secret, ClickHouse starts and this port stays closed. |
| `tcp_port_secure` | `9440` | The native protocol with the same certificates and logins. The Pixie views read through it. |
| `openSSL/server/verificationMode` | `strict` | A connection without a certificate of the authority ends in the handshake. |
| `openSSL/server/disableProtocols` | `sslv2,sslv3,tlsv1,tlsv1_1` | TLS 1.2 and 1.3 remain. |
| `<user>/ssl_certificates/common_name` | the user's own name | Makes the user a certificate user. The script makes one certificate for each such line and stops if it has no Secret named for it. |
| `adaptive_export/grants/query` | `GRANT CREATE TABLE, INSERT ON forensic_db.*` | All the export may do. The database named here is the one it writes to. |
| `forensic_analyst/grants/query` | `GRANT SELECT ON forensic_db.*` | All the analyst may do. |
| `export_service/max_execution_time` | `30` | Seconds. The export gives up on a request after the same time. |
| `export_service/max_memory_usage` | `1000000000` | Bytes per query. |

The export's endpoint, user and database are read from these lines when the chart is rendered; they are not set a second time.

In the chart's values:

| Value | Default | Range | Meaning |
|---|---|---|---|
| `clickhouse.tls.days` | `365` | 2 to 397 | Validity of the certificates in days. |
| `clickhouse.tls.renewDays` | `30` | 1 to `clickhouse.tls.days` - 1 | An upgrade this many days before the end makes a new set. |
| `clusterDomain` | `cluster.local` | | The cluster's DNS domain, for the server certificate's names. |

A value outside its range stops the certificate Job with an error.

Two accounts are not in that file and are not certificate users. The ClickHouse operator defines both:

| Account | Login | Reach |
|---|---|---|
| `default` | no password | from inside the ClickHouse pod and the installation's own pods. The schema Job uses it through `kubectl exec` to load the schema. |
| `clickhouse_operator` | a random password, made at the first install by the operator login Job (`charts/soc/files/clickhouse/ensure-operator-login.sh`) | from the operator's pod address only, on ClickHouse's plain http port. The operator has no setting for a client certificate. |

A `kubectl port-forward` into the ClickHouse pod arrives from inside it too, and there the server accepts the name `default` without a password on ports 8123 and 9000. On port 8443 it does so once the handshake has seen a certificate of the authority, the analyst's for one. Whoever may `exec` or `port-forward` in namespace `clickhouse` can therefore act as `default`, which holds every right, so grant those two rights there only to people who administer the store.

The operator's chart would make that password itself, with a value that is printed in its values file. The soc chart installs it without it. An install over one that already has the chart's password keeps it and prints a warning; to get a random one, remove the stack and the Secret `clickhouse-operator-altinity-clickhouse-operator` in namespace `clickhouse`, and install again.

### Network policies

`charts/soc/templates/clickhouse/network-policies.yaml` says who may open which port in namespace `clickhouse`:

| Pods | Port | Open to |
|---|---|---|
| ClickHouse | 8443 and 9440, TLS with certificate logins | every pod |
| ClickHouse | 8123, plain http | the operator |
| ClickHouse | 9000 and 9009 | no other pod |
| Keeper | 2181 | ClickHouse |
| Operator | 8888 and 9999, metrics | no pod |

The policies hold where the cluster's network plugin enforces NetworkPolicy; k3s does. Kubernetes always lets a pod's own node reach it, so a process on the node that runs ClickHouse is not held back by them.

To see whether your cluster enforces them, try the ports from a pod in another namespace:

```sh
C=$(kubectl -n clickhouse get pod -l clickhouse.altinity.com/chi=forensic-soc-db -o jsonpath='{.items[0].status.podIP}')
K=$(kubectl -n clickhouse get pod -l clickhouse-keeper.altinity.com/chk=forensic-keeper -o jsonpath='{.items[0].status.podIP}')
kubectl run portcheck -n default --rm -i --restart=Never --image=busybox:1.36 -- sh -c \
  "for t in $C:8443 $C:9440 $C:8123 $C:9000 $C:9009 $K:2181; do nc -w 3 \${t%:*} \${t#*:} </dev/null >/dev/null 2>&1 && echo \$t open || echo \$t closed; done"
```

Ports 8443 and 9440 should be `open` and the other four `closed`. If all six are `open`, the network plugin does not enforce NetworkPolicy.

Two connections inside the namespace are not encrypted: the operator's to ClickHouse, which carries its password, and ClickHouse's to the keeper, which has no login. The policies keep other pods away from both ports.

## Remove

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
helm uninstall pixie -n pl
```

If the operator is deleted first, the installation cannot be deleted, because its finalizer is never processed.

Check afterwards for PersistentVolumeClaims left in the `clickhouse` namespace; they hold the stored evidence.
