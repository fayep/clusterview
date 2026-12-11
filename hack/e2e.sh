#!/usr/bin/env bash
# End-to-end smoke test against the cluster in the current kubeconfig context, with the operator
# already deployed (`make deploy` / `make kind-deploy`). Used by CI and runnable locally.
set -euo pipefail

NS=${NAMESPACE:-clusterview-system}
SA="system:serviceaccount:${NS}:clusterview"
PORT=${E2E_PORT:-18080}
BASE="http://127.0.0.1:${PORT}"

pass() { printf '  \033[32m✓\033[0m %s\n' "$*"; }
fail() { printf '  \033[31m✗\033[0m %s\n' "$*" >&2; dump; exit 1; }
# retry N CMD...: run CMD until it succeeds, up to N times one second apart. Status is
# eventually consistent (e.g. a terminating pod from a rollout), so comparisons retry.
retry() {
  local n=$1; shift
  for _ in $(seq "$n"); do "$@" && return 0; sleep 1; done
  return 1
}
dump() {
  echo "--- operator logs ---" >&2
  kubectl -n "$NS" logs deploy/clusterview --tail=80 >&2 || true
}

echo "Rollout"
kubectl -n "$NS" rollout status deploy/clusterview --timeout=180s >/dev/null || fail "deployment not ready"
pass "deployment ready"

echo "Controller"
kubectl wait clusterview/cluster --for=jsonpath='{.status.conditions[?(@.type=="Ready")].status}'=True --timeout=60s >/dev/null \
  || fail "ClusterView 'cluster' never became Ready"
want_nodes=$(kubectl get nodes --no-headers | wc -l | tr -d ' ')
nodes_match() {
  got_nodes=$(kubectl get clusterview cluster -o jsonpath='{.status.nodeCount}')
  [[ "$got_nodes" == "$want_nodes" ]]
}
retry 30 nodes_match || fail "status.nodeCount=$got_nodes, want $want_nodes"
pass "status.nodeCount=$got_nodes matches cluster"
sys_match() {
  sys_pods=$(kubectl get clusterview system -o jsonpath='{.status.podCount}')
  want_sys=$(kubectl get pods -n kube-system --no-headers | wc -l | tr -d ' ')
  want_sys=$((want_sys + $(kubectl get pods -n "$NS" --no-headers | wc -l | tr -d ' ')))
  [[ "$sys_pods" == "$want_sys" ]]
}
retry 30 sys_match || fail "namespace-filtered view podCount=$sys_pods, want $want_sys"
pass "namespace filter: system view counts $sys_pods pods"

# Event-driven update: create a pod in a watched namespace and expect status to converge to the
# live count (which now includes it) well within the 1m refreshInterval of the 'system' view.
# Comparing against the live count, not "before + 1", keeps this robust to other pods (e.g. a
# terminating replica from a rollout) coming and going at the same time.
#
# About the 15s limit: convergence time varies a lot with workload (API-server latency, watch
# delivery, workqueue depth, other churn in the namespace). 15s is a margin chosen to tolerate
# normal variance on a small kind cluster in CI while staying clearly below the 60s resync, so
# a pass still means the watch path worked. It is not a bound that holds for every cluster or
# load; if it flakes on a busy runner, investigate before raising it.
kubectl -n "$NS" delete pod e2e-probe --ignore-not-found --wait=true >/dev/null
kubectl -n "$NS" run e2e-probe --image=registry.k8s.io/pause:3.10 --restart=Never \
  --overrides='{"spec":{"securityContext":{"runAsNonRoot":true,"runAsUser":65535,"seccompProfile":{"type":"RuntimeDefault"}},"containers":[{"name":"e2e-probe","image":"registry.k8s.io/pause:3.10","securityContext":{"allowPrivilegeEscalation":false,"capabilities":{"drop":["ALL"]}}}]}}' >/dev/null
retry 15 sys_match || fail "status.podCount=$sys_pods did not converge to $want_sys within 15s of a new pod"
kubectl -n "$NS" delete pod e2e-probe --wait=false >/dev/null
pass "status reacts to pod creation via watch (no resync wait)"

echo "RBAC (least privilege)"
check() { # verb resource[/subresource] expected
  local res=${2%%/*} sub=""
  [[ "$2" == */* ]] && sub="--subresource=${2#*/}"
  got=$(kubectl auth can-i "$1" "$res" $sub --as="$SA" 2>/dev/null || true)
  [[ "$got" == "$3" ]] || fail "can-i $1 $2 = $got, want $3"
}
check list pods yes; check watch nodes yes; check get pods/log yes; check list events yes
check update clusterviews/status yes
check get secrets no; check delete pods no; check update clusterviews no; check create pods no
check list configmaps no
pass "service account can do exactly what it needs"

echo "HTTP API"
kubectl -n "$NS" port-forward svc/clusterview "${PORT}:80" >/dev/null 2>&1 &
PF=$!
trap 'kill $PF 2>/dev/null || true' EXIT
for _ in $(seq 30); do curl -sf "$BASE/api/views" >/dev/null && break; sleep 1; done

api_nodes=$(curl -sf "$BASE/api/cluster" | jq '.summary.nodes')
[[ "$api_nodes" == "$want_nodes" ]] || fail "/api/cluster nodes=$api_nodes, want $want_nodes"
pass "/api/cluster reports $api_nodes nodes"

ver=$(curl -sf "$BASE/api/version" | jq -r .version)
[[ -n "$ver" && "$ver" != "null" ]] || fail "/api/version returned no version"
if [[ -n "${EXPECTED_VERSION:-}" ]]; then
  [[ "$ver" == "$EXPECTED_VERSION" ]] || fail "/api/version=$ver, want $EXPECTED_VERSION (ldflags not applied?)"
  label=$(kubectl -n "$NS" get deploy clusterview -o jsonpath='{.metadata.labels.app\.kubernetes\.io/version}')
  [[ "$label" == "$EXPECTED_VERSION" ]] || fail "deployment version label=$label, want $EXPECTED_VERSION"
fi
pass "/api/version reports $ver${EXPECTED_VERSION:+ (matches build and manifests)}"

node=$(kubectl get nodes -o jsonpath='{.items[0].metadata.name}')
pods_on_node=$(curl -sf "$BASE/api/nodes/$node" | jq '.pods | length')
want_on_node=$(kubectl get pods -A --field-selector "spec.nodeName=$node" --no-headers | wc -l | tr -d ' ')
[[ "$pods_on_node" == "$want_on_node" ]] || fail "/api/nodes/$node pods=$pods_on_node, want $want_on_node"
pass "/api/nodes/$node lists $pods_on_node pods"

curl -sf "$BASE/api/nodes/$node/events" | jq -e 'type == "array"' >/dev/null || fail "node events"
pass "/api/nodes/$node/events"

[[ $(curl -s -o /dev/null -w '%{http_code}' "$BASE/api/nodes/does-not-exist") == 404 ]] || fail "missing node should 404"
pass "missing node returns 404"

pod=$(kubectl -n "$NS" get pods -l app.kubernetes.io/name=clusterview --field-selector=status.phase=Running -o jsonpath='{.items[0].metadata.name}')
logs=$(curl -sf "$BASE/api/namespaces/$NS/pods/$pod/logs?tailLines=200" || true)
grep -q "starting manager" <<<"$logs" || fail "pod logs endpoint did not return operator logs"
pass "pod logs via API"

# --max-time makes curl exit non-zero by design; capture first so pipefail doesn't trip.
sse=$(curl -sN --max-time 3 "$BASE/api/stream" 2>/dev/null || true)
grep -q "event: hello" <<<"$sse" || fail "SSE stream"
pass "SSE live-update stream"

ui=$(curl -sf "$BASE/" || true)
grep -qi "<title>ClusterView" <<<"$ui" || fail "UI not served"
pass "UI served at /"

echo "All e2e checks passed."
