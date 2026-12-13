---
title: Evidence in ClickHouse
nav_order: 5
---

# Evidence in ClickHouse
{: .no_toc }

1. TOC
{:toc}

The export writes to the database `forensic_db` of the ClickHouse installation `forensic-soc-db` in the namespace `clickhouse`. The cockpit views read the same database. An install made with an earlier version has its rows in the database `default`; they stay there.

{: .note }
The table layout is alpha and can change between versions. Treat queries against it as throwaway.

## Who writes which tables

| Written by | Tables |
|---|---|
| The export | `sample_alerts` (every alert), and the Pixie rows of an alert's pod in `conn_stats`, `dns_events` and `http_events` |
| Nothing in this install | The stack's schema (`tree/clickhouse-lab/schema.sql`) creates the database and, in it, the tables of the earlier export and daemon (`alerts` and the `kubescape_` tables). They stay empty. |

The export creates its tables when it starts. They stay empty until the first alert fires.

## Connect

From inside the ClickHouse pod:

```sh
CH=$(kubectl -n clickhouse get pod -l clickhouse.altinity.com/chi=forensic-soc-db -o name | head -1)
kubectl -n clickhouse exec -it "$CH" -- clickhouse-client
```

From outside the pod a login is a client certificate; see [Read as the analyst](install.html#read-as-the-analyst).

## Example queries

```sql
SHOW TABLES FROM forensic_db;

-- how many alerts the sensor has raised
SELECT count() FROM forensic_db.sample_alerts;

-- alerts per rule
SELECT rule_id, count() FROM forensic_db.sample_alerts GROUP BY rule_id ORDER BY count() DESC;

-- the columns of a table
DESCRIBE TABLE forensic_db.conn_stats;
```

## An example

This example is from the earlier export and daemon, which wrote more tables than this install does. After a Redis attack (CVE-2022-0543, a Lua sandbox escape), the evidence for the alert looked like this:

```
dc_snoop              redis-server  redis  R proc/self/stat  +  sh bash getent whoami cat  (commands the attack ran)
dns_events            {"queries":[{"name":"xmr.pool.minergate.com","type":"A"}]}
conn_stats            redis  127.0.0.1  proto:7  sent:19628 recv:39256
redis_events          redis  EVAL  io.popen("getent hosts xmr.pool.minergate.com")
stack_trace           redis  __open;[k] entry_SYSCALL_64_after_hwframe  count:1
adaptive_attribution  redis/sh  R0002  n_anomalies:1846
```

Each line is a different kind of proof for the same event: the files and commands, the DNS lookup of a mining pool, the network connection, the Redis command that started it, and the kernel stack.
