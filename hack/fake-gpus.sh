#!/bin/sh
# Advertise simulated GPUs on the kind workers by patching node status
# (Kubernetes docs: "Advertise Extended Resources for a Node"). No device
# stands behind the number; kube-scheduler only counts it. The kubelet copies
# capacity into allocatable.
#   nexus-worker  -> 4 GPUs   (like "Node B" in the simulated cluster)
#   nexus-worker2 -> 2 GPUs   (like "Node A")
set -eu

CLUSTER="${1:-nexus}"
CTX="kind-$CLUSTER"
RES='sim.karthik0000007.github.io~1gpu'   # "/" is written "~1" in a JSON-Pointer path

patch() {
  node="$1"; count="$2"
  kubectl --context "$CTX" patch node "$node" --subresource=status --type=json \
    -p "[{\"op\":\"add\",\"path\":\"/status/capacity/$RES\",\"value\":\"$count\"}]" >/dev/null
  echo "simulated GPUs: $node = $count"
}

patch "$CLUSTER-worker" 4
patch "$CLUSTER-worker2" 2

# The kubelet copies capacity into allocatable on its next status sync; wait
# for that so the scheduler (and anything run right after dev-up) sees it.
for node in "$CLUSTER-worker" "$CLUSTER-worker2"; do
  i=0
  until [ -n "$(kubectl --context "$CTX" get node "$node" -o jsonpath='{.status.allocatable.sim\.karthik0000007\.github\.io/gpu}')" ]; do
    i=$((i+1)); [ $i -gt 30 ] && { echo "allocatable not updated on $node after 30s" >&2; exit 1; }
    sleep 1
  done
done
