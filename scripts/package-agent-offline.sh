#!/bin/bash
# Run on macOS with a populated Go module cache. No installation or upload.
set -euo pipefail
cd "$(dirname "$0")/.."
export COPYFILE_DISABLE=1 GOWORK=off GOTOOLCHAIN=local CGO_ENABLED=0 GOPROXY=off
version=${NODERIVO_RELEASE_VERSION:-$(cat VERSION)}
[[ "$version" =~ ^[0-9]+[.][0-9]+[.][0-9]+([+-][a-zA-Z0-9._-]+)?$ ]] || exit 2
# Keep the unsigned local installer out of public archive checksums.
archives_only=false
if [[ ${1:-} == --archives-only ]]; then
  archives_only=true
  shift
  [[ "$version" == "$(cat VERSION)" && "$version" =~ ^[0-9]+[.][0-9]+[.][0-9]+$ ]] || {
    echo "Archive version must match the numeric VERSION file." >&2
    exit 2
  }
fi
[[ $# -le 1 ]] || exit 2
out=${1:-dist/agent-offline-$version}
mkdir -p "$out"
out=$(cd "$out" && pwd)
stage=$(mktemp -d "${TMPDIR:-/tmp}/noderivo-pack.XXXXXXXX")
trap 'rm -r "$stage"' EXIT
for platform in darwin linux; do
  for arch in amd64 arm64; do
    GOOS=$platform GOARCH=$arch go build -buildvcs=false -mod=readonly -trimpath \
      -ldflags="-s -w -X main.version=$version" -o "$stage/$platform-$arch" ./agent/cmd/noderivo-agent
  done
done
lipo -create "$stage/darwin-amd64" "$stage/darwin-arm64" -output "$stage/darwin"
codesign --force --sign - "$stage/darwin"
codesign --verify --all-architectures "$stage/darwin"
for target in darwin linux-amd64 linux-arm64; do
  name="noderivo-agent-$version-$target"
  dir="$stage/$name"
  mkdir "$dir"
  install -m 0755 "$stage/$target" "$dir/noderivo-agent"
  install -m 0755 agent/packaging/connect.sh "$dir/connect.sh"
  (cd "$dir" && shasum -a 256 connect.sh noderivo-agent > SHA256SUMS)
  tar -C "$stage" -czf "$stage/$name.tar.gz" "$name"
  if [[ "$target" == darwin && $archives_only == false ]]; then
    pkgbuild --root "$dir" --install-location /usr/local/libexec/noderivo \
      --identifier com.noderivo.agent.foreground --version "${version%%[-+]*}" \
      --ownership recommended "$stage/$name.pkg"
  fi
done
shopt -s nullglob
(cd "$stage"; shasum -a 256 ./*.tar.gz ./*.pkg > SHA256SUMS)
for artifact in "$stage"/*.tar.gz "$stage"/*.pkg "$stage/SHA256SUMS"; do
  [ ! -e "$out/${artifact##*/}" ] || { echo "Use a fresh output directory." >&2; exit 1; }
done
cp "$stage"/*.pkg "$stage"/*.tar.gz "$stage/SHA256SUMS" "$out/"
(cd "$out" && shasum -a 256 -c SHA256SUMS)
