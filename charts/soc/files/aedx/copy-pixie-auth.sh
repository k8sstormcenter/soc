#!/bin/sh
# Copies what dx-daemon needs from Pixie's namespace into its own, as the
# skaffold hook did: the Vizier's signing key, the Pixie API key, the cluster
# ID and the cloud address. A run with nothing changed in pl changes nothing.
set -eu
DX_NS=honey
get() { kubectl -n pl get "$1" "$2" -o jsonpath="{.data.$3}"; }
JWT=$(get secret pl-cluster-secrets jwt-signing-key | base64 -d)
CID=$(get secret pl-cluster-secrets cluster-id | base64 -d)
API=$(get secret pl-adaptive-export-secrets pixie-api-key | base64 -d)
CA=$(get configmap pl-cloud-config PL_CLOUD_ADDR)
[ -n "$JWT" ] && [ -n "$API" ] || { echo "pl lacks the signing key or the Pixie API key" >&2; exit 1; }
kubectl -n "$DX_NS" create secret generic dx-vizier-direct \
  --from-literal=jwt-signing-key="$JWT" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
kubectl -n "$DX_NS" create secret generic dx-pixie-auth \
  --from-literal=api-key="$API" --from-literal=cluster-id="$CID" --from-literal=cloud-addr="$CA" \
  --dry-run=client -o yaml | kubectl apply -f - >/dev/null
echo "dx-vizier-direct and dx-pixie-auth present in $DX_NS"
