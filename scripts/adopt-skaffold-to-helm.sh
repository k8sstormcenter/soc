#!/bin/sh
# Hand over an existing Skaffold-deployed cluster (soc-alpha / soc-stack) to
# the `soc` Helm chart without deleting ClickHouse data or PVCs.
#
# Usage:
#   sh scripts/adopt-skaffold-to-helm.sh [release] [namespace] [chart] [extra helm flags...]
# Defaults:
#   release=soc  namespace=honey  chart=charts/soc
set -eu

REL=${1:-soc}
NS=${2:-honey}
CHART=${3:-charts/soc}
if [ "$#" -ge 3 ]; then
  shift 3
elif [ "$#" -ge 1 ]; then
  shift "$#"
fi
CH_NS=clickhouse

# 1. Preserve rules before handover if still owned by a legacy `kubescape` release.
SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
if [ -f "$SCRIPT_DIR/../tree/kubescape/keep-rules-on-handover.sh" ]; then
  sh "$SCRIPT_DIR/../tree/kubescape/keep-rules-on-handover.sh"
fi

# 2. Render the exact manifests that the target `soc` chart will manage.
#    When the release does not exist yet (first handover), `helm upgrade --install
#    --dry-run=server` aborts on existingResourceConflict before Step 3 can adopt,
#    so use `helm template` offline. For repeat runs on an existing release, use
#    `helm upgrade --dry-run=server` so lookup() templates evaluate live.
if [ -d "$CHART" ] && [ ! -d "$CHART/charts" ]; then
  helm dependency build "$CHART" >/dev/null
fi
RENDERED=$(mktemp)
trap 'rm -f "$RENDERED"' EXIT
if helm status "$REL" -n "$NS" >/dev/null 2>&1; then
  helm upgrade "$REL" "$CHART" -n "$NS" --dry-run=server --reset-then-reuse-values "$@" >"$RENDERED"
else
  helm template "$REL" "$CHART" -n "$NS" "$@" >"$RENDERED"
fi

# 3. Adopt every rendered non-hook object (except the 4 selector-mismatched
#    subchart workloads handled in step 4) using yaml.safe_load_all.
python3 - "$REL" "$NS" "$CH_NS" "$RENDERED" <<'PY'
import subprocess
import sys
import yaml

rel, ns, ch_ns, rendered_path = sys.argv[1:5]

# Skip these 4 subchart workloads because their immutable spec.selector.matchLabels
# embeds app.kubernetes.io/instance (bob-daemon / clickhouse-operator -> <rel>).
skip_workloads = {
    ("DaemonSet", "bob-daemon", ns),
    ("Deployment", "bob-operator", ns),
    ("Deployment", "bob-keeper", ns),
    ("Deployment", "clickhouse-operator-altinity-clickhouse-operator", ch_ns),
}

# Build (api_group, Kind) -> (plural_resource, namespaced) from the live cluster.
api_out = subprocess.check_output(
    ["kubectl", "api-resources", "--no-headers"], text=True
)
api_map = {}
for line in api_out.splitlines():
    parts = line.split()
    if len(parts) < 4:
        continue
    name = parts[0]
    apiversion = parts[-3]
    group = apiversion.split("/", 1)[0] if "/" in apiversion else ""
    namespaced = parts[-2].lower() == "true"
    kind = parts[-1]
    api_map[(group, kind)] = (name, namespaced)

def parse_rendered(path):
    objs = []
    with open(path, "r", encoding="utf-8") as fh:
        text = fh.read()
    # helm --dry-run=server wraps manifests between `MANIFEST:` and `NOTES:` (or `HOOKS:`).
    marker = "\nMANIFEST:\n"
    if marker in text:
        text = text.split(marker, 1)[1]
    elif text.startswith("MANIFEST:\n"):
        text = text[len("MANIFEST:\n"):]
    for end_marker in ("\nNOTES:\n", "\nHOOKS:\n", "\nTEST SUITE:\n"):
        if end_marker in text:
            text = text.split(end_marker, 1)[0]
    for doc in yaml.safe_load_all(text):
        if not isinstance(doc, dict):
            continue
        kind = doc.get("kind")
        api_version = doc.get("apiVersion", "")
        meta = doc.get("metadata") or {}
        name = meta.get("name")
        if not kind or not name:
            continue
        annotations = meta.get("annotations") or {}
        if "helm.sh/hook" in annotations:
            continue
        doc_ns = meta.get("namespace") or ""
        group = api_version.split("/", 1)[0] if "/" in api_version else ""
        objs.append((group, kind, name, doc_ns))
    return objs

seen = set()
for group, kind, name, doc_ns in parse_rendered(rendered_path):
    info = api_map.get((group, kind))
    if info is None:
        print(f"warning: unknown api resource {kind} (group={group!r}), skipping", file=sys.stderr)
        continue
    resource, namespaced = info
    target_ns = (doc_ns or ns) if namespaced else ""
    if (kind, name, target_ns) in skip_workloads:
        continue
    key = (resource, group, name, target_ns)
    if key in seen:
        continue
    seen.add(key)

    res_ref = f"{resource}.{group}" if group else resource
    target = (["-n", target_ns] if namespaced else []) + [f"{res_ref}/{name}"]
    get_cmd = ["kubectl", "get"] + target + ["-o", "jsonpath={.metadata.annotations.meta\\.helm\\.sh/release-name}"]
    proc = subprocess.run(get_cmd, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True)
    if proc.returncode != 0:
        continue
    if proc.stdout.strip() == rel:
        continue

    print(f"adopting {' '.join(target)} -> {rel} ({ns})")
    subprocess.run(
        ["kubectl", "label"] + target + ["app.kubernetes.io/managed-by=Helm", "--overwrite"],
        stdout=subprocess.DEVNULL,
        check=True,
    )
    subprocess.run(
        ["kubectl", "annotate"] + target + [
            f"meta.helm.sh/release-name={rel}",
            f"meta.helm.sh/release-namespace={ns}",
            "--overwrite",
        ],
        stdout=subprocess.DEVNULL,
        check=True,
    )
PY

# 4. Recreate the 4 subchart workloads whose immutable spec.selector.matchLabels
#    carry the old release name (bob-daemon / clickhouse-operator). Use normal
#    delete (NOT --cascade=orphan) so old pods release hostPort :50405 and the
#    bob-keeper RWO PVC cleanly while preserving the PVC and ClickHouse data.
delete_if_old_selector() {
  kind=$1
  name=$2
  target_ns=$3
  cur=$(kubectl -n "$target_ns" get "$kind/$name" \
    -o jsonpath='{.spec.selector.matchLabels.app\.kubernetes\.io/instance}' 2>/dev/null) || return 0
  if [ -z "$cur" ] || [ "$cur" = "$REL" ]; then
    return 0
  fi
  echo "deleting selector-mismatched $kind/$name in $target_ns (instance=$cur -> $REL)"
  kubectl -n "$target_ns" delete "$kind/$name" --wait=true --ignore-not-found
}

delete_if_old_selector daemonset bob-daemon "$NS"
delete_if_old_selector deployment bob-operator "$NS"
delete_if_old_selector deployment bob-keeper "$NS"
delete_if_old_selector deployment clickhouse-operator-altinity-clickhouse-operator "$CH_NS"

# 5. Delete superseded Helm release metadata Secrets (never touches workloads/PVCs).
kubectl -n "$NS" delete secret -l owner=helm,name=bob-daemon --field-selector type=helm.sh/release.v1 --ignore-not-found
kubectl -n "$NS" delete secret -l owner=helm,name=kubescape --field-selector type=helm.sh/release.v1 --ignore-not-found
kubectl -n "$CH_NS" delete secret -l owner=helm,name=clickhouse-operator --field-selector type=helm.sh/release.v1 --ignore-not-found

echo "Handover complete. Now run:"
echo "  helm upgrade --install $REL $CHART -n $NS --reset-then-reuse-values --timeout 15m"
