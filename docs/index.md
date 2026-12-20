---
title: Home
nav_order: 1
permalink: /
---

# Kubernetes StormCenter
{: .fs-9 }

Find runtime threats in Kubernetes. Store only the evidence.
{: .fs-6 .fw-300 }

[Install](install.html){: .btn .btn-primary .mr-2 } [Source on GitHub](https://github.com/k8sstormcenter/soc){: .btn }

![SBoB tour: rogue state, shadow against SBoB, fragments, fragment and rule detail, process forest](img/sbob-tour.gif)

---

{: .warning }
This is alpha software. The charts and manifests contain alpha builds. Do not use them in production.

Kubernetes StormCenter is a security operations center (SOC) for Kubernetes that runs inside your own cluster. It combines open-source parts that each do one job:

| Part | Job |
|---|---|
| Runtime sensor (node-agent from the [Kubescape](https://kubescape.io) project) | Watches every container with eBPF and raises an alert when a workload does something outside its behavior profile. |
| [Pixie](https://px.dev) | Records recent network traffic, DNS, database protocols, process events and stack traces on each node. |
| Export and daemon (from the Pixie fork's Vizier release) | When an alert fires, collect the matching Pixie data for the pod involved and write it to ClickHouse. |
| [ClickHouse](https://clickhouse.com) | Stores the evidence, in your cluster. |
| Pixie cloud | Shows the [cockpit views](cockpit.html) in the browser. |

![Architecture: the runtime sensor (node-agent) and Pixie on every node feed adaptive storage, which writes evidence to ClickHouse shards; the Pixie UI shows alerts, profiles and graphs](img/architecture.png)

## Why

- **Your data stays with you.** Everything that is collected is written to ClickHouse in your own cluster.
- **You store evidence, not everything.** Only the data around an alert is written.
- **Alerts come with proof.** Each alert leads to the network, process and protocol records that show what happened, or where an attack stopped.

## Get started

1. [Install](install.html) Pixie and the stack on a test cluster.
2. Read [How it works](how-it-works.html) to understand alerts and evidence.
3. Read the [evidence in ClickHouse](evidence.html).
4. Read [Architecture](architecture.html) for ClickHouse mTLS, node-local data flow, and SBOB delta suggestions.
5. Follow [Writing export rules](custom-rules.html) to export additional Pixie tables or custom filtered rows into ClickHouse.
6. If something does not come up, see [Troubleshooting](troubleshooting.html).

The page [Governing agent-written code](adr-harness.html) shows the same stack used for a different purpose: checking whether code written by AI agents keeps a platform team's architecture rules.

## Thanks

This stack builds on the work of the upstream maintainers of its components. Our changes go upstream wherever the maintainers accept them.

![SBoB admission topology](img/sbob-admission-topology.png)
