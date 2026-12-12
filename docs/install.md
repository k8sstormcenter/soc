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
- x86-64 (amd64) nodes. The dx image is built for amd64 only, so ARM64 nodes do not work yet.
- At least 7 GiB of memory per node. Pixie reserves 2 GiB on every node, and ClickHouse 2 GiB on one node.
- About 60 GB of disk in a small setup. To use less, lower the volume sizes in the values files under `tree/`.
- The kernel headers for the running kernel on every node (Pixie needs them).
- On your workstation: `kubectl`, `helm`, `skaffold` v2, `openssl` and `git`.
- Outbound HTTPS (port 443) from the cluster to the Pixie cloud and to the container registries.

## 1. Install Pixie

The cockpit runs in a Pixie cloud. The commands below use the public SOC cloud at `soc.k8sstormcenter.com`, where you create your own account on first login. To use your own Pixie cloud, set `PX_CLOUD_ADDR` to its address instead.

Install the Pixie CLI and log in:

```sh
bash -c "$(curl -fsSL https://withpixie.ai/install.sh)"
export PX_CLOUD_ADDR=soc.k8sstormcenter.com
px auth login --manual
```

Deploy Pixie. The command depends on the kernel version of your nodes (`uname -r`).

**Kernel older than 6.10:**

```sh
px deploy --vizier_version 0.14.19-pemdq1 --pem_memory_request 2Gi --pem_memory_limit 4Gi
```

**Kernel 6.10 or newer.** The patch lowers a Pixie eBPF loop limit so that newer kernels load its programs:

```sh
px deploy --vizier_version 0.14.19-pemdq1 --pem_memory_request 2Gi --pem_memory_limit 4Gi \
  --patches 'vizier-pem:{"spec":{"template":{"spec":{"containers":[{"name":"pem","args":["--stirling_bpf_loop_limit=41"]}]}}}}'
```

Create an API key. The next step needs it:

```sh
export PIXIE_API_KEY=$(px api-key create -s -d soc)
```

## 2. Install the stack

```sh
git clone https://github.com/k8sstormcenter/soc && cd soc
skaffold deploy -m soc-alpha
```

This installs, in this order:

| Step | Component | Namespace |
|---|---|---|
| 1 | ClickHouse operator and the forensic database `forensic-soc-db` with the `forensic_db` schema | `clickhouse` |
| 2 | Runtime sensor operator (k8sstormcenter build of the chart) with the SOC rule set and rule binding | `honey` |
| 3 | Adaptive export, one per node, next to Pixie | `pl` |
| 4 | dx-daemon, one per node | `honey` |

The deploy stops with an error if Pixie is not installed in `pl`, or if `PIXIE_API_KEY` is not set on the first run. Later runs keep the stored key.

Running `skaffold deploy -m soc-alpha` again changes nothing.

## 3. Check

```sh
kubectl get pods -n pl; kubectl get pods -n honey; kubectl get pods -n clickhouse
kubectl -n honey logs ds/dx-daemon --tail=20
CH=$(kubectl -n clickhouse get pod -l clickhouse.altinity.com/chi=forensic-soc-db -o name | head -1)
kubectl -n clickhouse exec "$CH" -- clickhouse-client -q "SELECT count() FROM forensic_db.kubescape_logs"
```

All pods should be `Running`. The count grows once the sensor raises alerts.

The dx tables stay empty until the first alert fires. That is expected: dx only collects evidence for alerts. See [How it works](how-it-works.html).

Then open the Pixie cloud in your browser, select your cluster and pick a view whose name starts with `dx/`. See [Cockpit views](cockpit.html).

## Sensor only

To run detection without ClickHouse and Pixie:

```sh
skaffold deploy -m soc-kubescape -p standalone
```

The node-agent then sends alerts to an Alertmanager at `alertmanager.honey.svc.cluster.local:9093` (set in `tree/kubescape/values-standalone.yaml`). The stack does not install Alertmanager; run your own there or change the address.

## Export and daemon from the Vizier release

The Pixie fork publishes an export service and a daemon with its Vizier release. `soc-aedx` installs that pair in namespace `aedx`. It stands in for steps 3 and 4 above: deploy one pair, not both.

Pixie and the pair are one release, so install Pixie at the same version:

```sh
px deploy --vizier_version 0.14.20-aedx1 --pem_memory_request 2Gi --pem_memory_limit 4Gi
git clone https://github.com/k8sstormcenter/soc && cd soc
skaffold deploy -m soc-aedx
```

This installs ClickHouse and the sensor as above, then the export (one Deployment) and the daemon (one per node). The daemon sends its rows to the export. Only the export logs in to ClickHouse.

### Certificate login

The export has no password. It logs in on ClickHouse's https port with a client certificate, and ClickHouse takes the user from the certificate's CN.

`tree/clickhouse-lab/ensure-tls.sh` makes the certificates on every deploy that needs them:

| Secret | Holds | Used by |
|---|---|---|
| `clickhouse/forensic-soc-db-tls` | server certificate, its key, the authority's certificate | ClickHouse, https port |
| `aedx/adaptive-export-clickhouse-tls` | client certificate with CN `adaptive_export`, its key, the authority's certificate | the export |

One authority signs both certificates and its key is deleted after signing. A further login therefore needs a new pair: when one of the two Secrets is missing, or the server's certificate ends within the renewal window, the script makes both anew and restarts ClickHouse and the export. A deploy with both Secrets in place and inside their validity changes nothing.

If no deploy runs inside the renewal window, the certificates end and the export's logins fail. Run the script, or the deploy, to make a new pair:

```sh
sh tree/clickhouse-lab/ensure-tls.sh
kubectl -n clickhouse get secret forensic-soc-db-tls -o jsonpath='{.data.tls\.crt}' | base64 -d | openssl x509 -noout -enddate
```

### Settings

In `tree/clickhouse-lab/installation.yaml`:

| Setting | Value | Meaning |
|---|---|---|
| `https_port` | `8443` | The port of the certificate login. Without the server's Secret, ClickHouse starts and this port stays closed. |
| `openSSL/server/verificationMode` | `strict` | A connection without a certificate of the authority ends in the handshake. |
| `openSSL/server/disableProtocols` | `sslv2,sslv3,tlsv1,tlsv1_1` | TLS 1.2 and 1.3 remain. |
| `adaptive_export/ssl_certificates/common_name` | `adaptive_export` | The export's user. The script puts this name into the client certificate. |
| `adaptive_export/grants/query` | `GRANT CREATE TABLE, INSERT ON default.*` | All the export may do: make its tables in the `default` database and insert into them. |
| `export_service/max_execution_time` | `30` | Seconds. The export gives up on a request after the same time. |
| `export_service/max_memory_usage` | `1000000000` | Bytes per query. |

The export's endpoint, user and database are read from these lines at deploy; they are not set a second time.

In the environment of the deploy:

| Variable | Default | Range | Meaning |
|---|---|---|---|
| `CH_TLS_DAYS` | `365` | 2 to 397 | Validity of the certificates in days. |
| `CH_TLS_RENEW_DAYS` | `30` | 1 to `CH_TLS_DAYS` - 1 | A deploy this many days before the end makes a new pair. |
| `CLUSTER_DOMAIN` | `cluster.local` | | The cluster's DNS domain, for the server certificate's names. |

A value outside its range stops the deploy with an error.

The other logins are unchanged: the sensor's log shipper and the analyst use their passwords on ports 8123 and 9000.

## Remove

```sh
skaffold delete -m soc-alpha
px delete
```

Check afterwards for PersistentVolumeClaims left in the `clickhouse` namespace; they hold the stored evidence.
