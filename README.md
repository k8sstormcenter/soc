
# Kubernetes StormCenter: Find runtime threats -- store only the evidence

![SBoB tour: rogue state, shadow against SBoB, fragments, fragment and rule detail, process forest](docs/img/sbob-tour.gif)


<img width="5026" height="2000" alt="SOCOverview" src="https://github.com/user-attachments/assets/424956cc-b4ba-404f-bb63-c464b9e74730" />


This deploys an the sensors that would be consumed into a SOC for `k8s`, so that you can visualize ongoing attacks, post-exploitation, save the evidence to a clickhouse database.

It employs adaptive exporting and real-time statistical correlation that remains on the node. 
This means:  
- your data never has to leave your datacenter
- you can tune how much evidence you want to save
- what you consider evidence


<img width="1920" height="1080" alt="kcd_sofia" src="https://github.com/user-attachments/assets/762a8740-8006-4bb2-b96c-113846d20e77" />


We expressely thank the upstream maintainers of our main components: KubeScape and Pixie and Ran 




Why its cool, cause it has adaptive features that allow filtering out the noise:
<img width="1445" height="747" alt="PixieDXAttackGraph" src="https://github.com/user-attachments/assets/d50a5e7c-662b-4881-b384-c72de8ea5e96" />
<img width="1454" height="920" alt="PixieDXAttackGraphNoise" src="https://github.com/user-attachments/assets/2bfb2506-31d1-43e2-b2a8-27ca3800f12c" />


## Components:
- pixie (main + out-of-tree): for the 24 hr history of all interesting protocols  
This allows the reconstruction of the attack paths and the construction of evidence that either corroborates that an attack occured or tells you where an attack failed (e.g the initial breach and pivot might have happened but they failed at the exfiltration)

- pixie cloud: for visualizing the data across all live clusters as well as the forensic database

- kubescape (fork): for a coarse filtering at any given point in time  
This allows anchoring known malicious signals to kick off the investigation
-> you must use a high-contrast [bill of behavior](https://billofbehavior.com) (sbob) to ensure your false negatives are low and you know your blindspots. You can use bobctl to achieve this.

- clickhouse: for saving the data out of band from your cluster
Sharded by node




## Backlog

These charts and kustomize artefacts contain alpha-builds. Do NOT use in production at this point in time.



## Install

This stack needs a lot (meaning A LOT) of space, it is not performance or memory optimized at this point in time. If you have too many events, it may OOM. The ktls probes, that intercept the k8s-api traffic especially should be turned off unless an external storage-sink is configured (it gets large)

### TL;DR 

See [docs/install-helm.md](docs/install-helm.md) for the primary Helm install and Skaffold-to-Helm upgrade path (`helm upgrade --install soc charts/soc -n honey --reset-then-reuse-values --timeout 15m`), or use `skaffold deploy -m soc-alpha` below.

Needs `kubectl`, `helm`, `skaffold` v2, `openssl`, `git` and the kernel-headers for
the running kernel (pixie) and nodes with at least
7 GiB memory: Pixie reserves 2 GiB on every node and ClickHouse 2 GiB on one. Make sure that you have enough disk space on
the machines (~60GB in a small setup, or change the sizes in the values)

ARM64 nodes are not supported at the moment

This branch (`lts`) installs these versions:

| Component | Version |
|---|---|
| Pixie (vizier) | `0.14.23-kickass-rc.2` (via Operator `0.2.3-intelligence-rc.1` + `charts/pixie/values.yaml`) |
| bob-daemon chart | `1.41.0-duckling302-kickass-rc8`, images `docker.io/entlein/duckling` (`operator-d1fa0f48`) |
| Adaptive export | `docker.io/tanzeee/adaptive-export:0.16.99-kickass-rc3` |
| dx | `docker.io/tanzeee/dx-daemon:0.6.0-kickass-rc16` |
| ClickHouse | server `24.8`, Altinity operator `0.26.0` |

The export and dx images are pinned by digest in `charts/soc/values.yaml`,
`tree/adaptive-export/adaptive-export.yaml`, and `tree/dx/dx-daemon.yaml`; the
`bob-daemon` chart version is pinned in `charts/soc/Chart.yaml` and `skaffold.yaml`.

1. Pixie, with your own account (sign up in the browser on first login):

```sh
helm upgrade --install pixie \
  https://github.com/k8sstormcenter/pixie/releases/download/release/operator/v0.2.3-intelligence-rc.1/pixie-operator-chart-0.2.3-intelligence-rc.1.tgz \
  -n pl -f charts/pixie/values.yaml --reset-then-reuse-values \
  --set cloudAddr=soc.k8sstormcenter.com:443 \
  --set customDeployKeySecret=pl-deploy-secrets
```

(On upgrades, omit `--set cloudAddr=...` so `--reset-then-reuse-values` keeps the cluster's configured `cloudAddr`.)

(Or with the `px` CLI: `px deploy --vizier_version 0.14.23-kickass-rc.2 --pem_memory_request 2Gi --pem_memory_limit 4Gi`.)

These are rolling builds, they are not GA, for the public images, please see the `main` branch or build your own :)

```sh
export ENTLEIN_PULL_TOKEN='<first value>'
export TANZEEE_PULL_TOKEN='<second value>'

kubectl create namespace honey --dry-run=client -o yaml | kubectl apply -f -

kubectl -n honey create secret docker-registry duckling-pull \
  --docker-server=https://index.docker.io/v1/ --docker-username=entlein \
  --docker-password="$ENTLEIN_PULL_TOKEN" --dry-run=client -o yaml | kubectl apply -f -

kubectl -n honey create secret docker-registry dx-pull \
  --docker-server=https://index.docker.io/v1/ --docker-username=tanzeee \
  --docker-password="$TANZEEE_PULL_TOKEN" --dry-run=client -o yaml | kubectl apply -f -

kubectl -n pl create secret docker-registry adaptive-export-pull \
  --docker-server=https://index.docker.io/v1/ --docker-username=tanzeee \
  --docker-password="$TANZEEE_PULL_TOKEN" --dry-run=client -o yaml | kubectl apply -f -
```

   The secret names are fixed: `honey/duckling-pull` (chart value `imagePullSecrets` in
   `tree/kubescape/values.yaml`), `honey/dx-pull` and `pl/adaptive-export-pull` (set on
   the two DaemonSets). The `pl` namespace exists after step 1. All other images pull
   without a credential.

3. Everything else (ClickHouse, Kubescape, adaptive-export, dx), in the same shell so
   that `PIXIE_API_KEY` from step 1 is still set:

```sh
git clone -b lts https://github.com/k8sstormcenter/soc && cd soc
skaffold deploy -m soc-alpha
```

4. Check:

```sh
kubectl get pods -n pl; kubectl get pods -n honey; kubectl get pods -n clickhouse
kubectl -n honey logs ds/dx-daemon --tail=20
CH=$(kubectl -n clickhouse get pod -l clickhouse.altinity.com/chi=forensic-soc-db -o name | head -1)
kubectl -n clickhouse exec "$CH" -- clickhouse-client -q "SELECT count() FROM forensic_db.kubescape_logs"
```

Running `skaffold deploy -m soc-alpha` again changes nothing. Kubescape alone,
without ClickHouse and Pixie: `skaffold deploy -m soc-kubescape -p standalone`.


<img width="1902" height="1139" alt="Screenshot 2026-08-22 at 22 10 12" src="https://github.com/user-attachments/assets/9f796aef-c12f-4bba-b10d-65e3ed46093b" />





## Architecture (Private `lts` Line)

### ClickHouse Certificate Authentication (mTLS)

ClickHouse (`clickhouse-forensic-soc-db`) exposes only two TLS ports—`:9440` (native protocol over TLS) and `:8443` (HTTPS)—with no passwords and no plaintext ports. `tree/clickhouse-lab/ensure-tls.sh` runs as a `skaffold` before-hook, mints a one-shot CA (discarding `ca.key` immediately), and creates four Secrets:

| Secret | Namespace | CN / ClickHouse User | Port | Role |
|---|---|---|---|---|
| `forensic-soc-db-tls` | `clickhouse` | Server (`clickhouse-forensic-soc-db`) | `9440`, `8443` | Server TLS certificate & CA |
| `clickhouse-client-tls` | `pl` | `forensic_analyst` | `9440` | `vizier-pem` read-only view queries (`SELECT`, filtered by `PL_NODE_NAME`) |
| `adaptive-export-clickhouse-tls` | `pl` | `ingest_writer` | `9440` | `adaptive-export` sole writer (`CREATE`/`ALTER`/`INSERT` on `forensic_db.*`) |
| `dx-clickhouse-tls` | `honey` | `dx_reader` | `8443` | `dx-daemon` read-only queries (`SELECT` on `forensic_db.*`) |

![ClickHouse Certificate Authentication (mTLS)](docs/img/clickhouse-mtls.svg)

### Data & Write Path (`bob-daemon-direct` & `pem-direct` → ClickHouse)

All alert correlation happens on the node where the workload runs:
1. **`bob-daemon` (`honey`) → `dx-daemon` (`honey`) via `bob-daemon-direct` (`:50405`)**: `bob-daemon` streams runtime alerts signed with an ECDSA JWT (`node-agent-direct-jwt` / `node-agent-direct-jwt-pub`). `dx-daemon` also syncs `profiles.sbob` (`RuntimeProfile`, `RogueArtifact`) and `bob-daemon-bundle-policy`.
2. **`vizier-pem` (`pl`) → `adaptive-export` (`pl`) via `pem-direct` (`$(HOST_IP):50305`)**: `dx-daemon` sends capture orders and structured Kubescape/dx rows to the co-located `adaptive-export` over `https://adaptive-export-control.pl.svc.cluster.local:9100` (`internalTrafficPolicy: Local`). `adaptive-export` queries the same node's `vizier-pem` over `pem-direct` for the correlated eBPF window.
3. **Single writer into `forensic_db`**: only `adaptive-export` (`ingest_writer` over `:9440` mTLS) writes to ClickHouse—both the `bob-daemon-direct`/`dx` tables (`alerts`, `kubescape_logs`, `kubescape_profiles`, `kubescape_rogueartifacts`, `kubescape_trust`, `adaptive_attribution`) and the `pem-direct` telemetry tables (`http_events`, `dns_events`, `tls_events`, `websocket_events`, `conn_stats`, `redis_events`, `stack_trace`, `dc_snoop`, ...).
4. **Cloud UI views**: `vizier-pem` reads `forensic_db` over `:9440` mTLS as `forensic_analyst`, selecting each node's rows by Kubernetes node name (`PL_NODE_NAME` from `spec.nodeName`).

![Node-Local Write & Read Path](docs/img/pem-bob-write-path.svg)

### SBOB Delta Suggestions & Alert Triage

* **Iterative SBOB refinement (`bob-daemon`):** An initial Bill of Behavior (SBOB / `RuntimeProfile`) does not need to be perfect on day one. When a workload's starting profile is incomplete or too coarse, `bob-daemon` can observe live behavior and suggest **profile deltas**—candidate additions capturing newly observed legitimate activity—so operators can review, sign off, and tighten the SBOB iteratively.
* **Separating noise from malicious alerts (`dx`):** Raw runtime alerts on a busy cluster inevitably include routine operational noise alongside real threats. `dx` evaluates incoming alerts to separate standard noise from malicious activity so that only relevant incidents are escalated and preserved as forensic evidence in ClickHouse.

## Evidence in ClickHouse 

Kubescape fires the alert; the Adaptive Export writes the correlated Pixie
evidence to `forensic_db`. 

```
dc_snoop              redis-server  redis  R proc/self/stat   +  sh bash getent whoami cat  (attack exec)
dns_events            {"queries":[{"name":"xmr.pool.minergate.com","type":"A"}]}   (also evil.attacker.example.com)
conn_stats            redis  127.0.0.1  proto:7  sent:19628 recv:39256
redis_events          redis  EVAL  io.popen("getent hosts xmr.pool.minergate.com")   (CVE-2022-0543 Lua sandbox escape -> OS cmd)
stack_trace           redis  __open;[k] entry_SYSCALL_64_after_hwframe  count:1
adaptive_attribution  redis/sh  R0002  n_anomalies:1846

... and many more (some unstable and subject to DDL changes)
```

## License

This repository uses a split license structure (see [LICENSE](LICENSE) and [NOTICE](NOTICE)):

- **Repository Source Code:** Licensed under the [Apache License, Version 2.0](LICENSE-APACHE).
- **First-Party Binaries & Container Images:** `Copyright (c) 2026 Entlein. All rights reserved.` (see [LICENSE-BINARIES](LICENSE-BINARIES)), unless a specific component is separately published under an open-source license in its own repository.
- **External & Third-Party Binaries:** Retain their respective original upstream licenses in full.
