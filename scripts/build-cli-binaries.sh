#!/bin/sh
set -eu

root_dir=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
version=$(tr -d ' \r\n' < "$root_dir/VERSION")
git_commit=${NODERIVO_BUILD_GIT_COMMIT:-$(git -C "$root_dir" rev-parse HEAD)}
build_time=${NODERIVO_BUILD_TIME:-$(date -u +%Y-%m-%dT%H:%M:%SZ)}
output_dir="$root_dir/dist"
mkdir -p "$output_dir"

for target in "darwin arm64" "darwin amd64" "linux arm64" "linux amd64"; do
  set -- $target
  platform=$1
  architecture=$2
  artifact="$output_dir/noderivo-cli-${version}-${platform}-${architecture}"
  CGO_ENABLED=0 GOOS="$platform" GOARCH="$architecture" go build \
    -trimpath -ldflags="-s -w -X main.version=$version -X main.gitCommit=$git_commit -X main.buildTime=$build_time" \
    -o "$artifact" "$root_dir/cli/cmd/noderivo"
  shasum -a 256 "$artifact" > "$artifact.sha256"
done

manifest="$output_dir/cli-release-${version}.json"
darwin_amd64="$output_dir/noderivo-cli-${version}-darwin-amd64"
darwin_arm64="$output_dir/noderivo-cli-${version}-darwin-arm64"
linux_amd64="$output_dir/noderivo-cli-${version}-linux-amd64"
linux_arm64="$output_dir/noderivo-cli-${version}-linux-arm64"
darwin_amd64_hash=$(shasum -a 256 "$darwin_amd64" | awk '{print $1}')
darwin_arm64_hash=$(shasum -a 256 "$darwin_arm64" | awk '{print $1}')
linux_amd64_hash=$(shasum -a 256 "$linux_amd64" | awk '{print $1}')
linux_arm64_hash=$(shasum -a 256 "$linux_arm64" | awk '{print $1}')
darwin_amd64_size=$(wc -c < "$darwin_amd64" | tr -d ' ')
darwin_arm64_size=$(wc -c < "$darwin_arm64" | tr -d ' ')
linux_amd64_size=$(wc -c < "$linux_amd64" | tr -d ' ')
linux_arm64_size=$(wc -c < "$linux_arm64" | tr -d ' ')
printf '{"version":"%s","released_at":"%s","artifacts":{"darwin-amd64":{"url":"/downloads/noderivo-darwin-amd64","sha256":"%s","size":%s},"darwin-arm64":{"url":"/downloads/noderivo-darwin-arm64","sha256":"%s","size":%s},"linux-amd64":{"url":"/downloads/noderivo-linux-amd64","sha256":"%s","size":%s},"linux-arm64":{"url":"/downloads/noderivo-linux-arm64","sha256":"%s","size":%s}}}\n' \
  "$version" "$build_time" \
  "$darwin_amd64_hash" "$darwin_amd64_size" "$darwin_arm64_hash" "$darwin_arm64_size" \
  "$linux_amd64_hash" "$linux_amd64_size" "$linux_arm64_hash" "$linux_arm64_size" \
  > "$manifest"

echo "Built Noderivo CLI for macOS and Linux in $output_dir"
echo "CLI release manifest: $manifest"
