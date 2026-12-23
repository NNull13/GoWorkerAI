#!/bin/sh
# Installs the user service (launchd on macOS, systemd on Linux) and follows docs/SERVICE.md with
# one simulated task: a crash, a boot, an upgrade, a clean stop, and a move of the state. Usage:
#   scripts/service-smoke.sh GOWORKER
# GOWORKER is the binary to test. It uses the real service and state directory of the user, so it
# refuses to run where either exists. Meant for CI.
set -eu

fail() {
	echo "service smoke: $1" >&2
	show >&2 || true
	cat "$state/logs/daemon.log" >&2 || true
	exit 1
}

[ "$#" -eq 1 ] || {
	echo "usage: scripts/service-smoke.sh GOWORKER" >&2
	exit 2
}
goworker=$(CDPATH='' cd -- "$(dirname -- "$1")" && pwd -P)/$(basename -- "$1")
case $(uname -s) in
Darwin)
	state="$HOME/Library/Application Support/goworker"
	unit=$HOME/Library/LaunchAgents/io.github.nnull13.goworker.plist
	target=gui/$(id -u)/io.github.nnull13.goworker
	show() { launchctl print "$target"; }
	pid() { launchctl print "$target" 2>/dev/null | sed -n 's/^\tpid = //p'; }
	# A login loads the agents of the user.
	boot() { launchctl bootout --wait "$target" && launchctl bootstrap "gui/$(id -u)" "$unit"; }
	;;
Linux)
	state=$HOME/.config/goworker
	unit=$HOME/.config/systemd/user/goworker.service
	show() { systemctl --user status goworker.service --no-pager; }
	pid() { systemctl --user show goworker.service --property=MainPID --value | sed 's/^0$//'; }
	# With linger, a boot starts the user manager, and the manager starts the service.
	boot() { sudo systemctl restart "user@$(id -u).service"; }
	;;
*)
	echo "service smoke: macOS and Linux only" >&2
	exit 2
	;;
esac
for path in "$state" "$unit"; do
	[ ! -e "$path" ] || {
		echo "service smoke: $path exists; run this on a machine without GoWorkerAI" >&2
		exit 2
	}
done
work=$(mktemp -d)
trap '"$goworker" service uninstall >/dev/null 2>&1 || true; rm -rf -- "$work" "$state"' EXIT

ready() {
	tries=0
	until "$goworker" status >/dev/null 2>&1; do
		tries=$((tries + 1))
		[ "$tries" -lt 300 ] || fail "the daemon did not answer after $1"
		sleep 0.1
	done
}
waiting() { "$goworker" approvals show "$task" >/dev/null 2>&1 || fail "the pending approval was lost after $1"; }

"$goworker" service install
"$goworker" service status >"$work/status"
for line in 'installed: yes' 'running: yes' 'reachable: yes'; do
	grep -qx "$line" "$work/status" || fail "service status does not say '$line' after install"
done

git init -q -b main "$work/app"
git -C "$work/app" -c user.name=smoke -c user.email=smoke@example.invalid commit -q --allow-empty -m init
"$goworker" init --dir "$work/app" >/dev/null
sed -i.bak 's#check: {argv: .*#check: {argv: ["true"], timeout: 1m}#' "$work/app/goworker.yaml"
"$goworker" config apply "$work/app/goworker.yaml" --expect none --yes >/dev/null
printf '{"issue":"Fix the reported issue."}\n' >"$work/request.json"
task=$("$goworker" submit fix-issue --project app --input "$work/request.json" --key smoke | sed -n 's/.*"id":"\([^"]*\)".*/\1/p' | head -n 1)
[ -n "$task" ] || fail "submit returned no task"
"$goworker" wait "$task" --until attention --timeout 2m >/dev/null
hash=$("$goworker" approvals show "$task" 2>/dev/null | sed -n 's/.*"hash":"\([^"]*\)".*/\1/p' | head -n 1)

old=$(pid)
kill -9 "$old"
ready "a crash"
[ "$(pid)" != "$old" ] || fail "no new daemon started after a crash"
waiting "a crash"

boot
ready "a boot"
waiting "a boot"

old=$(pid)
"$goworker" service install
[ "$(pid)" != "$old" ] || fail "installing again kept the old daemon"
waiting "an upgrade"

"$goworker" stop
sleep 6
[ -z "$(pid)" ] || fail "the service started the daemon again after goworker stop"

"$goworker" service uninstall
[ ! -e "$unit" ] || fail "uninstall left $unit"
(umask 077 && tar -C "$(dirname -- "$state")" -cpf "$work/state.tar" goworker)
rm -rf -- "$state"
tar -C "$(dirname -- "$state")" -xpf "$work/state.tar"
"$goworker" service install
waiting "a move"
"$goworker" approve "$task" --hash "$hash" >/dev/null || fail "the task could not be approved after a move"
"$goworker" wait "$task" --timeout 2m | grep -q '"status":"succeeded"' || fail "the task did not succeed"
echo "service smoke passed: $task kept its approval through a crash, a boot, an upgrade, a stop and a move"
