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
    script = SOURCE.read_text().replace('PATH="/usr/local/sbin:/usr/sbin:/sbin:$PATH"', 'PATH="$PATH"')
    for path in ("/usr/local/bin", "/usr/local/libexec", "/etc/systemd/system", "/etc/noderivo-agent.env", "/var/lib/noderivo-agent", "/run/systemd/system"):
        script = script.replace(path, str(root) + path)
    start = script.rindex('tty_state="$(stty -g')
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
    executable(fake / "curl", '''for arg do case "$arg" in *noderivo-agent-linux-*.sha256|*noderivo-agent-updater-linux-*.sha256) data="abc  artifact";; *) data=agent-binary;; esac; done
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
    env.update(HOME=str(root), TEST_ROOT=str(root), PATH=str(fake) + ":" + env["PATH"])
    return installer, fake, env


def run(installer, env):
    return subprocess.run(["sh", str(installer), "--server", "https://example.invalid"], env=env, text=True, capture_output=True)


with tempfile.TemporaryDirectory(prefix="noderivo-install-test-") as directory:
    root = pathlib.Path(directory)
    installer, fake, env = fixture(root)
    original = installer.read_text()
    installer.write_text(original.replace("systemctl groupadd", "systemctl missing_groupadd"))
    missing = run(installer, env)
    assert missing.returncode and "groupadd" in missing.stderr and not (root / "user").exists(), missing.stderr
    installer.write_text(original)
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


def test_user_install(system, arch):
    import hashlib
    import plistlib
    with tempfile.TemporaryDirectory(prefix="noderivo-user-") as directory:
        root = pathlib.Path(directory)
        installer, fake, env = fixture(root)
        (root / "run/systemd/system").rmdir()
        script = installer.read_text()
        start = script.index('tty_state="$(stty -g')
        end = script.index('[ "${#agent_token}"', start)
        script = script[:start] + f'agent_token="{TOKEN}"\n  ' + script[end:]
        # Never use a real launchd domain or depend on the build host's CPU.
        script = script.replace("/usr/bin/codesign", "fake-codesign")
        script = script.replace('"$stage/agent" --version', 'echo noderivo-agent test')
        executable(fake / "fake-codesign", """case "$1" in
  -d) echo "agent: code object is not signed at all" >&2; [ "$CPU" = arm64 ];;
  --sign) touch "$HOME/signed";;
  --verify) [ -z "$FAIL_VERIFY" ];;
esac
""")
        env["CPU"] = arch
        script = script.replace("/usr/sbin/sysctl", "false").replace("launchctl ", "fake-launchctl ")
        installer.write_text(script)
        env.update(FAKE_NONROOT="1", HASH=hashlib.sha256(b"agent").hexdigest())
        executable(fake / "uname", f'if [ "$1" = -s ]; then echo {system}; else echo {arch}; fi\n')
        executable(fake / "curl", """for arg do
  case "$arg" in
    */downloads/*.sha256) data=$HASH;;
    */downloads/*) echo "$arg" >> "$HOME/downloads"; data=agent;;
  esac
done
printf %s "$data" > "$arg"
""")
        executable(fake / "sha256sum", 'echo "$HASH"\n')
        executable(fake / "fake-launchctl", """case "$1" in
  print) case "$2" in */com.noderivo.agent) test -e "$HOME/loaded";; *) exit 0;; esac;;
  bootout) rm "$HOME/loaded";;
  bootstrap) if [ -e "$HOME/fail" ]; then rm "$HOME/fail"; exit 1; fi; touch "$HOME/loaded";;
esac
""")
        if not pathlib.Path("/usr/bin/shasum").exists():
            installer.write_text(script.replace("/usr/bin/shasum", "sha256sum"))
        executable(fake / "plutil", 'exit 0\n')
        result = run(installer, env)
        assert result.returncode == 0 and TOKEN not in result.stdout + result.stderr, result.stderr
        base = root / ".noderivo-agent"
        assert (base / "token").stat().st_mode & 0o777 == 0o600
        assert (base / "run").stat().st_mode & 0o777 == 0o700
        cpu = "amd64" if arch == "x86_64" else "arm64"
        assert (root / "downloads").read_text().strip().endswith(f"/noderivo-agent-{system.lower()}-{cpu}")
        if system == "Darwin":
            plist = root / "Library/LaunchAgents/com.noderivo.agent.plist"
            job = plistlib.loads(plist.read_bytes())
            assert job["Label"] == "com.noderivo.agent" and TOKEN not in plist.read_text()
            (base / "token").write_text("previous")
            assert (root / "signed").exists() == (arch == "x86_64")
            assert run(installer, dict(env, FAIL_VERIFY="yes")).returncode
            assert (base / "token").read_text() == "previous"
            (root / "fail").touch()
            assert run(installer, env).returncode and (root / "loaded").exists()
            assert (base / "token").read_text() == "previous"
        failed = run(installer, dict(env, HASH=""))
        assert failed.returncode and "checksum mismatch" in failed.stderr
        assert not list(base.glob("stage.*"))
        print("PASS: user installation", system, arch)


for system in ("Darwin", "Linux"):
    for cpu in ("x86_64", "arm64"):
        test_user_install(system, cpu)

with tempfile.TemporaryDirectory(prefix="noderivo-systemd-arm64-") as directory:
    root = pathlib.Path(directory)
    installer, fake, env = fixture(root)
    executable(fake / "uname", 'if [ "$1" = -s ]; then echo Linux; else echo aarch64; fi\n')
    curl = fake / "curl"
    curl.write_text(curl.read_text().replace("for arg do", 'echo "$@" >> "$TEST_ROOT/requests"\nfor arg do'))
    result = run(installer, env)
    assert result.returncode == 0 and (root / "active-agent").exists(), result.stderr
    requests = (root / "requests").read_text()
    assert "amd64" not in requests
    for prefix in ("noderivo-agent", "noderivo-agent-updater"):
        assert f"/downloads/{prefix}-linux-arm64.sha256" in requests
    print("PASS: systemd arm64 Agent and updater selection")
