#!/usr/bin/env bash
# Forwards localhost:PORT to the ClusterView service and keeps doing so across restarts and
# upgrades. `kubectl port-forward` attaches to a single pod and exits when that pod goes away
# (e.g. during a rollout); this restarts it until interrupted with Ctrl-C.
#
#   hack/port-forward.sh [PORT]      (default 8080; extra kubectl flags via KUBECTL_ARGS)
set -euo pipefail

port=${1:-8080}
ns=${NAMESPACE:-clusterview-system}
kubectl=${KUBECTL:-kubectl}
read -r -a extra <<<"${KUBECTL_ARGS:-}"

trap 'echo; exit 0' INT TERM
echo "ClusterView UI: http://localhost:$port (Ctrl-C to stop)"
while true; do
  # Wait for a ready replica so a rollout in progress doesn't attach to a terminating pod.
  "$kubectl" ${extra[@]+"${extra[@]}"} -n "$ns" rollout status deploy/clusterview --timeout=120s >/dev/null 2>&1 || true
  "$kubectl" ${extra[@]+"${extra[@]}"} -n "$ns" port-forward svc/clusterview "$port:80" >/dev/null 2>&1 || true
  echo "$(date +%H:%M:%S) port-forward ended (pod replaced?); reconnecting…"
  sleep 1
done
