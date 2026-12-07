#!/bin/sh
set -eu

root_dir=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
version=$(tr -d ' \r\n' < "$root_dir/VERSION")
git_commit=${NODERIVO_BUILD_GIT_COMMIT:-$(git -C "$root_dir" rev-parse HEAD)}
build_time=${NODERIVO_BUILD_TIME:-$(date -u +%Y-%m-%dT%H:%M:%SZ)}
output_dir="$root_dir/dist"
mkdir -p "$output_dir"

for arch in arm64 amd64; do
  artifact="$output_dir/noderivo-cli-${version}-darwin-${arch}"
  CGO_ENABLED=0 GOOS=darwin GOARCH="$arch" go build \
    -trimpath -ldflags="-s -w -X main.version=$version -X main.gitCommit=$git_commit -X main.buildTime=$build_time" \
    -o "$artifact" "$root_dir/cli/cmd/noderivo"
  shasum -a 256 "$artifact" > "$artifact.sha256"
done

echo "Built macOS CLI $version for arm64 and amd64 in $output_dir"
