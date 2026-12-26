#!/bin/sh
# Follows docs/KUBERNETES.md on a new kind cluster with one simulated task: it deletes the pod while
# the task waits for approval, approves it in the new pod, and fetches the work. Usage:
#   scripts/kubernetes-smoke.sh [IMAGE]
# IMAGE defaults to goworker:local. It needs docker, kind and kubectl, and deletes its cluster.
set -eu

cd "$(dirname -- "$0")/.."
image=${1:-goworker:local}
cluster=goworker-smoke-$$
work=$(mktemp -d)
export KUBECONFIG="$work/kubeconfig"
trap 'kind delete cluster --name "$cluster" >/dev/null 2>&1 || true; rm -rf -- "$work"' EXIT

fail() {
	echo "kubernetes smoke: $1" >&2
	kubectl describe pod goworker-0 >&2 || true
	kubectl logs goworker-0 >&2 || true
	exit 1
}
gw() { kubectl exec goworker-0 -- goworker "$@"; }
rolled_out() { kubectl rollout status statefulset/goworker --timeout=180s || fail "the pod is not ready $1"; }

[ "$image" = goworker:local ] || docker tag "$image" goworker:local
kind create cluster --name "$cluster"
kind load docker-image goworker:local --name "$cluster"
# The strictest Pod Security level, which the guide says the manifest fits.
kubectl label namespace default pod-security.kubernetes.io/enforce=restricted
kubectl apply -f deploy/kubernetes/goworker.yaml
rolled_out "after the first start"

kubectl exec -i goworker-0 -- sh -eu <<'SETUP'
git init -q -b main /data/repos/app
cd /data/repos/app
git -c user.name=smoke -c user.email=smoke@example.invalid commit -q --allow-empty -m init
goworker init --dir "$PWD"
# The image has no tools of a project. This check leaves something to approve and fetch.
sed -i 's#check: {argv: .*#check: {argv: ["/bin/sh", "-c", "echo ok > result.txt"], timeout: 1m}#' goworker.yaml
SETUP
gw config apply /data/repos/app/goworker.yaml
task=$(echo '{"issue": "Describe the bug."}' | kubectl exec -i goworker-0 -- goworker submit fix-issue --project app --input - | sed -n 's/^{"id":"\([^"]*\)".*/\1/p')
[ -n "$task" ] || fail "submit returned no task"
gw wait "$task" --until attention --timeout 2m
gw next
hash=$(gw approvals show "$task" 2>/dev/null | sed -n 's/.*"hash":"\([^"]*\)".*/\1/p' | head -n 1)

kubectl delete pod goworker-0
rolled_out "after its pod was deleted"
gw approve "$task" --hash "$hash" || fail "the new pod lost the pending approval"
gw wait "$task" --timeout 2m | grep -q '"status":"succeeded"' || fail "the task did not succeed"

git init -q "$work/clone"
git -C "$work/clone" -c protocol.ext.allow=always fetch "ext::kubectl exec -i goworker-0 -- %S /data/repos/app" "goworker/$task:goworker/$task"
[ "$(git -C "$work/clone" show "goworker/$task:result.txt")" = ok ] || fail "the fetched branch lacks the work"
echo "kubernetes smoke passed: $task kept its approval in a new pod, and its branch was fetched"
