#!/bin/sh
# Installs GoWorkerAI.app from its disk image as a person does, opens it, and checks that it starts
# its daemon and leaves it running when it closes. macOS only. Usage:
#   scripts/app-smoke.sh DMG
# It uses /Applications and the state directory of the user, so it refuses to run where either has
# GoWorkerAI. Meant for CI.
set -eu

fail() {
	echo "app smoke: $1" >&2
	[ ! -f "$state/logs/daemon.log" ] || cat "$state/logs/daemon.log" >&2
	exit 1
}
state="$HOME/Library/Application Support/goworker"
app=/Applications/GoWorkerAI.app
[ "$#" -eq 1 ] && [ -f "$1" ] || fail "usage: scripts/app-smoke.sh DMG"
[ ! -e "$app" ] || fail "$app is already there"
[ ! -e "$state" ] || fail "$state is already there"

disk=$(mktemp -d)
hdiutil attach -quiet -nobrowse -readonly -mountpoint "$disk" "$1"
[ "$(readlink "$disk/Applications")" = /Applications ] || fail "the disk image does not lead to Applications"
cp -R "$disk/GoWorkerAI.app" "$app"
hdiutil detach -quiet "$disk"
codesign --verify --deep --strict "$app" || fail "the signature does not verify"

open "$app"
goworker=$app/Contents/MacOS/goworker
tries=0
until "$goworker" status >/dev/null 2>&1; do
	tries=$((tries + 1))
	[ "$tries" -lt 60 ] || fail "no daemon after a minute"
	sleep 1
done
sleep 5
pgrep -x goworkerai-desktop >/dev/null || fail "the window ended"
pkill -x goworkerai-desktop
sleep 2
"$goworker" status >/dev/null || fail "the daemon ended with the window"
"$goworker" stop
echo "app smoke passed: the app opened, and its daemon goes on without it"
