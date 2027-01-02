#!/usr/bin/env bash
# Checks what a release publishes, with the archives that GoReleaser left in DIR:
# one per platform, with the right checksum and the files a person needs, and
# that install.sh installs the one for this machine, which runs.
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
cd "${1:?usage: scripts/check-release.sh DIR}"
# GoReleaser publishes these from where they are.
cp "$root/scripts/install.sh" .
for file in "$root"/installers/GoWorkerAI-*; do
  [ ! -f "$file" ] || cp "$file" .
done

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
    GOWORKER_DOWNLOAD="file://$PWD" GOWORKER_BIN="$work/bin" sh install.sh
    git init -q "$work/project"
    "$work/bin/goworker" init --dir "$work/project" --template basic
  fi
done
# A file that is not the one published is refused, and the old one stays.
mkdir "$work/broken"
cp checksums.txt goworker_*.tar.gz "$work/broken"
for archive in "$work/broken"/*.tar.gz; do echo >>"$archive"; done
if GOWORKER_DOWNLOAD="file://$work/broken" GOWORKER_BIN="$work/bin" sh install.sh; then
  echo "install.sh took an archive with the wrong checksum" >&2
  exit 1
fi
"$work/bin/goworker" version
echo "The release is complete."
