---
title: Cockpit views
nav_order: 6
---

# Cockpit views
{: .no_toc }

1. TOC
{:toc}

{: .note }
ClickHouse views authenticate with the Vizier's client certificate (`clickhouse_dsn` works out of the box). Views that read tables not written by the minimal `main` export show no rows unless extended. `dx/kube_api`, `dx/websocket_data`, and `dx/tls_handshakes` read Pixie directly and do not need ClickHouse.

Open the Pixie UI and pick `dx/<name>` from the **script** menu (top left). Set the window with `start_time` (default 6h; `dx/fullchain` 90m, `dx/process_forest` 1h, `dx/kube_api` and `dx/tls_handshakes` 5m).

## Typical investigation

1. Open **Host findings** (`dx/host_findings`) and pick a host or order.
2. Open **Shadow Trace** (`dx/shadow_trace`) with `shadow_id` empty, then click a trace link.
3. Inspect live API and TLS activity with `dx/kube_api`, `dx/websocket_data`, and `dx/tls_handshakes`.

## Shadow Trace (`dx/shadow_trace`)

With `shadow_id` empty, **Shadows** lists all traces (time, pod, container, state, profile, host, shadow ID). Clicking a row's `trace` link drills into that single trace:
- behaviour graph and event timeline (`dentry_cache`, `dns_events`, `http_events`, `pgsql_events`, `conn_stats`, `kafka_events.beta`, `dx_nsswitch`, `tls_events`);
- profile reconciliation (profile-only vs. trace-only execs, opens, and paths);
- process forest, namespace switches, captured protocol rows, stack traces, Kubernetes API calls, and WebSocket sessions.

![Shadow Trace behaviour graph and timeline](img/cockpit-shadow-trace-graph.webp)

![Shadow Trace profile reconciliation, Kubernetes API requests, and WebSocket sessions](img/cockpit-shadow-trace-reconciliation.webp)

## Shadow against SBoB (`dx/shadow_sbob`)

For a workload or container (`workload`, `container`), the view sets what the sensor observed against what a bound SBoB covers:
- totals: observed shadow items, items covered by a bound SBoB, the residual that no SBoB covers, and alert events in the window;
- coverage per surface (execs, opens, syscalls, capabilities, ingress, egress), bound SBoB vs. residual;
- alert events per surface and rule;
- a map from shadow items to the fragments and alerts that cover them;
- the fragments and bound SBoBs, with kind, container, signer, and their exec, open, network, and syscall counts.

![dx/shadow_sbob view](img/cockpit-shadow-sbob.webp)

## Fragments (`dx/shadow_fragments`)

The fragments the profiles are built from, on the host and in containers:
- totals: host fragments (kernel, runtime, custom, packages), container fragments that are not learned, bound SBoB profiles, and signed profiles and fragments;
- host fragments and container fragments by class and surface (execs, opens, syscalls, capabilities, ingress, egress);
- a summary per scope and class: profiles, signed, and the item count per surface.

![dx/shadow_fragments view](img/cockpit-shadow-fragments.webp)

## Kubernetes API, WebSocket execs, and TLS

- **`dx/kube_api`** — API server (`6443`) and kubelet (`10250`) requests grouped by client and per request (path, status, latency, TLS flag, audit ID, headers/body). Filter with `path_filter` and `client_filter`.
- **`dx/websocket_data`** — WebSocket sessions (`kubectl exec`, `v5.channel.k8s.io`) and individual frames with command payload and output. Filter with `endpoint_filter` and `kind_filter`.
- **`dx/tls_handshakes`** — Negotiated TLS version, cipher suite, and key-exchange group (e.g. `X25519MLKEM768`) per endpoint and per handshake.

![dx/kube_api view](img/cockpit-kube-api.webp)

![dx/websocket_data view](img/cockpit-websocket-data.webp)

![dx/tls_handshakes view](img/cockpit-tls-handshakes.webp)

## View reference

### Investigation & alerts
{: .no_toc }

| View | Purpose |
|---|---|
| `dx/host_findings` | Findings per host with MITRE-to-pod graph and process details. |
| `dx/incidents` | Order counts per pod and rule. |
| `dx/fullchain` | Attack-chain graph around high-severity pods (severity >= 5). |
| `dx/dns_resolve` | DNS lookups for a given `order_id`. |
| `dx/external_contacts` | Domain names seen in alerts, per pod. |

### Containers & profiles
{: .no_toc }

| View | Purpose |
|---|---|
| `dx/shadow_trace` | Full trace timeline, behaviour graph, and profile reconciliation. |
| `dx/shadow_profiles` | Learned profile per container (execs, opens, network, syscalls, capabilities). |
| `dx/profile_compare` | Diff between authored and learned profiles (last 720h). |
| `dx/profile_coverage` | Governed vs. ungoverned containers per namespace. |
| `dx/signatures` | Profile signatures, trusted signer keys, and allowed paths. |
| `dx/process_forest` | Container process tree, exec/exit counts, and timeline. |

### Live Pixie (no ClickHouse)
{: .no_toc }

| View | Purpose |
|---|---|
| `dx/kube_api` | Kubernetes API server and kubelet HTTP requests. |
| `dx/websocket_data` | `kubectl exec` and other WebSocket frames + output. |
| `dx/tls_handshakes` | Negotiated TLS versions, ciphers, and PQC key-exchange groups. |

### Research only
{: .no_toc }

These views require a specific internal test/benchmark setup and are not intended for general clusters:

| View | Status |
|---|---|
| `dx/evidence_graph` | Research only — single-order/case evidence graph (`order_id`, `case_id`, `investigation_id`). |
| `dx/breakout` | Research only — per-host alert presentation view. |
| `dx/proof_coverage` | Research only — proof-suite coverage against benchmark attacks. |

## Writing your own views

Each view in [`src/pxl_scripts/dx/`](https://github.com/k8sstormcenter/pixie) is a folder with `manifest.yaml`, `<name>.pxl`, and `vis.json`. Test locally with `px run -f <name>.pxl` or in the UI editor (`Ctrl+E` / `Cmd+E`). See the [PxL docs](https://docs.px.dev/reference/pxl/).
