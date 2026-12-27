#!/bin/sh
# Builds GoWorkerAI from this checkout and opens its window.
#
# usage: scripts/start.sh
#
# The binaries go to dist/. The window starts the daemon next to it when none runs.
set -eu

die() {
	echo "start: $*" >&2
	exit 1
}

[ "$#" -eq 0 ] || die "usage: scripts/start.sh"
command -v go >/dev/null 2>&1 || die "Go not found; install Go 1.27 or later from https://go.dev/dl/"

case $(uname -s) in
Darwin)
	xcode-select -p >/dev/null 2>&1 || die "no C compiler; run: xcode-select --install"
	# The oldest macOS supported. Without it the linker warns about every object.
	export MACOSX_DEPLOYMENT_TARGET="${MACOSX_DEPLOYMENT_TARGET:-13.0}"
	export CGO_CFLAGS="${CGO_CFLAGS:--O2 -g} -mmacosx-version-min=$MACOSX_DEPLOYMENT_TARGET"
	export CGO_LDFLAGS="${CGO_LDFLAGS:--O2 -g} -mmacosx-version-min=$MACOSX_DEPLOYMENT_TARGET"
	;;
Linux)
	if ! command -v cc >/dev/null 2>&1 || ! pkg-config --exists gtk4 webkitgtk-6.0 2>/dev/null; then
		die "the window needs a C compiler, GTK 4 and WebKitGTK 6.0; install them with one of:
  sudo apt install build-essential pkg-config libgtk-4-dev libwebkitgtk-6.0-dev
  sudo dnf install gcc pkgconf-pkg-config gtk4-devel webkitgtk6.0-devel"
	fi
	;;
*) die "macOS and Linux only" ;;
esac

root=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
echo "start: building; the first time takes a few minutes"
(cd -- "$root" && go build -o dist/goworker ./cmd/goworker)
(cd -- "$root/desktop" && go build -tags production -o ../dist/goworker-desktop .)
echo "start: opening the window; the goworker command is $root/dist/goworker"
exec "$root/dist/goworker-desktop"
