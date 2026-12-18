#!/bin/sh
# Waits for the ClickHouse server pod and loads the forensic_db schema. The
# schema only creates what is missing, so a second run changes nothing.
set -eu
NS=clickhouse; CHI=forensic-soc-db
kubectl -n "$NS" wait --for=create pod -l clickhouse.altinity.com/chi=$CHI --timeout=300s
kubectl -n "$NS" wait --for=condition=Ready pod -l clickhouse.altinity.com/chi=$CHI --timeout=300s
P=$(kubectl -n "$NS" get pods -l clickhouse.altinity.com/chi=$CHI -o jsonpath='{.items[0].metadata.name}')
kubectl -n "$NS" exec -i "$P" -- clickhouse-client --multiquery < "$(dirname "$0")/schema.sql"
echo "forensic_db schema applied"
