
# Kubernetes StormCenter: Find runtime threats -- store only the evidence

![SBoB tour: rogue state, shadow against SBoB, fragments, fragment and rule detail, process forest](docs/img/sbob-tour.gif)

**Documentation: https://k8sstormcenter.github.io/soc/**

**TLS scanner for PQC readiness: https://scan.fusioncore.ai** 
This little service is built on the exact same stack, but will produce a CBOM only. Otherwise it uses the same stack. You can also do it yourself with the latest pixie build (see fork) :) 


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

- pixie cloud: for visualizing the data across all live clusters as well as the forensic database

- bob-daemon (kubescape fork): for a coarse filtering at any given point in time  
This allows anchoring known malicious signals to kick off the investigation
-> you must use a high-contrast [bill of behavior](https://billofbehavior.com) (sbob) to ensure your false negatives are low and you know your blindspots. You can use bobctl to achieve this. Update here: circuitbreakers are now implemented that will work without SBOBs, but.. yeay, I mean `garbage in garbage out`. The whole point of the behavioral fragments is that they help you match the baseline and you then know you can ignore it. You can even sign off which pieces of the baseline you consider `legit`.

There will be a tutorial at the upcoming [KubeCon Barcelona 2027](https://events.linuxfoundation.org/kubecon-cloudnativecon-europe/program/schedule/?id=1349058), dont miss it, if you want to learn how to use this stack. 

![SBoB admission topology](docs/img/sbob-admission-topology.png)

- clickhouse: for saving the data out of band from your cluster. The sample installer installs the DB onto `the same` cluster, thats NOT the production architecture. Grab your favourite platform engineer to transplant the DB into a seperate location (HA and DR highly recommended). 





## Backlog

These charts and kustomize artefacts contain alpha-builds. Do NOT use in production at this point in time.



## Install

This stack needs a lot (meaning A LOT) of space, it is not performance or memory optimized (YET, look at the pixie fork, the latest builds are more optimized). But, the read and write happens through the pixie-edge-module. It is not a good idea to starve it.

### TL;DR 

Needs `kubectl`, `helm` 3.16 or newer, `git`, `gpg` and nodes with at least 7 GiB memory: Pixie reserves 2 GiB on every node and ClickHouse 2 GiB on one. You can obviously use less memory for Pixie, that means it will age the data out faster. The default settings are very generous at the moment.
You can ignore the `needs kernel headers warning` in almost all cases.

ARM64 nodes are untested. The full steps are in [docs/install.md](docs/install.md).

1. Pixie, with your own account (sign up in the browser on first login). On kernels 6.10 and later, first uncomment the `patches` entry in `charts/pixie/values.yaml`.

```sh
PX=https://github.com/k8sstormcenter/pixie/releases/download/release%2Fcli%2Fv0.8.9-pre-r0.7/cli_linux_amd64
curl -fsSL "$PX" -o px && curl -fsSL "$PX.asc" -o px.asc
curl -fsSL https://github.com/k8sstormcenter-buildbot.gpg | gpg --import
gpg --verify px.asc px && sudo install -m 0755 px /usr/local/bin/px
export PX_CLOUD_ADDR=soc.k8sstormcenter.com
px auth login --manual
export PIXIE_DEPLOY_KEY=$(px deploy-key create -s)
git clone https://github.com/k8sstormcenter/soc && cd soc
helm upgrade --install pixie pixie-operator-chart \
  --repo https://k8sstormcenter.github.io/pixie/helm_charts/operator --version 0.2.0 \
  -n pl --create-namespace -f charts/pixie/values.yaml --set deployKey="$PIXIE_DEPLOY_KEY"
kubectl -n pl wait --for=jsonpath='{.status.vizierPhase}'=Healthy vizier/pixie --timeout=15m
```

2. Everything else (ClickHouse, Kubescape, the export and the daemon of the same Vizier release):

```sh
helm repo add altinity https://helm.altinity.com
helm repo add k8sstormcenter https://k8sstormcenter.github.io/helm-charts
helm dependency build charts/soc
helm upgrade --install soc charts/soc -n honey --create-namespace --timeout 15m
```

3. Check:

```sh
kubectl get pods -n pl; kubectl get pods -n honey; kubectl get pods -n clickhouse
kubectl -n pl logs ds/dx-daemon --tail=20
CH=$(kubectl -n clickhouse get pod -l clickhouse.altinity.com/chi=forensic-soc-db -o name | head -1)
kubectl -n clickhouse exec "$CH" -- clickhouse-client -q "SELECT count() FROM forensic_db.sample_alerts"
```

Running `helm upgrade --install` again changes nothing. Kubescape alone,
without ClickHouse and Pixie: see "Sensor only" in [docs/install.md](docs/install.md).


<img width="1902" height="1139" alt="Screenshot 2026-08-22 at 22 10 12" src="https://github.com/user-attachments/assets/9f796aef-c12f-4bba-b10d-65e3ed46093b" />





## Evidence in ClickHouse 

You can determine what you do with each alert, that means how to correlate anything in the live-data (using `DX`) and what parts to write (`AE`).
To calibrate your setup, you can use simulations (e.g. `bobctl --simulate`) or humans or agents , measure what is relevant for you to save in the DB, vs what is sufficient in memory (24hr by default). Look at the documentation to configure both `dx` as well as `ae` to your own needs.

The lines below are from the earlier export, which wrote more tables:

```
dentry_cache          redis-server  redis  R proc/self/stat   +  sh bash getent whoami cat  (attack exec)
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
