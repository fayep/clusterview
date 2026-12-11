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
got_nodes=$(kubectl get clusterview cluster -o jsonpath='{.status.nodeCount}')
[[ "$got_nodes" == "$want_nodes" ]] || fail "status.nodeCount=$got_nodes, want $want_nodes"
pass "status.nodeCount=$got_nodes matches cluster"
sys_pods=$(kubectl get clusterview system -o jsonpath='{.status.podCount}')
want_sys=$(kubectl get pods -n kube-system --no-headers | wc -l | tr -d ' ')
want_sys=$((want_sys + $(kubectl get pods -n "$NS" --no-headers | wc -l | tr -d ' ')))
[[ "$sys_pods" == "$want_sys" ]] || fail "namespace-filtered view podCount=$sys_pods, want $want_sys"
pass "namespace filter: system view counts $sys_pods pods"

echo "RBAC (least privilege)"
check() { # verb resource expected
  got=$(kubectl auth can-i "$1" "$2" --as="$SA" 2>/dev/null || true)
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

node=$(kubectl get nodes -o jsonpath='{.items[0].metadata.name}')
pods_on_node=$(curl -sf "$BASE/api/nodes/$node" | jq '.pods | length')
want_on_node=$(kubectl get pods -A --field-selector "spec.nodeName=$node" --no-headers | wc -l | tr -d ' ')
[[ "$pods_on_node" == "$want_on_node" ]] || fail "/api/nodes/$node pods=$pods_on_node, want $want_on_node"
pass "/api/nodes/$node lists $pods_on_node pods"

curl -sf "$BASE/api/nodes/$node/events" | jq -e 'type == "array"' >/dev/null || fail "node events"
pass "/api/nodes/$node/events"

[[ $(curl -s -o /dev/null -w '%{http_code}' "$BASE/api/nodes/does-not-exist") == 404 ]] || fail "missing node should 404"
pass "missing node returns 404"

pod=$(kubectl -n "$NS" get pods -l app.kubernetes.io/name=clusterview -o jsonpath='{.items[0].metadata.name}')
curl -sf "$BASE/api/namespaces/$NS/pods/$pod/logs?tailLines=20" | grep -q "starting manager" \
  || fail "pod logs endpoint did not return operator logs"
pass "pod logs via API"

curl -sN --max-time 3 "$BASE/api/stream" 2>/dev/null | grep -q "event: hello" || fail "SSE stream"
pass "SSE live-update stream"

curl -sf "$BASE/" | grep -qi "<title>ClusterView" || fail "UI not served"
pass "UI served at /"

echo "All e2e checks passed."
