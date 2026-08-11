#!/usr/bin/env bash
#
# make demo: spins up a management kind cluster running the FleetSync
# operator plus two "target" kind clusters, propagates a ConfigMap to both,
# hand-edits it on one target to simulate drift, and shows the operator
# correcting it on the next reconcile.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

MGMT=fleetsync-mgmt
TARGETS=(fleetsync-prod-us-east fleetsync-prod-eu-west)
NS=default
CM_NS=platform
CM_NAME=app-config
WORKDIR="$(mktemp -d)"
OPERATOR_PID=""

log() { printf '\n\033[1;36m==> %s\033[0m\n' "$1"; }

cleanup() {
  local status=$?
  if [[ -n "$OPERATOR_PID" ]] && kill -0 "$OPERATOR_PID" 2>/dev/null; then
    log "stopping operator (pid $OPERATOR_PID)"
    kill "$OPERATOR_PID" 2>/dev/null || true
    wait "$OPERATOR_PID" 2>/dev/null || true
  fi
  if [[ "$status" -ne 0 && -f "$WORKDIR/operator.log" ]]; then
    log "FAILED (exit $status) — last 40 lines of operator log"
    tail -40 "$WORKDIR/operator.log"
    echo "Full log kept at: $WORKDIR/operator.log"
  else
    rm -rf "$WORKDIR"
  fi
}
trap cleanup EXIT

ensure_cluster() {
  local name="$1"
  if ! kind get clusters | grep -qx "$name"; then
    log "creating kind cluster $name"
    kind create cluster --name "$name"
  else
    log "kind cluster $name already exists, reusing"
  fi
}

log "1/7 creating kind clusters (1 management + ${#TARGETS[@]} targets)"
ensure_cluster "$MGMT"
for t in "${TARGETS[@]}"; do
  ensure_cluster "$t"
done

MGMT_KUBECONFIG="$WORKDIR/mgmt.kubeconfig"
kind get kubeconfig --name "$MGMT" > "$MGMT_KUBECONFIG"
export KUBECONFIG="$MGMT_KUBECONFIG"

log "2/7 installing FleetSync CRDs into $MGMT"
make install

log "3/7 seeding source ConfigMap ($CM_NS/$CM_NAME) and per-cluster kubeconfig Secrets"
kubectl create namespace "$CM_NS" --dry-run=client -o yaml | kubectl apply -f -
kubectl -n "$CM_NS" create configmap "$CM_NAME" \
  --from-literal=log.level=info \
  --from-literal=feature.flag=on \
  --dry-run=client -o yaml | kubectl apply -f -

for t in "${TARGETS[@]}"; do
  # kind's host-mapped port is reachable from this process, so the target
  # cluster's own kubeconfig works unmodified as the Secret payload.
  kind get kubeconfig --name "$t" > "$WORKDIR/$t.kubeconfig"
  kubectl -n "$NS" create secret generic "$t" \
    --from-file=kubeconfig="$WORKDIR/$t.kubeconfig" \
    --dry-run=client -o yaml \
    | kubectl label -f - --local -o yaml env=prod \
    | kubectl apply -f -
  kubectl --kubeconfig "$WORKDIR/$t.kubeconfig" create namespace "$CM_NS" --dry-run=client -o yaml \
    | kubectl --kubeconfig "$WORKDIR/$t.kubeconfig" apply -f -
done

log "4/7 applying the FleetSync custom resource (10s syncInterval for a fast demo)"
cat <<EOF | kubectl apply -f -
apiVersion: fleetsync.fleetsync.dev/v1alpha1
kind: FleetSync
metadata:
  name: fleetsync-demo
  namespace: $NS
spec:
  clusterSelector:
    matchLabels: {env: prod}
  source:
    configMapRef: {name: $CM_NAME, namespace: $CM_NS}
  driftPolicy: correct
  syncInterval: 10s
EOF

log "5/7 building and starting the operator against $MGMT (logs: $WORKDIR/operator.log)"
go build -o "$WORKDIR/manager" ./cmd/main.go
"$WORKDIR/manager" --health-probe-bind-address=:8091 --metrics-bind-address=:8092 \
  > "$WORKDIR/operator.log" 2>&1 &
OPERATOR_PID=$!

log "waiting for the fleet to reach Ready=True (initial sync to both targets)"
ready=""
for _ in $(seq 1 60); do
  ready="$(kubectl -n "$NS" get fleetsync fleetsync-demo -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}' 2>/dev/null || true)"
  [[ "$ready" == "True" ]] && break
  kill -0 "$OPERATOR_PID" 2>/dev/null || { echo "operator process died"; break; }
  sleep 2
done
if [[ "$ready" != "True" ]]; then
  echo "fleet did not reach Ready=True in time" >&2
  kubectl -n "$NS" get fleetsync fleetsync-demo -o yaml
  exit 1
fi
kubectl -n "$NS" get fleetsync fleetsync-demo -o wide
kubectl -n "$NS" get fleetsync fleetsync-demo -o jsonpath='{.status.clusters}' | jq . 2>/dev/null || true

log "6/7 injecting drift directly on ${TARGETS[1]} (bypassing the operator)"
kubectl --kubeconfig "$WORKDIR/${TARGETS[1]}.kubeconfig" -n "$CM_NS" patch configmap "$CM_NAME" \
  --type merge -p '{"data":{"log.level":"debug"}}'

log "waiting for the operator to detect and correct the drift"
# The DriftCorrected phase is a transient status value: the write that
# records it changes the object, which re-triggers the watch and causes an
# immediate follow-up reconcile that (finding no more drift) flips the
# phase straight to Synced. That follow-up typically lands sub-second, well
# under any poll interval — so instead of racing to observe the transient
# phase, check the thing that actually matters: has the target's live
# config been corrected back to match source.
corrected=""
for _ in $(seq 1 60); do
  live="$(kubectl --kubeconfig "$WORKDIR/${TARGETS[1]}.kubeconfig" -n "$CM_NS" \
    get configmap "$CM_NAME" -o jsonpath='{.data.log\.level}' 2>/dev/null || true)"
  [[ "$live" == "info" ]] && { corrected="yes"; break; }
  sleep 2
done
if [[ -z "$corrected" ]]; then
  echo "drift was not corrected in time (target still shows log.level=$live)" >&2
  kubectl -n "$NS" get fleetsync fleetsync-demo -o yaml
  exit 1
fi

log "7/7 final fleet status"
kubectl -n "$NS" get fleetsync fleetsync-demo -o jsonpath='{.status.clusters}' | jq . 2>/dev/null \
  || kubectl -n "$NS" get fleetsync fleetsync-demo -o yaml

echo
echo "Drift on ${TARGETS[1]} (log.level: info -> debug) was corrected back to info."
echo "Operator log: $WORKDIR/operator.log"
echo "Tear down with: make demo-clean"
