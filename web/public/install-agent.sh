#!/bin/sh
set -eu
PATH="/usr/local/sbin:/usr/sbin:/sbin:$PATH"
export PATH

server_url=""
tty_state=""
temporary_directory=""
transaction_started=""
previous_agent_active=""
previous_agent_enabled=""
previous_upgrade_active=""
previous_upgrade_enabled=""
previous_netns_active=""
previous_netns_enabled=""
managed_files="/usr/local/bin/noderivo-agent /usr/local/libexec/noderivo-agent-updater /etc/noderivo-agent.env /etc/systemd/system/noderivo-agent.service /etc/systemd/system/noderivo-agent-netns.socket /etc/systemd/system/noderivo-agent-netns@.service /etc/systemd/system/noderivo-agent-upgrade.path /etc/systemd/system/noderivo-agent-upgrade.service"

cleanup() {
  result=$?
  trap - EXIT HUP INT TERM
  if [ -n "$tty_state" ] && [ -r /dev/tty ]; then
    stty "$tty_state" </dev/tty 2>/dev/null || true
  fi
  if [ "$result" -ne 0 ] && [ -n "$transaction_started" ]; then
    echo "Installation failed; restoring previous Agent files and systemd state." >&2
    systemctl stop noderivo-agent.service noderivo-agent-upgrade.path noderivo-agent-netns.socket 2>/dev/null || true
    for target in $managed_files; do
      name=${target##*/}
      if [ -f "$temporary_directory/backup/$name" ]; then
        cp -p "$temporary_directory/backup/$name" "$target" || echo "Could not restore $target" >&2
      else
        rm -f "$target" || echo "Could not remove $target" >&2
      fi
    done
    systemctl daemon-reload || true
    if [ "$previous_agent_enabled" = yes ]; then
      systemctl enable noderivo-agent.service || true
    else
      systemctl disable noderivo-agent.service 2>/dev/null || true
    fi
    if [ "$previous_upgrade_enabled" = yes ]; then
      systemctl enable noderivo-agent-upgrade.path || true
    else
      systemctl disable noderivo-agent-upgrade.path 2>/dev/null || true
    fi
    if [ "$previous_netns_enabled" = yes ]; then
      systemctl enable noderivo-agent-netns.socket || true
    else
      systemctl disable noderivo-agent-netns.socket 2>/dev/null || true
    fi
    if [ "$previous_agent_active" = yes ]; then systemctl start noderivo-agent.service || true; fi
    if [ "$previous_upgrade_active" = yes ]; then systemctl start noderivo-agent-upgrade.path || true; fi
    if [ "$previous_netns_active" = yes ]; then systemctl start noderivo-agent-netns.socket || true; fi
    echo "Inspect: journalctl -u noderivo-agent -u noderivo-agent-upgrade.service -n 50 --no-pager" >&2
  fi
  if [ -n "$temporary_directory" ] && [ -d "$temporary_directory" ]; then
    rm -rf "$temporary_directory"
  fi
  exit "$result"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM

while [ "$#" -gt 0 ]; do
  case "$1" in
    --server)
      [ "$#" -ge 2 ] || { echo "--server requires a URL" >&2; exit 2; }
      server_url="${2%/}"
      shift 2
      ;;
    *)
      echo "Unknown argument: $1" >&2
      exit 2
      ;;
  esac
done

case "$server_url" in
  https://*) ;;
  *) echo "Noderivo server URL must use HTTPS." >&2; exit 1 ;;
esac

# Check the privilege path before prompting for the Token.
command -v id >/dev/null 2>&1 || { echo "Missing required command: id (Debian package: coreutils)." >&2; exit 1; }
if [ "$(id -u)" -ne 0 ]; then
  if ! command -v sudo >/dev/null 2>&1; then
    echo "Root privileges required. sudo is unavailable; switch to root with 'su -' and rerun the same command." >&2
    exit 1
  fi
  if [ ! -f "$0" ]; then
    echo "Save this installer to a file before running it, so sudo can reopen it." >&2
    exit 1
  fi
  echo "Administrator access is required; sudo may ask for your password. The Agent Token will be requested afterward."
  if ! sudo -v; then
    echo "sudo authorization failed. Use an account with sudo access, or switch to root with 'su -' and rerun." >&2
    exit 1
  fi
  exec sudo sh "$0" --server "$server_url"
fi
command -v uname >/dev/null 2>&1 || { echo "Missing required command: uname (Debian package: coreutils)." >&2; exit 1; }
case "$(uname -s):$(uname -m)" in
  Linux:x86_64|Linux:amd64) architecture="amd64" ;;
  *) echo "This release currently supports Linux amd64 only." >&2; exit 1 ;;
esac

missing=""
for required in curl cat systemctl groupadd useradd usermod id getent sha256sum awk grep mktemp install cp rm stty uname; do
  if ! command -v "$required" >/dev/null 2>&1; then missing="$missing $required"; fi
done
if [ -n "$missing" ]; then
  echo "Missing required commands:$missing" >&2
  if [ -r /etc/os-release ]; then
    . /etc/os-release
    case "${ID:-}" in
      debian|ubuntu) echo "On Debian/Ubuntu, install the missing packages as root: apt-get update && apt-get install passwd libc-bin coreutils mawk curl systemd" >&2 ;;
      *) echo "Install the packages providing these commands for this distribution, then retry." >&2 ;;
    esac
  fi
  exit 1
fi
systemctl --version >/dev/null 2>&1 || { echo "systemctl is unavailable." >&2; exit 1; }
[ -d /run/systemd/system ] || { echo "This host is not running systemd." >&2; exit 1; }
[ -r /dev/tty ] || { echo "An interactive terminal is required to read the Agent Token." >&2; exit 1; }

printf 'Paste the Agent Token from Noderivo: ' >/dev/tty
tty_state="$(stty -g </dev/tty)"
stty -echo </dev/tty
IFS= read -r agent_token </dev/tty
stty "$tty_state" </dev/tty
tty_state=""
printf '\n' >/dev/tty
[ "${#agent_token}" -ge 32 ] || { echo "The Agent Token is invalid." >&2; exit 1; }

temporary_directory="$(mktemp -d)"
binary_name="noderivo-agent-linux-$architecture"
updater_name="noderivo-agent-updater-linux-$architecture"
for artifact in "$binary_name" "$updater_name"; do
  curl -fsSL "$server_url/downloads/$artifact" -o "$temporary_directory/$artifact"
  curl -fsSL "$server_url/downloads/$artifact.sha256" -o "$temporary_directory/$artifact.sha256"
  expected_hash="$(awk 'NR == 1 { print $1 }' "$temporary_directory/$artifact.sha256")"
  actual_hash="$(sha256sum "$temporary_directory/$artifact" | awk '{ print $1 }')"
  [ -n "$expected_hash" ] && [ "$expected_hash" = "$actual_hash" ] || { echo "$artifact checksum verification failed." >&2; exit 1; }
done

# Prepare files before changing the installed service.
install -d -m 0700 "$temporary_directory/staged" "$temporary_directory/backup"
if [ -f /etc/noderivo-agent.env ]; then
  awk '!/^NODERIVO_SERVER_URL=/ && !/^NODERIVO_NODE_TOKEN=/' /etc/noderivo-agent.env > "$temporary_directory/staged/noderivo-agent.env"
else
  cat > "$temporary_directory/staged/noderivo-agent.env" <<'EOF'
NODERIVO_HEARTBEAT_INTERVAL=30s
NODERIVO_REPORT_INTERVAL=30s
NODERIVO_REQUEST_TIMEOUT=10s
NODERIVO_DOCKER_SOCKET=/var/run/docker.sock
NODERIVO_STATE_DIR=/var/lib/noderivo-agent
EOF
fi
if ! grep -q '^NODERIVO_AGENT_NETNS_SOCKET=' "$temporary_directory/staged/noderivo-agent.env"; then
  printf '%s\n' 'NODERIVO_AGENT_NETNS_SOCKET=/run/noderivo-agent-netns.sock' >> "$temporary_directory/staged/noderivo-agent.env"
fi
umask 077
{
  printf 'NODERIVO_SERVER_URL=%s\n' "$server_url"
  printf 'NODERIVO_NODE_TOKEN=%s\n' "$agent_token"
} >> "$temporary_directory/staged/noderivo-agent.env"
unset agent_token

if ! getent group noderivo-agent >/dev/null 2>&1; then
  groupadd --system noderivo-agent
fi
if ! id noderivo-agent >/dev/null 2>&1; then
  useradd --system --no-create-home --shell /sbin/nologin --gid noderivo-agent noderivo-agent
fi

# Docker may be installed after the Agent. Reserve the standard group now so
# the running service already has access when Docker creates its socket.
if ! getent group docker >/dev/null 2>&1; then
  groupadd --system docker
fi
usermod -aG docker noderivo-agent

install -d -o root -g root -m 0755 /usr/local/libexec
install -d -o noderivo-agent -g noderivo-agent -m 0750 /var/lib/noderivo-agent

cat > "$temporary_directory/staged/noderivo-agent.service" <<EOF
[Unit]
Description=Noderivo Agent
After=network-online.target docker.service
Wants=network-online.target

[Service]
Type=simple
User=noderivo-agent
Group=noderivo-agent
SupplementaryGroups=docker
EnvironmentFile=/etc/noderivo-agent.env
ExecStart=/usr/local/bin/noderivo-agent
Restart=always
RestartSec=5s
NoNewPrivileges=true
PrivateTmp=true
ProtectHome=true
ProtectSystem=strict
ProtectKernelTunables=true
ProtectKernelModules=true
ProtectControlGroups=true
RestrictSUIDSGID=true
LockPersonality=true
StateDirectory=noderivo-agent
StateDirectoryMode=0750

[Install]
WantedBy=multi-user.target
EOF

# Docker container connections use the local NetNS helper by default. It has
# no TCP listener and starts a short-lived worker only for a connection.
cat > "$temporary_directory/staged/noderivo-agent-netns.socket" <<'EOF'
[Unit]
Description=Noderivo local on-demand Docker NetNS dial socket

[Socket]
ListenStream=/run/noderivo-agent-netns.sock
SocketUser=noderivo-agent
SocketGroup=noderivo-agent
SocketMode=0600
Accept=yes
MaxConnections=32

[Install]
WantedBy=sockets.target
EOF

cat > "$temporary_directory/staged/noderivo-agent-netns@.service" <<'EOF'
[Unit]
Description=Noderivo one-shot Docker NetNS dial

[Service]
Type=exec
User=root
Group=root
ExecStart=/usr/local/bin/noderivo-agent netns-helper
StandardInput=socket
StandardOutput=journal
NoNewPrivileges=true
CapabilityBoundingSet=CAP_SYS_ADMIN CAP_SYS_PTRACE
PrivateTmp=true
ProtectHome=true
ProtectSystem=strict
ProtectKernelTunables=true
ProtectKernelModules=true
ProtectControlGroups=true
RestrictSUIDSGID=true
LockPersonality=true
RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6
TimeoutStartSec=10s
RuntimeMaxSec=12s
TasksMax=16
LimitNOFILE=64
EOF

cat > "$temporary_directory/staged/noderivo-agent-upgrade.path" <<'EOF'
[Unit]
Description=Watch for Noderivo Agent upgrade requests

[Path]
PathExists=/var/lib/noderivo-agent/upgrade-request.json
Unit=noderivo-agent-upgrade.service

[Install]
WantedBy=multi-user.target
EOF

cat > "$temporary_directory/staged/noderivo-agent-upgrade.service" <<'EOF'
[Unit]
Description=Install a verified Noderivo Agent upgrade
After=network-online.target
Wants=network-online.target

[Service]
Type=oneshot
User=root
Group=root
EnvironmentFile=/etc/noderivo-agent.env
ExecStart=/usr/local/libexec/noderivo-agent-updater
NoNewPrivileges=true
PrivateTmp=true
ProtectHome=true
ProtectSystem=strict
ProtectKernelTunables=true
ProtectKernelModules=true
ProtectControlGroups=true
RestrictSUIDSGID=true
LockPersonality=true
ReadWritePaths=/usr/local/bin /usr/local/libexec /var/lib/noderivo-agent
EOF

# Save the previous installation before replacing any live file.
for target in $managed_files; do
  if [ -e "$target" ]; then cp -p "$target" "$temporary_directory/backup/${target##*/}"; fi
done
if systemctl is-active --quiet noderivo-agent.service; then previous_agent_active=yes; fi
if systemctl is-enabled --quiet noderivo-agent.service; then previous_agent_enabled=yes; fi
if systemctl is-active --quiet noderivo-agent-upgrade.path; then previous_upgrade_active=yes; fi
if systemctl is-enabled --quiet noderivo-agent-upgrade.path; then previous_upgrade_enabled=yes; fi
if systemctl is-active --quiet noderivo-agent-netns.socket; then previous_netns_active=yes; fi
if systemctl is-enabled --quiet noderivo-agent-netns.socket; then previous_netns_enabled=yes; fi
transaction_started=yes
install -o root -g root -m 0755 "$temporary_directory/$binary_name" /usr/local/bin/noderivo-agent
install -o root -g root -m 0755 "$temporary_directory/$updater_name" /usr/local/libexec/noderivo-agent-updater
install -o root -g root -m 0600 "$temporary_directory/staged/noderivo-agent.env" /etc/noderivo-agent.env
for unit in noderivo-agent.service noderivo-agent-netns.socket noderivo-agent-netns@.service noderivo-agent-upgrade.path noderivo-agent-upgrade.service; do
  install -o root -g root -m 0644 "$temporary_directory/staged/$unit" "/etc/systemd/system/$unit"
done
systemctl daemon-reload
systemctl enable noderivo-agent.service
systemctl enable --now noderivo-agent-upgrade.path
systemctl enable --now noderivo-agent-netns.socket
systemctl is-active --quiet noderivo-agent-netns.socket
systemctl restart noderivo-agent.service
systemctl is-active --quiet noderivo-agent.service
transaction_started=""
echo "Noderivo Agent installed with managed upgrades and started. Return to the browser to confirm the connection."
