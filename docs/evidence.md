---
title: Evidence in ClickHouse
nav_order: 6
---

# Evidence in ClickHouse
{: .no_toc }

1. TOC
{:toc}

The export writes to `forensic_db` in `clickhouse/forensic-soc-db`. Schema is alpha and may change between releases.

## Tables

| Line | Tables |
|---|---|
| Public (`main`) | `sample_alerts`, `conn_stats`, `dns_events`, `http_events` |
| Private (`lts`) | Adds `alerts`, `kubescape_logs`, `kubescape_profiles`, `kubescape_trust`, `adaptive_attribution`, `dentry_cache`, `tls_events`, `redis_events`, `pgsql_events`, `mysql_events`, `mongodb_events`, `cql_events`, `amqp_events`, `kafka_events.beta`, `stack_trace`, `dx_nsswitch`, `creds_change` |

Tables stay empty until the first alert fires.

## Querying ClickHouse

```sh
CH=$(kubectl -n clickhouse get pod -l clickhouse.altinity.com/chi=forensic-soc-db -o name | head -1)
kubectl -n clickhouse exec -it "$CH" -- clickhouse-client
```

From outside the pod, log in with a client certificate (see [Install](install.html#read-as-the-analyst)).

```sql
SHOW TABLES FROM forensic_db;
SELECT count() FROM forensic_db.sample_alerts;
SELECT rule_id, count() FROM forensic_db.sample_alerts GROUP BY rule_id ORDER BY count() DESC;
DESCRIBE TABLE forensic_db.conn_stats;
```

## Example evidence (`lts`, Redis CVE-2022-0543)

```
dentry_cache          redis-server  redis  R proc/self/stat  +  sh bash getent whoami cat
dns_events            {"queries":[{"name":"xmr.pool.minergate.com","type":"A"}]}
conn_stats            redis  127.0.0.1  proto:7  sent:19628 recv:39256
redis_events          redis  EVAL  io.popen("getent hosts xmr.pool.minergate.com")
stack_trace           redis  __open;[k] entry_SYSCALL_64_after_hwframe  count:1
adaptive_attribution  redis/sh  R0002  n_anomalies:1846
```
