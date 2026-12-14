#!/bin/sh
# Day-0 spike: what does node loss look like in kind?
# Runs a Job pinned to nexus-worker that writes a heartbeat to the shared
# checkpoint volume, pauses that worker's container, and records (with
# elapsed seconds) the node Ready status, taints, Pod and Job state. Then it
# checks that a Pod on nexus-worker2 can read the files, unpauses the worker
# and watches what the old Pod does. Output feeds docs/FAILURE_MODEL.md.
set -eu

CLUSTER="${1:-nexus}"
CTX="kind-$CLUSTER"
NS=tenant-research-a
NODE="$CLUSTER-worker"
OTHER="$CLUSTER-worker2"
K="kubectl --context $CTX"

T0=$(date +%s)
log() { echo "t=+$(( $(date +%s) - T0 ))s $*"; }

$K -n "$NS" delete job spike-writer spike-reader --ignore-not-found --wait=true >/dev/null

cat <<EOF | $K apply -f - >/dev/null
apiVersion: batch/v1
kind: Job
metadata: {name: spike-writer, namespace: $NS}
spec:
  backoffLimit: 0
  template:
    spec:
      restartPolicy: Never
      nodeSelector: {kubernetes.io/hostname: $NODE}
      tolerations:
        - {key: node.kubernetes.io/unreachable, operator: Exists, effect: NoExecute, tolerationSeconds: 30}
        - {key: node.kubernetes.io/not-ready, operator: Exists, effect: NoExecute, tolerationSeconds: 30}
      containers:
        - name: w
          image: busybox:1.37
          command: [sh, -c, 'mkdir -p /ckpt/spike; while true; do echo "\$(date -u +%H:%M:%S) \$(hostname)" >> /ckpt/spike/beat.log; sleep 5; done']
          resources:
            requests: {cpu: 10m, memory: 8Mi, sim.karthik0000007.github.io/gpu: "1"}
            limits: {sim.karthik0000007.github.io/gpu: "1"}
          volumeMounts: [{name: ckpt, mountPath: /ckpt}]
      volumes: [{name: ckpt, persistentVolumeClaim: {claimName: nexus-checkpoints}}]
EOF

$K -n "$NS" wait --for=jsonpath='{.status.ready}'=1 job/spike-writer --timeout=180s >/dev/null
POD=$($K -n "$NS" get pods -l job-name=spike-writer -o jsonpath='{.items[0].metadata.name}')
log "writer pod $POD running on $($K -n "$NS" get pod "$POD" -o jsonpath='{.spec.nodeName}')"
sleep 12

T0=$(date +%s)
log "docker pause $NODE"
docker pause "$NODE" >/dev/null

state() {
  ready=$($K get node "$NODE" -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}')
  taints=$($K get node "$NODE" -o jsonpath='{range .spec.taints[*]}{.key}:{.effect} {end}')
  pod=$($K -n "$NS" get pod "$POD" -o jsonpath='{.status.phase} del={.metadata.deletionTimestamp} conds={range .status.conditions[*]}{.type}={.status}({.reason}) {end}' 2>/dev/null || echo "gone")
  job=$($K -n "$NS" get job spike-writer -o jsonpath='active={.status.active} failed={.status.failed} terminating={.status.terminating} conds={range .status.conditions[*]}{.type}={.status}({.reason}) {end}')
  pods=$($K -n "$NS" get pods -l job-name=spike-writer --no-headers 2>/dev/null | wc -l | tr -d ' ')
  log "node Ready=$ready taints=[$taints] | pod $pod | job $job | jobPods=$pods"
}

i=0
while [ $i -lt 30 ]; do state; sleep 5; i=$((i+1)); done   # ~150 s

log "shared storage check from $OTHER"
cat <<EOF | $K apply -f - >/dev/null
apiVersion: batch/v1
kind: Job
metadata: {name: spike-reader, namespace: $NS}
spec:
  backoffLimit: 0
  template:
    spec:
      restartPolicy: Never
      nodeSelector: {kubernetes.io/hostname: $OTHER}
      containers:
        - name: r
          image: busybox:1.37
          command: [sh, -c, 'wc -l /ckpt/spike/beat.log; tail -2 /ckpt/spike/beat.log']
          resources: {requests: {cpu: 10m, memory: 8Mi}}
          volumeMounts: [{name: ckpt, mountPath: /ckpt}]
      volumes: [{name: ckpt, persistentVolumeClaim: {claimName: nexus-checkpoints}}]
EOF
$K -n "$NS" wait --for=condition=complete job/spike-reader --timeout=120s >/dev/null && \
  log "reader on $OTHER saw: $($K -n "$NS" logs job/spike-reader | tr '\n' ' ')"

BEFORE=$(wc -l < "${NEXUS_SHARED_DIR:-$HOME/.nexus/shared}/tenant-research-a/spike/beat.log" | tr -d ' ')
log "docker unpause $NODE (beat.log has $BEFORE lines)"
docker unpause "$NODE" >/dev/null
i=0
while [ $i -lt 12 ]; do state; sleep 5; i=$((i+1)); done   # ~60 s
AFTER=$(wc -l < "${NEXUS_SHARED_DIR:-$HOME/.nexus/shared}/tenant-research-a/spike/beat.log" | tr -d ' ')
log "after unpause beat.log has $AFTER lines (old pod wrote $((AFTER - BEFORE)) more)"
tail -4 "${NEXUS_SHARED_DIR:-$HOME/.nexus/shared}/tenant-research-a/spike/beat.log"

docker stats --no-stream --format 'table {{.Name}}\t{{.MemUsage}}' $(kind get nodes --name "$CLUSTER")
$K -n "$NS" delete job spike-writer spike-reader --ignore-not-found --wait=false >/dev/null
