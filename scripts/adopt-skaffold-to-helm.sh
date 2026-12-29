#!/bin/sh
# Hand over an existing Skaffold-deployed cluster (soc-alpha / soc-stack) to
# the `soc` Helm chart without deleting workloads, PVCs, or ClickHouse data.
#
# Usage:
#   sh scripts/adopt-skaffold-to-helm.sh [release] [namespace] [chart]
# Defaults:
#   release=soc  namespace=honey  chart=charts/soc
set -eu

REL=${1:-soc}
NS=${2:-honey}
CHART=${3:-charts/soc}
CH_NS=clickhouse
PL_NS=pl

# 1. Preserve rules before handover if still owned by a legacy `kubescape` release.
SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
if [ -f "$SCRIPT_DIR/../tree/kubescape/keep-rules-on-handover.sh" ]; then
  sh "$SCRIPT_DIR/../tree/kubescape/keep-rules-on-handover.sh"
fi

adopt() {
  kind=$1
  name=$2
  ns=${3:-}
  if [ -n "$ns" ]; then
    set -- -n "$ns" "$kind/$name"
  else
    set -- "$kind/$name"
  fi
  kubectl get "$@" >/dev/null 2>&1 || return 0
  cur=$(kubectl get "$@" -o jsonpath='{.metadata.annotations.meta\.helm\.sh/release-name}' 2>/dev/null || true)
  if [ "$cur" = "$REL" ]; then
    return 0
  fi
  echo "adopting $* -> $REL ($NS)"
  kubectl label "$@" app.kubernetes.io/managed-by=Helm --overwrite >/dev/null
  kubectl annotate "$@" \
    "meta.helm.sh/release-name=$REL" \
    "meta.helm.sh/release-namespace=$NS" \
    --overwrite >/dev/null
}

adopt_by_selector() {
  selector=$1
  ns=${2:-}
  kinds=$3
  for kind in $kinds; do
    if [ -n "$ns" ]; then
      names=$(kubectl -n "$ns" get "$kind" -l "$selector" -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}' 2>/dev/null || true)
    else
      names=$(kubectl get "$kind" -l "$selector" -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}' 2>/dev/null || true)
    fi
    for name in $names; do
      [ -n "$name" ] && adopt "$kind" "$name" "$ns"
    done
  done
}

# 2. Adopt objects from superseded Helm releases (bob-daemon, kubescape, clickhouse-operator).
NS_KINDS="serviceaccount configmap secret role rolebinding service deployment daemonset statefulset cronjob job pdb"
CLUSTER_KINDS="clusterrole clusterrolebinding mutatingwebhookconfiguration validatingwebhookconfiguration"

for inst in bob-daemon kubescape; do
  adopt_by_selector "app.kubernetes.io/instance=$inst" "$NS" "$NS_KINDS"
  adopt_by_selector "app.kubernetes.io/instance=$inst" "" "$CLUSTER_KINDS"
done
adopt_by_selector "app.kubernetes.io/instance=clickhouse-operator" "$CH_NS" "$NS_KINDS"
adopt_by_selector "app.kubernetes.io/instance=clickhouse-operator" "" "$CLUSTER_KINDS"

# 3. Adopt explicit Skaffold rawYaml objects.
adopt clickhousekeeperinstallation.clickhouse-keeper.altinity.com forensic-keeper "$CH_NS"
adopt clickhouseinstallation.clickhouse.altinity.com forensic-soc-db "$CH_NS"

adopt rules.kubescape.io default-rules "$NS"
adopt runtimerulealertbindings.kubescape.io all-rules-all-pods

adopt serviceaccount pl-adaptive-export-service-account "$PL_NS"
adopt role pl-adaptive-export-role "$PL_NS"
adopt rolebinding pl-adaptive-export-binding "$PL_NS"
adopt clusterrole pl-adaptive-export-cluster-role
adopt clusterrolebinding pl-adaptive-export-cluster-binding
adopt clusterrole pixie-vizier-jwks-reader
adopt clusterrolebinding pixie-vizier-jwks-reader
adopt clusterrole pixie-vizier-workload-profile-reader
adopt clusterrolebinding pixie-vizier-workload-profile-reader
adopt daemonset adaptive-export "$PL_NS"
adopt service adaptive-export-control "$PL_NS"

adopt serviceaccount dx-daemon "$NS"
adopt clusterrole dx-daemon-kubescape-reader
adopt clusterrolebinding dx-daemon-kubescape-reader
adopt role dx-daemon-kssync "$NS"
adopt rolebinding dx-daemon-kssync "$NS"
adopt role dx-daemon-signing-key "$PL_NS"
adopt rolebinding dx-daemon-signing-key "$PL_NS"
adopt daemonset dx-daemon "$NS"
adopt service dx-daemon "$NS"

# 4. Also adopt anything currently rendered by the target chart (best-effort;
#    server dry-run handles lookup() in templates when the cluster is reachable).
if [ -d "$CHART" ] && command -v helm >/dev/null 2>&1; then
  helm upgrade --install "$REL" "$CHART" -n "$NS" --dry-run=server --reset-then-reuse-values 2>/dev/null \
    | awk '
      /^kind:/ { k=$2 }
      /^  name:/ && k!="" { n=$2 }
      /^  namespace:/ && k!="" { ns=$2 }
      /^---$/ { if (k!="" && n!="") print k, n, ns; k=""; n=""; ns="" }
      END { if (k!="" && n!="") print k, n, ns }
    ' | while read -r k n ns; do
      [ -n "$k" ] && [ -n "$n" ] || continue
      adopt "$k" "$n" "${ns:-}"
    done
fi

# 5. Delete superseded Helm release metadata Secrets (never touches workloads/PVCs).
kubectl -n "$NS" delete secret -l owner=helm,name=bob-daemon --ignore-not-found
kubectl -n "$NS" delete secret -l owner=helm,name=kubescape --ignore-not-found
kubectl -n "$CH_NS" delete secret -l owner=helm,name=clickhouse-operator --ignore-not-found

echo "Handover complete. Now run:"
echo "  helm upgrade --install $REL $CHART -n $NS --reset-then-reuse-values --timeout 15m"
