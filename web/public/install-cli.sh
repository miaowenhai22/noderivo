#!/bin/sh
set -eu

base_url="${1:-}"
if [ -z "$base_url" ]; then
  echo "usage: install-cli.sh <noderivo-url>" >&2
  exit 1
fi
case "$base_url" in
  https://*|http://localhost:*|http://127.0.0.1:*) ;;
  *) echo "Noderivo URL must use HTTPS." >&2; exit 1 ;;
esac

case "$(uname -s)" in
  Darwin) platform="darwin" ;;
  Linux) platform="linux" ;;
  *) echo "Noderivo CLI online install supports macOS and Linux only." >&2; exit 1 ;;
esac

case "$(uname -m)" in
  arm64) architecture="arm64" ;;
  x86_64|amd64) architecture="amd64" ;;
  *) echo "Unsupported architecture: $(uname -m)" >&2; exit 1 ;;
esac

artifact="noderivo-${platform}-${architecture}"
install_dir="${NODERIVO_INSTALL_DIR:-/usr/local/bin}"
config_dir="${NODERIVO_CONFIG_DIR:-/usr/local/etc/noderivo}"
temporary_dir="$(mktemp -d "${TMPDIR:-/tmp}/noderivo-cli.XXXXXX")"
trap 'rm -rf "$temporary_dir"' EXIT HUP INT TERM

curl -fsSLo "$temporary_dir/$artifact" "$base_url/downloads/$artifact"
curl -fsSLo "$temporary_dir/$artifact.sha256" "$base_url/downloads/$artifact.sha256"
(cd "$temporary_dir" && shasum -a 256 -c "$artifact.sha256")

mkdir -p "$install_dir"
install -m 0755 "$temporary_dir/$artifact" "$install_dir/noderivo"
mkdir -p "$config_dir"
printf '%s\n' "$base_url" > "$config_dir/server"
chmod 0644 "$config_dir/server"

echo "Noderivo CLI installed to $install_dir/noderivo"
NODERIVO_SKIP_UPDATE_CHECK=1 "$install_dir/noderivo" version
echo "Future standalone upgrades: noderivo update"
