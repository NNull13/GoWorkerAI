#!/bin/sh
# Installs or updates the goworker command on macOS or Linux, without the window.
#
# usage: curl -fsSL https://github.com/NNull13/GoWorkerAI/releases/latest/download/install.sh | sh
#
# It finds out the system, checks what it downloads, and needs no administrator.
# Optional environment:
#   GOWORKER_VERSION   the version to install, such as 2.0.1; default: the latest
#   GOWORKER_BIN       the directory for goworker; default: ~/.local/bin
#   GOWORKER_DOWNLOAD  another address to download from
set -eu

die() {
	echo "install: $*" >&2
	exit 1
}

fetch() { # URL FILE
	if command -v curl >/dev/null 2>&1; then
		curl -fsSL --retry 3 -o "$2" "$1"
	elif command -v wget >/dev/null 2>&1; then
		wget -q -O "$2" "$1"
	else
		die "curl or wget is needed"
	fi
}

# The braces of a function make sh read it all before it runs any of it, so a
# download cut in the middle does nothing.
main() {
	case $(uname -s) in
	Darwin) system=darwin ;;
	Linux) system=linux ;;
	*) die "GoWorkerAI runs on macOS and Linux only" ;;
	esac
	case $(uname -m) in
	x86_64 | amd64) system=${system}_amd64 ;;
	arm64 | aarch64) system=${system}_arm64 ;;
	*) die "there is no version for $(uname -m); it has to be a 64-bit system" ;;
	esac

	releases=https://github.com/NNull13/GoWorkerAI/releases
	from=$releases/latest/download
	[ -z "${GOWORKER_VERSION:-}" ] || from=$releases/download/v${GOWORKER_VERSION#v}
	from=${GOWORKER_DOWNLOAD:-$from}
	[ -n "${GOWORKER_BIN:-}" ] || [ -n "${HOME:-}" ] || die "HOME is not set"
	bin=${GOWORKER_BIN:-$HOME/.local/bin}

	work=$(mktemp -d)
	[ -d "$work" ] || die "cannot create a temporary directory"
	new=
	trap 'rm -rf -- "$work"; [ -z "$new" ] || rm -f -- "$new"' EXIT
	trap 'exit 1' HUP INT TERM

	# The checksums say the name of the archive, which has the version in it.
	fetch "$from/checksums.txt" "$work/checksums.txt" || die "cannot download from $from"
	line=$(grep -E "^[0-9a-f]{64}  goworker_[0-9A-Za-z.+~-]+_$system\.tar\.gz\$" "$work/checksums.txt") ||
		die "$from has no version for $system"
	archive=${line##* }
	echo "install: downloading $archive"
	fetch "$from/$archive" "$work/$archive" || die "cannot download $from/$archive"
	(
		cd -- "$work"
		if command -v sha256sum >/dev/null 2>&1; then
			echo "$line" | sha256sum -c - >/dev/null 2>&1
		else
			echo "$line" | shasum -a 256 -c - >/dev/null 2>&1
		fi
	) || die "$archive is not the file that was published; try again"
	tar -xzf "$work/$archive" -C "$work" goworker
	"$work/goworker" version >/dev/null || die "this computer cannot run $archive"

	# A rename replaces it in one step, also while the old one runs.
	mkdir -p -- "$bin" || die "cannot create $bin"
	new=$bin/.goworker.$$
	cp -- "$work/goworker" "$new" && chmod 755 "$new" && mv -f -- "$new" "$bin/goworker" || die "cannot write to $bin"
	new=
	echo "install: $("$bin/goworker" version) is in $bin/goworker"

	command -v git >/dev/null 2>&1 || echo "install: Git is missing, and goworker needs it. Install the package git."
	case :$PATH: in
	*":$bin:"*) goworker=goworker ;;
	*)
		goworker=$bin/goworker
		echo "install: $bin is not on your PATH. To write only goworker, add it: export PATH=\"$bin:\$PATH\""
		;;
	esac
	echo "install: to keep it running, now and after a restart: $goworker service install"
	echo "install: after an update, run it again when no task is running"
}

main
