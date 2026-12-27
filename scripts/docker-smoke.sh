#!/bin/sh
# Runs one simulated task through its check and approval in the goworker image, restarts the
# container, and checks that the state survived. Usage:
#   scripts/docker-smoke.sh [IMAGE]
# IMAGE defaults to goworker:local; build it first with `docker build -t goworker:local .`.
set -eu

image=${1:-goworker:local}
name=goworker-smoke-$$
cleanup() {
	docker rm -f "$name" >/dev/null 2>&1 || true
	docker volume rm "$name" >/dev/null 2>&1 || true
}
trap cleanup EXIT

gw() { docker exec "$name" goworker "$@"; }
fail() {
	echo "$1" >&2
	docker logs "$name" >&2
	exit 1
}
ready() {
	i=0
	until gw status >/dev/null 2>&1; do
		i=$((i + 1))
		[ "$i" -lt 100 ] || fail "the daemon did not answer"
		sleep 0.1
	done
}

# A volume holds the state and the repository stays in the container, so nothing depends on how
# the host shares its folders.
docker run -d --name "$name" -v "$name:/home/goworker/state" "$image" >/dev/null
ready
docker exec -i "$name" sh -eu <<'SETUP'
git init -q -b main app
cd app
printf 'module app\n\ngo 1.22\n' > go.mod
git add go.mod
git -c user.name=smoke -c user.email=smoke@example.invalid commit -qm init
printf '{"issue":"Fix the reported issue."}\n' > ../request.json
goworker init --dir "$PWD" >/dev/null
# The image has no Go, and the simulated agent changes nothing to test.
sed -i 's#check: {argv: .*#check: {argv: ["true"], timeout: 1m}#' goworker.yaml
goworker config apply goworker.yaml --expect none --yes >/dev/null
SETUP
task=$(gw submit fix-issue --project app --input request.json --key smoke | sed -n 's/.*"id":"\([^"]*\)".*/\1/p' | head -n 1)
[ -n "$task" ] || fail "submit returned no task"
gw wait "$task" --until attention --timeout 2m >/dev/null
hash=$(gw approvals show "$task" 2>/dev/null | sed -n 's/.*"hash":"\([^"]*\)".*/\1/p' | head -n 1)

# The restart comes while the task waits for a person: the approval must still be there.
docker restart "$name" >/dev/null
ready
gw approve "$task" --hash "$hash" >/dev/null || fail "the pending approval was lost on restart"
gw wait "$task" --timeout 2m | grep -q '"status":"succeeded"' || fail "the task did not succeed"
echo "docker smoke passed: $task kept its approval across a restart and succeeded"
