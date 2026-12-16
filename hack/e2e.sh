#!/usr/bin/env bash
# End-to-end smoke test against a cluster with the operator already deployed (`make deploy` /
# `make kind-deploy`). Used by CI and runnable locally.
#
# Targets KUBE_CONTEXT if set, otherwise the current kubeconfig context. Needs kubectl (or
# KUBECTL=<path>), jq and curl. Creates and deletes a short-lived probe pod (e2e-probe, a pause
# container) and probe Deployment (e2e-probe, zero replicas) in the operator's namespace.
set -euo pipefail

KUBECTL=${KUBECTL:-kubectl}
for tool in "$KUBECTL" jq curl; do
  if ! command -v "$tool" >/dev/null; then
    echo "e2e.sh needs $tool on PATH (kubectl from this repo: PATH=\"\$PWD/bin:\$PATH\" or KUBECTL=bin/kubectl)" >&2
    exit 2
  fi
done
context_args=()
if [[ -n "${KUBE_CONTEXT:-}" ]]; then context_args=(--context "$KUBE_CONTEXT"); fi
# Every kubectl call below goes to the selected context.
kubectl() { command "$KUBECTL" ${context_args[@]+"${context_args[@]}"} "$@"; }
echo "Context: ${KUBE_CONTEXT:-$(command "$KUBECTL" config current-context 2>/dev/null) (current)}"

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

# On exit, stop the port-forward and delete a probe object that a failed check left behind.
PF=""
probe="" # type/name of the probe object that exists right now, if any
cleanup() {
  if [[ -n "$PF" ]]; then kill "$PF" 2>/dev/null || true; fi
  if [[ -n "$probe" ]]; then kubectl -n "$NS" delete "$probe" --ignore-not-found --wait=false >/dev/null || true; fi
}
trap cleanup EXIT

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
count_deployments() { # namespace
  kubectl get deployments.apps -n "$1" --no-headers | wc -l | tr -d ' '
}
sys_deps_match() {
  sys_deps=$(kubectl get clusterview system -o jsonpath='{.status.deploymentCount}')
  want_deps=$(($(count_deployments kube-system) + $(count_deployments "$NS")))
  [[ "$sys_deps" == "$want_deps" ]]
}
retry 30 sys_deps_match || fail "namespace-filtered view deploymentCount=$sys_deps, want $want_deps"
pass "namespace filter: system view counts $sys_deps deployments"

# Event-driven update: create a pod in a watched namespace and expect status to converge to the
# live pod count (other pods, e.g. a terminating replica, may change it concurrently) well
# within the 1m refreshInterval of the 'system' view.
#
# The 15s limit allows for normal variance on a small kind cluster in CI; it is not a latency
# bound, since convergence time varies with workload (API-server latency, watch delivery,
# workqueue depth, other churn). It must stay well below the 60s resync, or a pass no longer
# shows that the watch path worked. Investigate a flake before raising it.
kubectl -n "$NS" delete pod e2e-probe --ignore-not-found --wait=true >/dev/null
probe=pod/e2e-probe
kubectl -n "$NS" run e2e-probe --image=registry.k8s.io/pause:3.10 --restart=Never \
  --overrides='{"spec":{"securityContext":{"runAsNonRoot":true,"runAsUser":65535,"seccompProfile":{"type":"RuntimeDefault"}},"containers":[{"name":"e2e-probe","image":"registry.k8s.io/pause:3.10","securityContext":{"allowPrivilegeEscalation":false,"capabilities":{"drop":["ALL"]}}}]}}' >/dev/null
retry 15 sys_match || fail "status.podCount=$sys_pods did not converge to $want_sys within 15s of a new pod"
kubectl -n "$NS" delete pod e2e-probe --wait=false >/dev/null
probe=""
pass "status reacts to pod creation via watch (no resync wait)"

# The same for a Deployment. Zero replicas, so it starts no pods and pulls no image.
kubectl -n "$NS" delete deployment.apps e2e-probe --ignore-not-found --wait=true >/dev/null
retry 15 sys_deps_match || fail "status.deploymentCount=$sys_deps, want $want_deps before creating the probe deployment"
before=$sys_deps
probe=deployment.apps/e2e-probe
kubectl -n "$NS" create deployment e2e-probe --image=registry.k8s.io/pause:3.10 --replicas=0 >/dev/null
retry 15 sys_deps_match || fail "status.deploymentCount=$sys_deps did not converge to $want_deps within 15s of a new deployment (was $before)"
kubectl -n "$NS" delete deployment.apps e2e-probe --wait=true >/dev/null
probe=""
retry 15 sys_deps_match || fail "status.deploymentCount=$sys_deps did not converge to $want_deps within 15s of deleting a deployment"
pass "status reacts to deployment creation and deletion via watch"

echo "RBAC (least privilege)"
check() { # verb resource[/subresource] expected
  local res=${2%%/*} args=()
  if [[ "$2" == */* ]]; then args=(--subresource="${2#*/}"); fi
  got=$(kubectl auth can-i "$1" "$res" ${args[@]+"${args[@]}"} --as="$SA" 2>/dev/null || true)
  [[ "$got" == "$3" ]] || fail "can-i $1 $2 = $got, want $3"
}
check list pods yes; check watch nodes yes; check get pods/log yes; check list events yes
check update clusterviews/status yes
check get secrets no; check delete pods no; check update clusterviews no; check create pods no
check list configmaps no
check list deployments.apps yes; check watch deployments.apps yes
check get deployments.apps no; check create deployments.apps no; check update deployments.apps no
check patch deployments.apps no; check delete deployments.apps no
pass "service account can do exactly what it needs"

echo "HTTP API"
kubectl -n "$NS" port-forward svc/clusterview "${PORT}:80" >/dev/null 2>&1 &
PF=$!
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

# The API reads its own cache, which can be briefly behind kubectl.
api_deps_match() {
  api_deps=$(curl -sf "$BASE/api/deployments" | jq 'length')
  want_deps=$(kubectl get deployments.apps -A --no-headers | wc -l | tr -d ' ')
  [[ "$api_deps" == "$want_deps" ]]
}
retry 10 api_deps_match || fail "/api/deployments lists $api_deps, want $want_deps"
curl -sf "$BASE/api/deployments" | jq -e --arg ns "$NS" \
  'map(select(.namespace == $ns and .name == "clusterview")) | length == 1 and .[0].replicas >= 1' >/dev/null \
  || fail "/api/deployments does not list $NS/clusterview"
pass "/api/deployments lists $api_deps deployments, including the operator's"

# Compares pod names with the label selector's result: the operator matches pods to the
# Deployment by ReplicaSet name, so this checks that against the names real controllers produce.
dep_pods_match() {
  dep_pods=$(curl -sf "$BASE/api/namespaces/$NS/deployments/clusterview" | jq -r '[.pods[].name] | sort | join(" ")')
  want_pods=$(kubectl -n "$NS" get pods -l app.kubernetes.io/name=clusterview -o json | jq -r '[.items[].metadata.name] | sort | join(" ")')
  [[ -n "$dep_pods" && "$dep_pods" == "$want_pods" ]]
}
retry 10 dep_pods_match || fail "/api/namespaces/$NS/deployments/clusterview pods='$dep_pods', want '$want_pods'"
pass "/api/namespaces/$NS/deployments/clusterview lists its pods: $dep_pods"

curl -sf "$BASE/api/namespaces/$NS/deployments/clusterview/events" | jq -e 'type == "array"' >/dev/null || fail "deployment events"
pass "/api/namespaces/$NS/deployments/clusterview/events"

[[ $(curl -s -o /dev/null -w '%{http_code}' "$BASE/api/namespaces/$NS/deployments/does-not-exist") == 404 ]] \
  || fail "missing deployment should 404"
pass "missing deployment returns 404"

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
