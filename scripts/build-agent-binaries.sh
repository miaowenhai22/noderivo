#!/usr/bin/env bash
set -Eeuo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
VERSION="$(tr -d ' \r\n' < "$ROOT_DIR/VERSION")"
BUILD_ID="${NODERIVO_BUILD_ID:-$(git -C "$ROOT_DIR" rev-parse --short=12 HEAD)}"
RELEASE_VERSION="${NODERIVO_RELEASE_VERSION:-$VERSION+$BUILD_ID}"
OUTPUT_DIR="${1:-$ROOT_DIR/dist}"
DOCKER_CONTEXT="${DOCKER_CONTEXT:-$(docker context show)}"
GO_IMAGE="${NODERIVO_GO_IMAGE:-golang:1.25.14-alpine}"

mkdir -p "$OUTPUT_DIR"

for target in linux-amd64 linux-arm64 darwin-amd64 darwin-arm64; do
  platform=${target%-*}
  architecture=${target#*-}
  binary="$OUTPUT_DIR/noderivo-agent-$VERSION-$platform-$architecture"
  updater="$OUTPUT_DIR/noderivo-agent-updater-$VERSION-$platform-$architecture"
  docker --context "$DOCKER_CONTEXT" run --rm \
    --platform linux/amd64 \
    --volume "$ROOT_DIR:/src:ro" \
    --volume "$OUTPUT_DIR:/out" \
    --workdir /src \
    --env "RELEASE_VERSION=$RELEASE_VERSION" \
    --env "platform=$platform" \
    --env "GOARCH=$architecture" \
    --env "VERSION=$VERSION" \
    "$GO_IMAGE" sh -eu -c '
      CGO_ENABLED=0 GOOS="$platform" go build -buildvcs=false -trimpath \
        -ldflags "-s -w -X main.version=$RELEASE_VERSION" \
        -o "/out/noderivo-agent-$VERSION-$platform-$GOARCH" \
        ./agent/cmd/noderivo-agent
      [ "$platform" = linux ] || exit 0
      CGO_ENABLED=0 GOOS="$platform" go build -buildvcs=false -trimpath \
        -ldflags "-s -w -X main.version=$RELEASE_VERSION" \
        -o "/out/noderivo-agent-updater-$VERSION-$platform-$GOARCH" \
        ./agent/cmd/noderivo-agent-updater
    '
  chmod 0755 "$binary"

  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$binary" > "$binary.sha256"
  else
    shasum -a 256 "$binary" > "$binary.sha256"
  fi
  printf 'Created %s\n' "$binary"

  [ "$platform" = linux ] || continue
  chmod 0755 "$updater"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$updater" > "$updater.sha256"
  else
    shasum -a 256 "$updater" > "$updater.sha256"
  fi
  printf 'Created %s\n' "$updater"
done
