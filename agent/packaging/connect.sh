#!/bin/sh
# Foreground enrollment from the offline bundle. No service registration.
set -eu
umask 077
unset NODERIVO_NODE_TOKEN
dir=$(CDPATH='' cd -P "$(dirname "$0")" && pwd)
case "${1:-}" in
  --version) exec "$dir/noderivo-agent" --version ;;
  --server) [ "$#" -eq 2 ] || exit 2 ;;
  *) echo 'Usage: connect.sh --server https://console.example.org' >&2; exit 2 ;;
esac
server=${2%/}
case "$server" in
  https://*) ;;
  http://127.0.0.1:*|http://localhost:*) ;;
  *) echo 'Use HTTPS or the local test controller.' >&2; exit 2 ;;
esac
authority=${server#*://}
case "$authority" in
  ''|*[!a-zA-Z0-9.:_-]*) echo 'Expected a controller origin.' >&2; exit 2 ;;
esac
case "${HOME:-}" in /*) ;; *) exit 2 ;; esac
state="$HOME/.noderivo-agent/foreground"
mkdir -p "$state"
chmod 700 "$state"
if [ -t 0 ]; then
  mode=$(stty -g)
  trap 'stty "$mode"' EXIT
  trap 'exit 1' INT HUP TERM
  printf 'Node token: ' >&2
  stty -echo
  IFS= read -r token
  stty "$mode"
  trap - EXIT INT HUP TERM
  printf '\n' >&2
else
  IFS= read -r token
fi
[ "${#token}" -ge 32 ] || { echo 'Invalid token.' >&2; exit 2; }
export NODERIVO_NODE_TOKEN="$token"
unset token
exec "$dir/noderivo-agent" --server "$server" --state-dir "$state"
