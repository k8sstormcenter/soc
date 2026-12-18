#!/bin/sh
# Ensures the Secret with the ClickHouse operator's own login exists before
# the operator's chart is installed. The chart would make this Secret with a
# password that is printed in its values file; the chart is installed with
# secret.create=false, and this script makes the Secret with a random one.
#
# The operator has no setting for a client certificate, so this one account
# stays a password login. It may log in from the operator's pod only.
#
# An existing Secret is kept as it is, so a second run changes nothing. It is
# marked to be kept by helm, which would otherwise remove it when the chart no
# longer makes it. An install that still has the chart's password is named in
# a warning; docs/install.md says how to change it.
set -eu
NS=clickhouse
SECRET=clickhouse-operator-altinity-clickhouse-operator
USERNAME=clickhouse_operator
PUBLISHED=clickhouse_operator_password

kubectl create namespace "$NS" --dry-run=client -o yaml | kubectl apply -f - >/dev/null

if kubectl -n "$NS" get secret "$SECRET" >/dev/null 2>&1; then
  kubectl -n "$NS" annotate secret "$SECRET" helm.sh/resource-policy=keep --overwrite >/dev/null
  current=$(kubectl -n "$NS" get secret "$SECRET" -o jsonpath='{.data.password}' | base64 -d)
  if [ "$current" = "$PUBLISHED" ]; then
    echo "WARNING: the ClickHouse operator's login still has the chart's published password; see docs/install.md" >&2
  fi
  exit 0
fi

umask 077
dir=$(mktemp -d)
trap 'rm -rf "${dir:?}"' EXIT
trap 'exit 1' INT TERM
printf '%s' "$USERNAME" > "$dir/username"
head -c 32 /dev/urandom | base64 | tr -d '\n=+/' > "$dir/password"
[ "$(wc -c < "$dir/password")" -ge 32 ] || { echo "ERROR: no random password could be made" >&2; exit 1; }
kubectl -n "$NS" create secret generic "$SECRET" \
  --from-file=username="$dir/username" --from-file=password="$dir/password" >/dev/null
kubectl -n "$NS" annotate secret "$SECRET" helm.sh/resource-policy=keep --overwrite >/dev/null
echo "ClickHouse operator login made with a random password"
