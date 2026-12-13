---
title: Private line (lts)
nav_order: 4
---

# Private line (`lts`)
{: .no_toc }

1. TOC
{:toc}

`main` installs the minimal public release (`sample_alerts`, `conn_stats`, `dns_events`, `http_events`) as a baseline you can extend yourself. The private **`lts`** line adds the full multi-table adaptive export, `bob-daemon` (`profiles.sbob`) governance views, and the private `dx` daemon.

To request access to `lts` and registry pull credentials, open an issue in [k8sstormcenter/soc](https://github.com/k8sstormcenter/soc) or contact the maintainers.

## ClickHouse mTLS

`clickhouse-forensic-soc-db` exposes only `:9440` (native TLS) and `:8443` (HTTPS)—no passwords, no plaintext ports. `tree/clickhouse-lab/ensure-tls.sh` mints a one-shot CA (discarding `ca.key`) and writes four Secrets:

| Secret | Namespace | CN / User | Port | Access |
|---|---|---|---|---|
| `forensic-soc-db-tls` | `clickhouse` | Server | `9440`, `8443` | Server TLS cert & CA |
| `clickhouse-client-tls` | `pl` | `forensic_analyst` | `9440` | `vizier-pem` read-only (`SELECT`, filtered by `PL_NODE_NAME`) |
| `adaptive-export-clickhouse-tls` | `pl` | `ingest_writer` | `9440` | `adaptive-export` sole writer (`DDL` + `INSERT` on `forensic_db.*`) |
| `dx-clickhouse-tls` | `honey` | `dx_reader` | `8443` | `dx-daemon` read-only (`SELECT` on `forensic_db.*`) |

![ClickHouse Certificate Authentication (mTLS)](img/clickhouse-mtls.svg)

## Node-local write and read path

1. **`bob-daemon` → `dx-daemon` (`bob-daemon-direct`, `:50405`):** signed ECDSA JWT alert stream (`node-agent-direct-jwt`). `dx-daemon` also syncs `profiles.sbob` (`RuntimeProfile`) and `bob-daemon-bundle-policy`.
2. **`vizier-pem` → `adaptive-export` (`pem-direct`, `$(HOST_IP):50305`):** `dx-daemon` hands off capture orders and sensor rows to the co-located `adaptive-export` on `:9100` (`internalTrafficPolicy: Local`). `adaptive-export` pulls the matching eBPF window from the same node's `vizier-pem`.
3. **Single writer (`adaptive-export`, `:9440` mTLS):** writes both sensor/dx tables (`alerts`, `kubescape_logs`, `kubescape_profiles`, `kubescape_trust`, `adaptive_attribution`) and Pixie telemetry (`http_events`, `dns_events`, `tls_events`, `conn_stats`, `redis_events`, `pgsql_events`, `dentry_cache`, `stack_trace`, `dx_nsswitch`, ...).
4. **UI views (`vizier-pem`, `:9440` mTLS):** reads `forensic_db` as `forensic_analyst`, selecting each node's rows by `PL_NODE_NAME` (`spec.nodeName`).

![Node-Local Write and Read Path](img/pem-bob-write-path.svg)

## SBOB deltas and alert triage

- **SBOB delta suggestions (`bob-daemon`):** An initial SBOB (`RuntimeProfile`) does not need to be complete on day one. `bob-daemon` observes live workload behavior and proposes candidate profile deltas for review and sign-off.
- **Noise vs. malicious alerts (`dx`):** `dx` separates routine operational noise from malicious activity so only relevant incidents are escalated and kept in ClickHouse.
