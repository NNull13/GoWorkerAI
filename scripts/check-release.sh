#!/usr/bin/env bash
# Checks the archives that GoReleaser left in DIR: one per platform, with the
# right checksum and the files a person needs, and that the one for this
# machine runs.
set -euo pipefail

cd "${1:?usage: scripts/check-release.sh DIR}"

if command -v sha256sum >/dev/null; then
  sha256sum --check --strict checksums.txt
else
  shasum -a 256 --check --strict checksums.txt
fi

arch=$(uname -m)
case "$arch" in
  x86_64) arch=amd64 ;;
  aarch64) arch=arm64 ;;
esac
here="$(uname -s | tr '[:upper:]' '[:lower:]')_$arch"

work=$(mktemp -d)
trap 'rm -r "$work"' EXIT

for platform in darwin_amd64 darwin_arm64 linux_amd64 linux_arm64; do
  archives=(goworker_*_"$platform".tar.gz)
  archive=${archives[0]}
  if [ "${#archives[@]}" != 1 ] || [ ! -f "$archive" ]; then
    echo "want one archive for $platform, got: ${archives[*]}" >&2
    exit 1
  fi
  if ! grep -q " $archive\$" checksums.txt; then
    echo "$archive is not in checksums.txt" >&2
    exit 1
  fi
  mkdir "$work/$platform"
  tar -xzf "$archive" -C "$work/$platform"
  for file in goworker README.md LICENCE THIRD_PARTY_NOTICES.md CHANGELOG.md; do
    if [ ! -s "$work/$platform/$file" ]; then
      echo "$archive has no $file" >&2
      exit 1
    fi
  done
  if [ "$platform" = "$here" ]; then
    "$work/$platform/goworker" version
    git init -q "$work/project"
    "$work/$platform/goworker" init --dir "$work/project" --template basic
  fi
done
echo "The release archives are complete."
