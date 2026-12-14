#!/bin/sh
# Create the NexusCompute kind cluster: 1 control-plane + 2 workers, simulated
# GPUs on the workers, tenant Namespaces and the shared checkpoint volume.
# Safe to re-run: every step checks or applies idempotently.
set -eu

CLUSTER="${1:-nexus}"
ROOT="$(cd "$(dirname "$0")/.." && pwd)"

# Host directory shared by both workers (simulated shared storage).
SHARED_DIR="${NEXUS_SHARED_DIR:-$HOME/.nexus/shared}"
mkdir -p "$SHARED_DIR"
case "$(uname -s)" in
  MINGW*|MSYS*|CYGWIN*) SHARED_HOST="$(cygpath -m "$SHARED_DIR")" ;;  # C:/Users/... for Docker Desktop
  *) SHARED_HOST="$SHARED_DIR" ;;
esac

if kind get clusters 2>/dev/null | grep -qx "$CLUSTER"; then
  echo "kind cluster '$CLUSTER' already exists; skipping create"
else
  CFG="$(mktemp)"
  sed -e "s|__SHARED_DIR__|$SHARED_HOST|g" -e "s|^name: nexus$|name: $CLUSTER|" \
    "$ROOT/deploy/kind/cluster.yaml.tmpl" > "$CFG"
  kind create cluster --config "$CFG" --wait 120s
  rm -f "$CFG"
fi

CTX="kind-$CLUSTER"
kubectl --context "$CTX" wait --for=condition=Ready nodes --all --timeout=180s

sh "$ROOT/hack/fake-gpus.sh" "$CLUSTER"

# Tenants: one Namespace per tenant (tenant-<name>), as in the design.
for t in research-a research-b research-c; do
  kubectl --context "$CTX" create namespace "tenant-$t" --dry-run=client -o yaml \
    | kubectl --context "$CTX" label --local -f - "compute.karthik0000007.github.io/tenant=$t" -o yaml \
    | kubectl --context "$CTX" apply -f -
done

kubectl --context "$CTX" apply -f "$ROOT/deploy/kind/shared-storage.yaml"

echo
kubectl --context "$CTX" get nodes -L compute.karthik0000007.github.io/pool \
  -o custom-columns='NAME:.metadata.name,READY:.status.conditions[?(@.type=="Ready")].status,POOL:.metadata.labels.compute\.karthik0000007\.github\.io/pool,SIM-GPU:.status.allocatable.sim\.karthik0000007\.github\.io/gpu'
echo
docker stats --no-stream --format 'table {{.Name}}\t{{.MemUsage}}' $(kind get nodes --name "$CLUSTER")
