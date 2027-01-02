#!/bin/sh
# Builds GoWorkerAI.app, with the goworker CLI inside, and checks it. With DMG=1
# it also writes GoWorkerAI-mac.dmg, which a person opens to install the app.
#
# usage: desktop/package-macos.sh [output-dir]    (default: dist/macos)
#
# Optional environment:
#   DMG                       1 to write the disk image
#   ARCHS                     what it runs on: arm64, amd64 or "arm64 amd64";
#                             default: this machine
#   VERSION                   N, N.N, or N.N.N; default: the latest v* tag, or 0.0.0
#   CODESIGN_IDENTITY         signing identity; default: - (ad-hoc)
#   MACOSX_DEPLOYMENT_TARGET  oldest macOS supported; default: 13.0
set -eu

die() {
	echo "package-macos: $*" >&2
	exit 1
}

[ "$#" -le 1 ] || die "usage: package-macos.sh [output-dir]"
[ "$(uname -s)" = Darwin ] || die "this script runs on macOS only"
for tool in go git codesign plutil lipo otool sips iconutil hdiutil; do
	command -v "$tool" >/dev/null 2>&1 || die "$tool not found; install Go and the Xcode Command Line Tools"
done

desktop=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
root=$(dirname -- "$desktop")
identifier=io.github.nnull13.goworkerai

version=${VERSION:-}
if [ -z "$version" ]; then
	tag=$(git -C "$root" describe --tags --match 'v[0-9]*' --abbrev=0 2>/dev/null || true)
	version=${tag#v}
	version=${version%%-*}
	version=${version:-0.0.0}
fi
printf '%s\n' "$version" | grep -Eqx '[0-9]+(\.[0-9]+){0,2}' || die "VERSION must be N, N.N, or N.N.N, got '$version'"
build=$(git -C "$root" rev-list --count HEAD 2>/dev/null || echo 1)

target=${MACOSX_DEPLOYMENT_TARGET:-13.0}
printf '%s\n' "$target" | grep -Eqx '[0-9]+\.[0-9]+' || die "MACOSX_DEPLOYMENT_TARGET must be N.N, got '$target'"
export MACOSX_DEPLOYMENT_TARGET="$target"
export CGO_CFLAGS="${CGO_CFLAGS:--O2 -g} -mmacosx-version-min=$target"
export CGO_LDFLAGS="${CGO_LDFLAGS:--O2 -g} -mmacosx-version-min=$target"
export GOOS=darwin
archs=${ARCHS:-$(go env GOARCH)}
machines=
for arch in $archs; do
	case $arch in
	arm64) machines="$machines arm64" ;;
	amd64) machines="$machines x86_64" ;;
	*) die "unsupported architecture '$arch'" ;;
	esac
done
[ -n "$machines" ] || die "ARCHS names no architecture"

out=${1:-$root/dist/macos}
mkdir -p -- "$out" || die "cannot create output directory '$out'"
out=$(CDPATH='' cd -- "$out" && pwd)
app=$out/GoWorkerAI.app
# Only a bundle this script wrote may be replaced.
if [ -e "$app" ]; then
	found=$(plutil -extract CFBundleIdentifier raw "$app/Contents/Info.plist" 2>/dev/null || true)
	[ "$found" = "$identifier" ] || die "'$app' exists and is not a GoWorkerAI bundle; remove it first"
fi

stage=$(mktemp -d "$out/.stage.XXXXXX")
trap 'rm -rf -- "$stage"' EXIT
trap 'exit 1' HUP INT TERM
bundle=$stage/GoWorkerAI.app
macos=$bundle/Contents/MacOS
resources=$bundle/Contents/Resources
mkdir -p "$macos" "$resources"

for arch in $archs; do
	echo "package-macos: building $version ($build) for darwin/$arch"
	GOARCH=$arch CGO_ENABLED=1 go -C "$desktop" build -tags production -trimpath -ldflags '-s -w' -o "$stage/$arch/goworkerai-desktop" .
	# The app starts the daemon from the goworker next to its own executable.
	GOARCH=$arch CGO_ENABLED=0 go -C "$root" build -trimpath -ldflags '-s -w' -o "$stage/$arch/goworker" ./cmd/goworker
done
for binary in goworkerai-desktop goworker; do
	set --
	for arch in $archs; do set -- "$@" "$stage/$arch/$binary"; done
	lipo -create "$@" -output "$macos/$binary"
done

iconset=$stage/icon.iconset
mkdir "$iconset"
for size in 16 32 128 256 512; do
	sips -z $size $size "$desktop/packaging/icon.png" --out "$iconset/icon_${size}x$size.png" >/dev/null
	sips -z $((size * 2)) $((size * 2)) "$desktop/packaging/icon.png" --out "$iconset/icon_${size}x$size@2x.png" >/dev/null
done
iconutil --convert icns --output "$resources/icon.icns" "$iconset" || die "making the icon failed"
cp "$root/LICENCE" "$root/THIRD_PARTY_NOTICES.md" "$resources/"

cat >"$bundle/Contents/Info.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>CFBundleDevelopmentRegion</key><string>en</string>
  <key>CFBundleExecutable</key><string>goworkerai-desktop</string>
  <key>CFBundleIconFile</key><string>icon</string>
  <key>CFBundleIdentifier</key><string>$identifier</string>
  <key>CFBundleInfoDictionaryVersion</key><string>6.0</string>
  <key>CFBundleName</key><string>GoWorkerAI</string>
  <key>CFBundlePackageType</key><string>APPL</string>
  <key>CFBundleShortVersionString</key><string>$version</string>
  <key>CFBundleVersion</key><string>$build</string>
  <key>LSMinimumSystemVersion</key><string>$target</string>
  <key>NSHighResolutionCapable</key><true/>
</dict></plist>
PLIST

sign=${CODESIGN_IDENTITY:--}
# Nested code is signed before the bundle that seals it.
codesign --force --sign "$sign" "$macos/goworker" || die "signing goworker failed"
codesign --force --sign "$sign" "$bundle" || die "signing the bundle failed"

plutil -lint -s "$bundle/Contents/Info.plist" || die "invalid Info.plist"
codesign --verify --deep --strict "$bundle" || die "the signature does not verify"
for binary in "$macos/goworkerai-desktop" "$macos/goworker"; do
	for machine in $machines; do
		lipo "$binary" -verify_arch "$machine" || die "$binary does not run on $machine"
	done
done
minos=$(otool -l "$macos/goworkerai-desktop" | awk '$1 == "minos" { print $2; exit }')
[ "$minos" = "$target" ] || die "the app requires macOS $minos, Info.plist says $target"
got=$(plutil -extract CFBundleShortVersionString raw "$bundle/Contents/Info.plist")
[ "$got" = "$version" ] || die "Info.plist version is '$got', want '$version'"

rm -rf -- "$app"
mv -- "$bundle" "$app"
echo "package-macos: wrote $app"

[ "${DMG:-}" = 1 ] || exit 0
# The window of the disk image shows the app next to where it goes.
mkdir "$stage/dmg"
cp -R "$app" "$stage/dmg/"
ln -s /Applications "$stage/dmg/Applications"
# hdiutil fails now and then while the system indexes the new disk.
tries=0
until hdiutil create -quiet -volname GoWorkerAI -srcfolder "$stage/dmg" -format UDZO -ov "$stage/GoWorkerAI-mac.dmg"; do
	tries=$((tries + 1))
	[ "$tries" -lt 5 ] || die "writing the disk image failed"
	sleep 5
done
hdiutil verify -quiet "$stage/GoWorkerAI-mac.dmg" || die "the disk image is damaged"
mv -f -- "$stage/GoWorkerAI-mac.dmg" "$out/GoWorkerAI-mac.dmg"
echo "package-macos: wrote $out/GoWorkerAI-mac.dmg"
