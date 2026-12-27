#!/bin/sh
# Follows docs/REMOTE.md with this machine as both ends: a daemon, an SSH server of its own on the
# loopback address, the tunnel, and one simulated task used through it. Usage:
#   scripts/remote-smoke.sh GOWORKER
# GOWORKER is the binary to test. It needs sshd and leaves ~/.ssh alone. Meant for CI.
set -eu

[ "$#" -eq 1 ] || {
	echo "usage: scripts/remote-smoke.sh GOWORKER" >&2
	exit 2
}
goworker=$(CDPATH='' cd -- "$(dirname -- "$1")" && pwd -P)/$(basename -- "$1")
scripts=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd -P)
work=$(mktemp -d)
remote=$work/remote
local=$work/local
port=22022
daemon='' tunnel='' sshd=''
cleanup() {
	# The tunnel runs in a group of its own, with its ssh.
	[ -z "$tunnel" ] || kill -- "-$tunnel" 2>/dev/null || true
	for pid in $daemon $sshd; do kill "$pid" 2>/dev/null || true; done
	rm -rf -- "$work"
}
trap cleanup EXIT
fail() {
	echo "remote smoke: $1" >&2
	cat "$work/tunnel.log" "$work/sshd.log" >&2 || true
	exit 1
}
there() { "$goworker" --state-dir "$remote" "$@"; }
here() { "$goworker" --state-dir "$local" "$@"; }
until_ok() { # MESSAGE COMMAND...
	message=$1 tries=0
	shift
	until "$@" >/dev/null 2>&1; do
		tries=$((tries + 1))
		[ "$tries" -lt 200 ] || fail "$message"
		sleep 0.1
	done
}
serve() {
	there serve >>"$work/daemon.log" 2>&1 &
	daemon=$!
	until_ok "the daemon did not start" there status
}

# The machine that runs the agents.
git init -q -b main "$work/app"
git -C "$work/app" -c user.name=smoke -c user.email=smoke@example.invalid commit -q --allow-empty -m init
there init --dir "$work/app"
sed -i 's#check: {argv: .*#check: {argv: ["/bin/sh", "-c", "echo ok > result.txt"], timeout: 1m}#' "$work/app/goworker.yaml"
serve
there config apply "$work/app/goworker.yaml"

ssh-keygen -q -t ed25519 -N '' -f "$work/key"
ssh-keygen -q -t ed25519 -N '' -f "$work/host"
cat >"$work/sshd_config" <<CONFIG
Port $port
ListenAddress 127.0.0.1
HostKey $work/host
AuthorizedKeysFile $work/key.pub
PasswordAuthentication no
StrictModes no
UsePAM no
PidFile none
CONFIG
"$(command -v sshd || echo /usr/sbin/sshd)" -D -f "$work/sshd_config" -E "$work/sshd.log" &
sshd=$!
cat >"$work/ssh_config" <<CONFIG
Host pi
	HostName 127.0.0.1
	Port $port
	User $(id -un)
	IdentityFile $work/key
	IdentitiesOnly yes
	StrictHostKeyChecking accept-new
	UserKnownHostsFile $work/known_hosts
CONFIG
# The tunnel and git call ssh by its name.
mkdir "$work/bin"
printf '#!/bin/sh\nexec %s -F %s "$@"\n' "$(command -v ssh)" "$work/ssh_config" >"$work/bin/ssh"
chmod 700 "$work/bin/ssh"
PATH=$work/bin:$PATH
until_ok "the SSH server did not answer" ssh pi true

# The machine of the person.
setsid "$scripts/remote-tunnel.sh" pi "$remote" "$local" >"$work/tunnel.log" 2>&1 &
tunnel=$!
until_ok "the tunnel did not open" here status
task=$(echo '{"issue": "Describe the bug."}' | here submit fix-issue --project app --input - | sed -n 's/^{"id":"\([^"]*\)".*/\1/p')
[ -n "$task" ] || fail "submit returned no task"
here wait "$task" --until attention --timeout 2m
here inbox
here diff "$task" | grep -q '^+ok$' || fail "the diff did not come through the tunnel"
hash=$(here approvals show "$task" 2>/dev/null | sed -n 's/.*"hash":"\([^"]*\)".*/\1/p' | head -n 1)

# A new daemon writes a new token, and the tunnel brings it.
there stop
wait "$daemon" || true
serve
until_ok "the tunnel did not come back after the daemon restarted" here status
here approve "$task" --hash "$hash"
here wait "$task" --timeout 2m | grep -q '"status":"succeeded"' || fail "the task did not succeed"
here deliver "$task" --confirm-protected main

git init -q "$work/clone"
git -C "$work/clone" fetch "pi:$work/app" main
[ "$(git -C "$work/clone" show FETCH_HEAD:result.txt)" = ok ] || fail "the fetched branch lacks the work"
[ "$(stat -c %a "$local")$(stat -c %a "$local/operator.token")" = 700600 ] || fail "the copy of the token is not private"
echo "remote smoke passed: $task was submitted, approved and delivered through the tunnel, across a restart"
