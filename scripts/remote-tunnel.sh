#!/bin/sh
# Forwards the socket of a goworker daemon on another machine to a local
# directory, for the goworker CLI and the desktop app. Usage:
#   scripts/remote-tunnel.sh HOST REMOTE_STATE_DIR LOCAL_DIR
# It keeps a private copy of the operator token beside the socket and connects
# again when the connection drops or the daemon restarts. See docs/REMOTE.md.
set -eu

if [ $# -ne 3 ]; then
	echo "usage: $0 HOST REMOTE_STATE_DIR LOCAL_DIR" >&2
	exit 2
fi
host=$1 remote=$2 dir=$3
if [ -e "$dir/state.sqlite" ]; then
	echo "$dir is the state directory of a daemon on this machine; choose another one" >&2
	exit 2
fi
umask 077
mkdir -p "$dir"
chmod 700 "$dir"

# Prints the token, then ends when a restarted daemon has written another one.
# The empty lines end it when the connection is gone.
follow='token=$(cat "$file") || exit 1
echo "$token"
while [ "$(cat "$file" 2>/dev/null)" = "$token" ]; do sleep 2; echo; done'

# A connection of its own: a shared one (ControlMaster) would keep the socket
# forwarded after this script ends.
while :; do
	ssh -o ControlPath=none -o ExitOnForwardFailure=yes -o StreamLocalBindUnlink=yes -o ServerAliveInterval=15 \
		-L "$dir/hub.sock:$remote/hub.sock" "$host" "file='$remote/operator.token'; $follow" </dev/null |
		while read -r token; do
			[ -n "$token" ] || continue
			printf '%s\n' "$token" >"$dir/.operator.token"
			mv "$dir/.operator.token" "$dir/operator.token"
			echo "connected to $host" >&2
		done
	echo "disconnected from $host; trying again" >&2
	sleep 3
done
