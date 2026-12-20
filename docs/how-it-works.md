---
title: How it works
nav_order: 3
---

# How it works
{: .no_toc }

1. TOC
{:toc}

## From alert to evidence

1. **Watch.** The runtime sensor (node-agent) runs on every node. With eBPF it sees what each container does: processes it starts, files it opens, network connections, system calls and capabilities.
2. **Learn.** While a workload runs normally, the sensor learns its behavior profile. In this stack it learns for at least 10 minutes and at most 24 hours (`learningPeriod` and `maxLearningPeriod` in `charts/soc/values.yaml`). You can also bind a profile you wrote yourself; see the [node-agent documentation on user-defined profiles](https://kubescape.io/docs/operator/bill-of-behavior/).
3. **Alert.** When a container does something its profile does not allow, a rule fires and the sensor raises an alert. The rules and their binding to workloads are in `charts/soc/templates/kubescape/default-rules.yaml` and `charts/soc/templates/kubescape/rule-alert-binding.yaml`.
4. **Collect.** The node-agent streams each alert directly to the daemon on the same node. The daemon's rules (`rules.json` in [`k8s/aedx`](https://github.com/k8sstormcenter/pixie/tree/release/vizier/v0.14.20-aedx5/k8s/aedx) of the release) name what to collect for which alert. Every alert is kept. For the alerts R0001, R0005 and R0011 the daemon also reads the pod's HTTP, DNS or connection rows from Pixie on its node, starting five minutes before the alert, at most once a minute for a pod.
5. **Store.** The daemon sends the rows to the export, and the export writes them to ClickHouse. Only the export writes, and it logs in with a client certificate.
6. **Look.** You read the result in ClickHouse; see [Evidence in ClickHouse](evidence.html).

Alert cooldown is off on purpose. A false positive is fixed by a better profile, not hidden by suppressing repeats.

### What a single alert leaves

The daemon reads Pixie when the alert arrives, and the read ends at that moment. An alert for a started process comes before the request that process then makes, so the first read can be empty. Rows that Pixie records later are read at the pod's next alert of the same rule, if that alert comes more than a minute after the read. A pod that alerts once has its alerts in `sample_alerts` and may have no rows in `http_events`, `dns_events` or `conn_stats`.

Pixie writes a connection row only for a process it has in its process list at its five-second tick. A process that starts and ends between two ticks, one `curl` per request for example, has no row in `conn_stats`.

## What runs where

| Namespace | What runs there |
|---|---|
| `pl` | Pixie (Vizier, and a PEM on every node), the export (one Deployment) and the daemon on every node |
| `honey` | Sensor operator (node-agent on every node, storage) |
| `clickhouse` | ClickHouse operator and the database `forensic-soc-db` |

## What stays in your cluster

- All collected data is stored in ClickHouse in your cluster.
- The cockpit views run as queries in your cluster. The Pixie cloud passes the query results to your browser. If you do not want that either, run your own Pixie cloud and point `PX_CLOUD_ADDR` at it.
