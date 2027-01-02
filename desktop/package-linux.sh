#!/bin/sh
# Builds the window for Linux, with the goworker CLI inside, as a .deb for
# Debian and Ubuntu and as an AppImage that brings its libraries with it.
#
# usage: desktop/package-linux.sh [output-dir]    (default: dist/linux)
#
# Builds for the architecture of this machine. Needs what scripts/start.sh asks
# for, plus dpkg-dev, patchelf, librsvg2-dev and curl. The programs need the
# glibc of this machine or a later one, so build on the oldest system supported.
#
# Optional environment:
#   VERSION  N, N.N, or N.N.N; default: the latest v* tag, or 0.0.0
set -eu

die() {
	echo "package-linux: $*" >&2
	exit 1
}

[ "$#" -le 1 ] || die "usage: package-linux.sh [output-dir]"
[ "$(uname -s)" = Linux ] || die "this script runs on Linux only"
for tool in go git curl dpkg-deb dpkg-shlibdeps patchelf pkg-config sha256sum; do
	command -v "$tool" >/dev/null 2>&1 || die "$tool not found"
done

# linuxdeploy gathers the libraries of the AppImage, and the runtime starts it.
linuxdeploy=1-alpha-20251107-1
runtime=20251108
arch=$(go env GOARCH)
case $arch in
amd64)
	machine=x86_64
	linuxdeploy_sum=c20cd71e3a4e3b80c3483cef793cda3f4e990aca14014d23c544ca3ce1270b4d
	runtime_sum=2fca8b443c92510f1483a883f60061ad09b46b978b2631c807cd873a47ec260d
	;;
arm64)
	machine=aarch64
	linuxdeploy_sum=620095110d693282b8ebeb244a95b5e911cf8f65f76c88b4b47d16ae6346fcff
	runtime_sum=00cbdfcf917cc6c0ff6d3347d59e0ca1f7f45a6df1a428a0d6d8a78664d87444
	;;
*) die "unsupported GOARCH '$arch'" ;;
esac

desktop=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
root=$(dirname -- "$desktop")

version=${VERSION:-}
if [ -z "$version" ]; then
	tag=$(git -C "$root" describe --tags --match 'v[0-9]*' --abbrev=0 2>/dev/null || true)
	version=${tag#v}
	version=${version%%-*}
	version=${version:-0.0.0}
fi
printf '%s\n' "$version" | grep -Eqx '[0-9]+(\.[0-9]+){0,2}' || die "VERSION must be N, N.N, or N.N.N, got '$version'"

out=${1:-$root/dist/linux}
mkdir -p -- "$out" || die "cannot create output directory '$out'"
out=$(CDPATH='' cd -- "$out" && pwd)
stage=$(mktemp -d "$out/.stage.XXXXXX")
trap 'rm -rf -- "$stage"' EXIT
trap 'exit 1' HUP INT TERM

echo "package-linux: building $version for linux/$arch"
CGO_ENABLED=1 go -C "$desktop" build -tags production -trimpath -ldflags '-s -w' -o "$stage/goworkerai-desktop" .
CGO_ENABLED=0 go -C "$root" build -trimpath -ldflags '-s -w' -o "$stage/goworker" ./cmd/goworker

# ---- The .deb ----

deb=$stage/deb
install -D -m 755 -t "$deb/usr/bin" "$stage/goworkerai-desktop" "$stage/goworker"
install -D -m 644 -t "$deb/usr/share/applications" "$desktop/packaging/linux/goworkerai.desktop"
install -D -m 644 "$desktop/packaging/icon.svg" "$deb/usr/share/icons/hicolor/scalable/apps/goworkerai.svg"
install -D -m 644 "$desktop/packaging/icon.png" "$deb/usr/share/icons/hicolor/1024x1024/apps/goworkerai.png"
install -D -m 644 "$root/LICENCE" "$deb/usr/share/doc/goworkerai/copyright"
install -D -m 644 -t "$deb/usr/share/doc/goworkerai" "$root/THIRD_PARTY_NOTICES.md"

install -D -m 644 "$desktop/packaging/linux/apparmor" "$deb/etc/apparmor.d/goworkerai"
install -D -m 755 "$desktop/packaging/linux/postinst" "$deb/DEBIAN/postinst"
echo /etc/apparmor.d/goworkerai >"$deb/DEBIAN/conffiles"

# dpkg-shlibdeps names the packages of the libraries that the window uses.
mkdir -p "$stage/shlibs/debian"
: >"$stage/shlibs/debian/control"
depends=$(cd -- "$stage/shlibs" && dpkg-shlibdeps -O "$deb/usr/bin/goworkerai-desktop" 2>/dev/null | sed -n 's/^shlibs:Depends=//p')
case $depends in
*libwebkitgtk-6.0-4*) ;;
*) die "could not find the packages that the window needs, got '$depends'" ;;
esac
cat >"$deb/DEBIAN/control" <<CONTROL
Package: goworkerai
Version: $version
Architecture: $arch
Maintainer: NoName13 <33531197+NNull13@users.noreply.github.com>
Installed-Size: $(du -sk "$deb/usr" | cut -f1)
Depends: $depends, bubblewrap, xdg-dbus-proxy, git (>= 1:2.38)
Section: devel
Priority: optional
Homepage: https://github.com/NNull13/GoWorkerAI
Description: Run coding agents on your Git repositories and decide what lands
 A window and the goworker command. They drive the agent tools you already have,
 such as Claude Code, Codex and Antigravity, in separate copies of your projects.
CONTROL
dpkg-deb --root-owner-group --build "$deb" "$stage/GoWorkerAI-linux-$arch.deb" >/dev/null

# ---- The AppImage ----

download() { # URL SHA256 FILE
	curl -fsSL --retry 3 -o "$3" "$1" || die "cannot download $1"
	echo "$2  $3" | sha256sum --check --quiet - || die "$1 is not the file expected"
	chmod 755 "$3"
}
image=$stage/image
mkdir "$image"
download "https://github.com/linuxdeploy/linuxdeploy/releases/download/$linuxdeploy/linuxdeploy-$machine.AppImage" \
	"$linuxdeploy_sum" "$image/linuxdeploy-$machine.AppImage"
download "https://github.com/AppImage/type2-runtime/releases/download/$runtime/runtime-$machine" "$runtime_sum" "$image/runtime"
cp "$desktop/packaging/icon.svg" "$stage/goworkerai.svg"
# The tool of Wails puts WebKit and its helper programs in the image, where
# WebKit finds them. Its version is the one of the library, in go.mod.
wails=$(go -C "$desktop" list -m -f '{{.Version}}' github.com/wailsapp/wails/v3)
(cd -- "$desktop" && go run "github.com/wailsapp/wails/v3/cmd/wails3@$wails" generate appimage \
	-binary "$stage/goworkerai-desktop" -icon "$stage/goworkerai.svg" \
	-desktopfile "$desktop/packaging/linux/goworkerai.desktop" \
	-builddir "$image" -outputdir "$stage") >"$stage/appimage.log" 2>&1 || {
	tail -n 40 "$stage/appimage.log" >&2
	die "gathering the libraries of the AppImage failed"
}
appdir=$image/goworkerai-desktop-$machine.AppDir
install -m 755 "$stage/goworker" "$appdir/usr/bin/goworker"
install -m 755 "$desktop/packaging/linux/AppRun" "$appdir/AppRun"
install -D -m 644 -t "$appdir/usr/share/doc/goworkerai" "$root/LICENCE" "$root/THIRD_PARTY_NOTICES.md"
# Every program in the image finds its libraries by itself, so AppRun does not
# need LD_LIBRARY_PATH, which would reach Git and everything else it starts.
find "$appdir/usr/lib" -mindepth 2 -type f \( -name '*.so*' -o -name 'WebKit*Process' \) | while read -r file; do
	patchelf --set-rpath "\$ORIGIN/$(realpath --relative-to="$(dirname "$file")" "$appdir/usr/lib")" "$file"
done
(cd -- "$image" && "./linuxdeploy-$machine.AppImage" --appimage-extract >/dev/null)
PATH="$image/squashfs-root/plugins/linuxdeploy-plugin-appimage/usr/bin:$PATH" ARCH=$machine VERSION=$version \
	"$image/squashfs-root/plugins/linuxdeploy-plugin-appimage/usr/bin/appimagetool" --no-appstream \
	--runtime-file "$image/runtime" "$appdir" "$stage/GoWorkerAI-linux-$arch.AppImage" >"$stage/pack.log" 2>&1 || {
	tail -n 40 "$stage/pack.log" >&2
	die "packing the AppImage failed"
}

for file in "GoWorkerAI-linux-$arch.deb" "GoWorkerAI-linux-$arch.AppImage"; do
	mv -- "$stage/$file" "$out/$file"
	echo "package-linux: wrote $out/$file"
done
