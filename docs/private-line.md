---
title: Private line (lts)
nav_order: 4
---

# Private line (`lts`)
{: .no_toc }

1. TOC
{:toc}

The `main` branch installs the minimal public release (`sample_alerts`, `conn_stats`, `dns_events`, `http_events`), meant as an open baseline you can extend yourself. The private **`lts`** line adds the full multi-table adaptive export, `bob-daemon` (`profiles.sbob`) governance views, and the private `dx` alert triage daemon.

To request access to the `lts` branch and registry pull tokens, open an issue in [k8sstormcenter/soc](https://github.com/k8sstormcenter/soc) or contact the Kubernetes StormCenter maintainers.

## ClickHouse certificate authentication (mTLS)

ClickHouse (`clickhouse-forensic-soc-db`) exposes only two TLS ports—`:9440` (native protocol over TLS) and `:8443` (HTTPS)—with no passwords and no plaintext ports. `tree/clickhouse-lab/ensure-tls.sh` runs as a `skaffold` before-hook, mints a one-shot CA (discarding `ca.key` immediately), and creates four Secrets:

| Secret | Namespace | CN / ClickHouse User | Port | Role |
|---|---|---|---|---|
| `forensic-soc-db-tls` | `clickhouse` | Server (`clickhouse-forensic-soc-db`) | `9440`, `8443` | Server TLS certificate & CA |
| `clickhouse-client-tls` | `pl` | `forensic_analyst` | `9440` | `vizier-pem` read-only view queries (`SELECT`, filtered by `PL_NODE_NAME`) |
| `adaptive-export-clickhouse-tls` | `pl` | `ingest_writer` | `9440` | `adaptive-export` sole writer (`CREATE`/`ALTER`/`INSERT` on `forensic_db.*`) |
| `dx-clickhouse-tls` | `honey` | `dx_reader` | `8443` | `dx-daemon` read-only queries (`SELECT` on `forensic_db.*`) |

![ClickHouse Certificate Authentication (mTLS)](img/clickhouse-mtls.svg)

## Data and write path (`bob-daemon-direct` & `pem-direct` → ClickHouse)

All alert correlation happens on the node where the workload runs:

1. **`bob-daemon` (`honey`) → `dx-daemon` (`honey`) via `bob-daemon-direct` (`:50405`)**: `bob-daemon` streams runtime alerts signed with an ECDSA JWT (`node-agent-direct-jwt` / `node-agent-direct-jwt-pub`). `dx-daemon` also syncs `profiles.sbob` (`RuntimeProfile`, `RogueArtifact`) and `bob-daemon-bundle-policy`.
2. **`vizier-pem` (`pl`) → `adaptive-export` (`pl`) via `pem-direct` (`$(HOST_IP):50305`)**: `dx-daemon` sends capture orders and structured Kubescape/dx rows to the co-located `adaptive-export` over `https://adaptive-export-control.pl.svc.cluster.local:9100` (`internalTrafficPolicy: Local`). `adaptive-export` queries the same node's `vizier-pem` over `pem-direct` for the correlated eBPF window.
3. **Single writer into `forensic_db`**: only `adaptive-export` (`ingest_writer` over `:9440` mTLS) writes to ClickHouse—both the `bob-daemon-direct`/`dx` tables (`alerts`, `kubescape_logs`, `kubescape_profiles`, `kubescape_rogueartifacts`, `kubescape_trust`, `adaptive_attribution`) and the `pem-direct` telemetry tables (`http_events`, `dns_events`, `tls_events`, `websocket_events`, `conn_stats`, `redis_events`, `stack_trace`, `dc_snoop`, ...).
4. **Cloud UI views**: `vizier-pem` reads `forensic_db` over `:9440` mTLS as `forensic_analyst`, selecting each node's rows by Kubernetes node name (`PL_NODE_NAME` from `spec.nodeName`).

![Node-Local Write and Read Path](img/pem-bob-write-path.svg)

## SBOB delta suggestions and alert triage

- **Iterative SBOB refinement (`bob-daemon`):** An initial Bill of Behavior (SBOB / `RuntimeProfile`) does not need to be perfect on day one. When a workload's starting profile is incomplete or too coarse, `bob-daemon` can observe live behavior and suggest **profile deltas**—candidate additions capturing newly observed legitimate activity—so operators can review, sign off, and tighten the SBOB iteratively.
- **Separating noise from malicious alerts (`dx`):** Raw runtime alerts on a busy cluster inevitably include routine operational noise alongside real threats. `dx` evaluates incoming alerts to separate standard noise from malicious activity so that only relevant incidents are escalated and preserved as forensic evidence in ClickHouse.
