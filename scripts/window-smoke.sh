#!/bin/sh
# Opens the window on Linux as a person does, with scripts/start.sh, and checks that it draws its
# page and starts its daemon. Needs what start.sh asks for, plus dbus, xvfb, xdotool and
# imagemagick. Usage:
#   scripts/window-smoke.sh
set -eu

[ "$#" -eq 0 ] && [ "$(uname -s)" = Linux ] || {
	echo "usage: scripts/window-smoke.sh (Linux only)" >&2
	exit 2
}
if [ -z "${WINDOW_SMOKE_DIR:-}" ]; then
	WINDOW_SMOKE_DIR=$(mktemp -d)
	export WINDOW_SMOKE_DIR GOWORKER_STATE_DIR="$WINDOW_SMOKE_DIR"
	exec dbus-run-session -- xvfb-run -a -s "-screen 0 1280x900x24" "$0"
fi
root=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
"$root/scripts/start.sh" &
window=$!
trap 'kill "$window" 2>/dev/null || true; "$root/dist/goworker" stop --force >/dev/null 2>&1 || true; rm -rf -- "$WINDOW_SMOKE_DIR"' EXIT

fail() {
	echo "window smoke: $1" >&2
	exit 1
}
opened() {
	id=$(xdotool search --onlyvisible --name '^GoWorkerAI$' 2>/dev/null | head -n 1)
	[ -n "$id" ] && "$root/dist/goworker" status >/dev/null 2>&1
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
echo "window smoke passed: the window drew its page and its daemon answers"
