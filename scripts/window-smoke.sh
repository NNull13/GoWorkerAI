#!/bin/sh
# Opens the window on Linux as a person does, and checks that it draws its page, starts its daemon
# and leaves it running when it closes. Needs dbus, xvfb, xdotool and imagemagick. Usage:
#   scripts/window-smoke.sh [PROGRAM]
# PROGRAM opens the window: goworkerai-desktop when the .deb is installed, or the path of the
# AppImage. The default is scripts/start.sh, which builds it first and needs what it asks for.
set -eu

[ "$#" -le 1 ] && [ "$(uname -s)" = Linux ] || {
	echo "usage: scripts/window-smoke.sh [PROGRAM] (Linux only)" >&2
	exit 2
}
if [ -z "${WINDOW_SMOKE_DIR:-}" ]; then
	WINDOW_SMOKE_DIR=$(mktemp -d)
	export WINDOW_SMOKE_DIR GOWORKER_STATE_DIR="$WINDOW_SMOKE_DIR"
	exec dbus-run-session -- xvfb-run -a -s "-screen 0 1280x900x24" "$0" "$@"
fi
root=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
program=${1:-$root/scripts/start.sh}
case $program in
*.AppImage) goworker=$WINDOW_SMOKE_DIR/bin/goworker ;; # the window leaves it there
"$root/scripts/start.sh") goworker=$root/dist/goworker ;;
*) goworker=goworker ;;
esac
"$program" &
window=$!
trap 'kill "$window" 2>/dev/null || true; "$goworker" stop --force >/dev/null 2>&1 || true; rm -rf -- "$WINDOW_SMOKE_DIR"' EXIT

fail() {
	echo "window smoke: $1" >&2
	exit 1
}
opened() {
	id=$(xdotool search --onlyvisible --name '^GoWorkerAI$' 2>/dev/null | head -n 1)
	[ -n "$id" ] && "$goworker" status >/dev/null 2>&1
}
# A page that does not load leaves one flat color; text alone has dozens of shades.
drawn() { [ "$(import -window "$id" png:- | identify -format %k png:-)" -gt 100 ]; }

tries=0
until opened && drawn; do
	kill -0 "$window" 2>/dev/null || fail "the window ended"
	tries=$((tries + 1))
	[ "$tries" -lt 600 ] || fail "no window with a page, or no daemon, after 10 minutes"
	sleep 1
done

xdotool windowkill "$id"
tries=0
while kill -0 "$window" 2>/dev/null; do
	tries=$((tries + 1))
	[ "$tries" -lt 30 ] || fail "the window did not close"
	sleep 1
done
"$goworker" status >/dev/null 2>&1 || fail "the daemon ended with the window"
echo "window smoke passed: the window drew its page, and its daemon goes on without it"
