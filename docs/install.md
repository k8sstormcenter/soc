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

{: .note }
**Public release vs. private line:** This `main` branch installs the minimal public release (`sample_alerts`, `conn_stats`, `dns_events`, `http_events`). It is meant as an open baseline you can extend yourself with your own export rules, tables, and views. For the full correlation daemon, full multi-table adaptive export, and governance views, see [Private line (`lts`)](private-line.html) and contact the Kubernetes StormCenter maintainers (or open an issue) to ask for access.

## What you need

- A Kubernetes cluster. The stack is tested on k3s.
- x86-64 (amd64) nodes. ARM64 nodes are untested.
- At least 7 GiB of memory per node. Pixie reserves 2 GiB on every node, and ClickHouse 2 GiB on one node.
- About 60 GB of disk in a small setup. To use less, lower the volume sizes in the values files under `tree/`.
- The kernel headers for the running kernel on every node (Pixie needs them).
- On your workstation: `kubectl`, `helm` 3.16 or newer, `skaffold` v2, `openssl` and `git`. An older `helm` (3.11 for one) renders the charts for a Kubernetes version they do not accept and stops.
- Outbound HTTPS (port 443) from the cluster to the Pixie cloud and to the container registries.

## 1. Install Pixie

Pixie registers with a Pixie cloud. The commands below use the public SOC cloud at `soc.k8sstormcenter.com`, where you create your own account on first login. To use your own Pixie cloud, set `PX_CLOUD_ADDR` to its address instead.

Install the Pixie CLI and log in:

```sh
bash -c "$(curl -fsSL https://withpixie.ai/install.sh)"
export PX_CLOUD_ADDR=soc.k8sstormcenter.com
px auth login --manual
```

Deploy Pixie. The command depends on the kernel version of your nodes (`uname -r`).

**Kernel older than 6.10:**

```sh
px deploy --vizier_version 0.14.20-aedx5 --pem_memory_request 2Gi --pem_memory_limit 4Gi
```

**Kernel 6.10 or newer.** The patch lowers a Pixie eBPF loop limit so that newer kernels load its programs:

```sh
px deploy --vizier_version 0.14.20-aedx5 --pem_memory_request 2Gi --pem_memory_limit 4Gi \
  --patches 'vizier-pem:{"spec":{"template":{"spec":{"containers":[{"name":"pem","args":["--stirling_bpf_loop_limit=41"]}]}}}}'
```

The version is the Vizier release that also publishes the export and the daemon of the next step, so Pixie and the two are one release.

## 2. Install the stack

```sh
git clone https://github.com/k8sstormcenter/soc && cd soc
skaffold deploy -m soc-alpha
```

This installs, in this order:

| Step | Component | Namespace |
|---|---|---|
| 1 | ClickHouse operator and the database `forensic-soc-db`, with its TLS ports and the certificates for them | `clickhouse` |
| 2 | Runtime sensor operator (k8sstormcenter build of the chart) with the SOC rule set and rule binding | `honey` |
| 3 | The export (one Deployment) and the daemon (one per node) of the Vizier release | `aedx` |

The deploy stops with an error if Pixie is not installed in `pl`.

Running `skaffold deploy -m soc-alpha` again changes nothing.

## 3. Check

```sh
kubectl get pods -n pl; kubectl get pods -n honey; kubectl get pods -n aedx; kubectl get pods -n clickhouse
kubectl -n aedx logs ds/dx-daemon --tail=20
CH=$(kubectl -n clickhouse get pod -l clickhouse.altinity.com/chi=forensic-soc-db -o name | head -1)
kubectl -n clickhouse exec "$CH" -- clickhouse-client -q "SELECT count() FROM forensic_db.sample_alerts"
```

All pods should be `Running`. The count grows once the sensor raises alerts.

The tables stay empty until the first alert fires. That is expected: the daemon only collects for alerts. See [How it works](how-it-works.html).

## Sensor only

To run detection without ClickHouse and Pixie:

```sh
skaffold deploy -m soc-kubescape -p standalone
```

The node-agent then sends alerts to an Alertmanager at `alertmanager.honey.svc.cluster.local:9093` (set in `tree/kubescape/values-standalone.yaml`). The stack does not install Alertmanager; run your own there or change the address.

## Certificate logins

The ClickHouse users this stack defines have no password. A client logs in with a client certificate on one of ClickHouse's two TLS ports, 8443 for https and 9440 for the native protocol, and ClickHouse takes the user from the certificate's CN.

`tree/clickhouse-lab/ensure-tls.sh` makes the certificates on every deploy that needs them:

| Secret | Holds | Used by |
|---|---|---|
| `clickhouse/forensic-soc-db-tls` | server certificate, its key, the authority's certificate | ClickHouse, both TLS ports |
| `aedx/adaptive-export-clickhouse-tls` | client certificate with CN `adaptive_export`, its key, the authority's certificate | the export; it may make its tables in the `default` database and insert into them |
| `pl/clickhouse-client-tls` | client certificate with CN `forensic_analyst`, its key, the authority's certificate | the Pixie views, through the Vizier pods that mount it, and you, to read; the user is read-only |

One authority signs all certificates and its key is deleted after signing. A further login therefore needs a new set: when one of the Secrets is missing, or the server's certificate ends within the renewal window, the script makes all of them anew and restarts ClickHouse and the export. A deploy with every Secret in place and inside its validity changes nothing.

If no deploy runs inside the renewal window, the certificates end and the logins fail. Run the script, or the deploy, to make a new set:

```sh
sh tree/clickhouse-lab/ensure-tls.sh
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

In `tree/clickhouse-lab/installation.yaml`:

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

The export's endpoint, user and database are read from these lines at deploy; they are not set a second time.

In the environment of the deploy:

| Variable | Default | Range | Meaning |
|---|---|---|---|
| `CH_TLS_DAYS` | `365` | 2 to 397 | Validity of the certificates in days. |
| `CH_TLS_RENEW_DAYS` | `30` | 1 to `CH_TLS_DAYS` - 1 | A deploy this many days before the end makes a new set. |
| `CLUSTER_DOMAIN` | `cluster.local` | | The cluster's DNS domain, for the server certificate's names. |

A value outside its range stops the deploy with an error.

Two accounts are not in that file and are not certificate users. The ClickHouse operator defines both:

| Account | Login | Reach |
|---|---|---|
| `default` | no password | from inside the ClickHouse pod and the installation's own pods. The deploy uses it through `kubectl exec` to load the schema. |
| `clickhouse_operator` | a random password, made at the first deploy by `tree/clickhouse-lab/ensure-operator-login.sh` | from the operator's pod address only, on ClickHouse's plain http port. The operator has no setting for a client certificate. |

A `kubectl port-forward` into the ClickHouse pod arrives from inside it too, and there the server accepts the name `default` without a password on ports 8123 and 9000. On port 8443 it does so once the handshake has seen a certificate of the authority, the analyst's for one. Whoever may `exec` or `port-forward` in namespace `clickhouse` can therefore act as `default`, which holds every right, so grant those two rights there only to people who administer the store.

The operator's chart would make that password itself, with a value that is printed in its values file. The deploy installs the chart without it. A deploy over an install that already has the chart's password keeps it and prints a warning; to get a random one, remove the stack and the Secret `clickhouse-operator-altinity-clickhouse-operator` in namespace `clickhouse`, and install again.

### Network policies

`tree/clickhouse-lab/network-policies.yaml` says who may open which port in namespace `clickhouse`:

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

```sh
skaffold delete -m soc-alpha
px delete
```

Check afterwards for PersistentVolumeClaims left in the `clickhouse` namespace; they hold the stored evidence.
