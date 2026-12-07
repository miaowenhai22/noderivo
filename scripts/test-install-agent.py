#!/usr/bin/env python3
"""Isolated installer regression test; all system paths and commands are redirected."""
import os
import pathlib
import subprocess
import tempfile

SOURCE = pathlib.Path(__file__).resolve().parents[1] / "web/public/install-agent.sh"
TOKEN = "test-token-000000000000000000000000"


def executable(path, body):
    path.write_text("#!/bin/sh\n" + body)
    path.chmod(0o755)


def fixture(root):
    fake = root / "fakebin"
    fake.mkdir()
    for name in ("usr/local/bin", "usr/local/libexec", "etc/systemd/system", "var/lib/noderivo-agent", "run/systemd/system"):
        (root / name).mkdir(parents=True)
    script = SOURCE.read_text()
    for path in ("/usr/local/bin", "/usr/local/libexec", "/etc/systemd/system", "/etc/noderivo-agent.env", "/var/lib/noderivo-agent", "/run/systemd/system"):
        script = script.replace(path, str(root) + path)
    start = script.index("printf 'Paste the Agent Token")
    end = script.index('temporary_directory="$(mktemp -d)"', start)
    script = script[:start] + f'agent_token="{TOKEN}"\n\n' + script[end:]
    installer = root / "install.sh"
    installer.write_text(script)
    executable(fake / "id", 'if [ "$1" = -u ]; then if [ "${FAKE_NONROOT:-}" = 1 ]; then echo 1000; else echo 0; fi; elif [ -f "$TEST_ROOT/user" ]; then exit 0; else exit 1; fi\n')
    executable(fake / "sudo", """if [ -f "$TEST_ROOT/deny-sudo" ]; then exit 1; fi
if [ "$1" = -v ]; then exit 0; fi
FAKE_NONROOT=0 "$@"
""")
    executable(fake / "uname", 'if [ "$1" = -s ]; then echo Linux; else echo x86_64; fi\n')
    executable(fake / "curl", '''for arg do case "$arg" in *noderivo-agent-linux-amd64.sha256|*noderivo-agent-updater-linux-amd64.sha256) data="abc  artifact";; *) data=agent-binary;; esac; done
while [ "$#" -gt 0 ]; do if [ "$1" = -o ]; then shift; output=$1; fi; shift; done
printf '%s\\n' "$data" > "$output"
''')
    executable(fake / "sha256sum", 'echo "abc  $1"\n')
    executable(fake / "getent", '''[ "$1" = group ] || exit 1
[ -f "$TEST_ROOT/group-$2" ]
''')
    executable(fake / "groupadd", 'touch "$TEST_ROOT/group-${3:-$2}"\n')
    executable(fake / "useradd", 'touch "$TEST_ROOT/user"\n')
    executable(fake / "usermod", 'exit 0\n')
    executable(fake / "install", '''while [ "$#" -gt 0 ]; do
  case "$1" in -d) directory=yes;; -o|-g|-m) shift;; *) if [ -z "${source:-}" ]; then source=$1; else target=$1; fi;; esac
  shift
done
if [ "${directory:-}" = yes ]; then mkdir -p "$source" "${target:-$source}"; else cp "$source" "$target"; fi
''')
    executable(fake / "systemctl", '''case "$1" in
  --version|daemon-reload) exit 0;;
  is-active|is-enabled)
    action=$1; shift; [ "$1" = --quiet ] && shift
    case "$action:$1" in
      is-active:noderivo-agent.service) [ -f "$TEST_ROOT/active-agent" ];;
      is-active:noderivo-agent-upgrade.path) [ -f "$TEST_ROOT/active-upgrade" ];;
      is-active:noderivo-agent-netns.socket) [ -f "$TEST_ROOT/active-netns" ];;
      is-enabled:noderivo-agent.service) [ -f "$TEST_ROOT/enabled-agent" ];;
      is-enabled:noderivo-agent-upgrade.path) [ -f "$TEST_ROOT/enabled-upgrade" ];;
      is-enabled:noderivo-agent-netns.socket) [ -f "$TEST_ROOT/enabled-netns" ];;
      *) exit 1;;
    esac;;
  enable)
    [ "$2" = --now ] && shift
    case "$2" in noderivo-agent.service) touch "$TEST_ROOT/enabled-agent";; noderivo-agent-upgrade.path) touch "$TEST_ROOT/enabled-upgrade" "$TEST_ROOT/active-upgrade";; noderivo-agent-netns.socket) [ ! -f "$TEST_ROOT/fail-netns-start" ] || exit 1; touch "$TEST_ROOT/enabled-netns" "$TEST_ROOT/active-netns";; esac;;
  disable)
    case "$2" in noderivo-agent.service) rm -f "$TEST_ROOT/enabled-agent";; noderivo-agent-upgrade.path) rm -f "$TEST_ROOT/enabled-upgrade";; noderivo-agent-netns.socket) rm -f "$TEST_ROOT/enabled-netns";; esac;;
  stop) rm -f "$TEST_ROOT/active-agent" "$TEST_ROOT/active-upgrade" "$TEST_ROOT/active-netns";;
  start)
    case "$2" in noderivo-agent.service) touch "$TEST_ROOT/active-agent";; noderivo-agent-upgrade.path) touch "$TEST_ROOT/active-upgrade";; noderivo-agent-netns.socket) touch "$TEST_ROOT/active-netns";; esac;;
  restart)
    [ ! -f "$TEST_ROOT/fail-restart" ] || exit 1
    touch "$TEST_ROOT/active-agent";;
esac
''')
    env = os.environ.copy()
    env.update(TEST_ROOT=str(root), PATH=str(fake) + ":" + env["PATH"])
    return installer, fake, env


def run(installer, env):
    return subprocess.run(["sh", str(installer), "--server", "https://example.invalid"], env=env, text=True, capture_output=True)


with tempfile.TemporaryDirectory(prefix="noderivo-install-test-") as directory:
    root = pathlib.Path(directory)
    installer, fake, env = fixture(root)
    (fake / "groupadd").rename(fake / "groupadd.hidden")
    missing = run(installer, env)
    assert missing.returncode and "groupadd" in missing.stderr and not (root / "user").exists(), missing.stderr
    (fake / "groupadd.hidden").rename(fake / "groupadd")
    first = run(installer, env)
    assert first.returncode == 0 and (root / "active-agent").exists() and (root / "active-netns").exists(), first.stderr
    configuration = root / "etc/noderivo-agent.env"
    assert "NODERIVO_AGENT_NETNS_SOCKET=/run/noderivo-agent-netns.sock\n" in configuration.read_text()
    second = run(installer, env)
    assert second.returncode == 0 and configuration.read_text().count("NODERIVO_AGENT_NETNS_SOCKET=") == 1, second.stderr
    before = configuration.read_bytes()
    (root / "fail-restart").touch()
    failure = run(installer, env)
    assert failure.returncode and configuration.read_bytes() == before and (root / "active-agent").exists() and (root / "active-netns").exists(), failure.stderr
    assert TOKEN not in first.stdout + first.stderr + failure.stdout + failure.stderr
    print("PASS: missing dependency, default NetNS, repeated install, failed restart rollback, no Token in output")

with tempfile.TemporaryDirectory(prefix="noderivo-install-fresh-failure-") as directory:
    root = pathlib.Path(directory)
    installer, fake, env = fixture(root)
    (root / "fail-restart").touch()
    failure = run(installer, env)
    assert failure.returncode and not (root / "etc/noderivo-agent.env").exists(), failure.stderr
    assert not (root / "etc/systemd/system/noderivo-agent.service").exists()
    assert not (root / "enabled-agent").exists() and not (root / "active-agent").exists()
    assert not (root / "enabled-netns").exists() and not (root / "active-netns").exists()
    print("PASS: first-install failure removes incomplete service and configuration")

with tempfile.TemporaryDirectory(prefix="noderivo-install-existing-") as directory:
    root = pathlib.Path(directory)
    installer, fake, env = fixture(root)
    configuration = root / "etc/noderivo-agent.env"
    configuration.write_text("NODERIVO_DOCKER_SOCKET=/var/run/docker.sock\nNODERIVO_NODE_TOKEN=old-token\n")
    (root / "active-agent").touch()
    (root / "enabled-agent").touch()
    (root / "fail-netns-start").touch()
    before = configuration.read_bytes()
    failure = run(installer, env)
    assert failure.returncode and configuration.read_bytes() == before, failure.stderr
    assert (root / "active-agent").exists() and not (root / "enabled-netns").exists() and not (root / "active-netns").exists(), failure.stderr
    (root / "fail-netns-start").unlink()
    success = run(installer, env)
    assert success.returncode == 0 and (root / "active-netns").exists(), success.stderr
    assert "NODERIVO_AGENT_NETNS_SOCKET=/run/noderivo-agent-netns.sock\n" in configuration.read_text()
    print("PASS: existing install adopts default NetNS; socket start failure restores prior state")

with tempfile.TemporaryDirectory(prefix="noderivo-install-sudo-") as directory:
    root = pathlib.Path(directory)
    installer, fake, env = fixture(root)
    env["FAKE_NONROOT"] = "1"
    (root / "deny-sudo").touch()
    denied = run(installer, env)
    assert denied.returncode and "sudo authorization failed" in denied.stderr and not (root / "user").exists(), denied.stderr
    (root / "deny-sudo").unlink()
    elevated = run(installer, env)
    assert elevated.returncode == 0 and (root / "active-agent").exists(), elevated.stderr
    print("PASS: ordinary user sudo denial and prompted elevation path")
