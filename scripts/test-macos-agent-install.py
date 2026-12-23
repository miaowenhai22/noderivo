#!/usr/bin/env python3
"""Exercise the online installer over loopback TLS, without touching launchd."""
import hashlib
import http.server
import os
import pathlib
import platform
import secrets
import ssl
import subprocess
import sys
import tempfile
import threading

ROOT = pathlib.Path(__file__).resolve().parents[1]


class Handler(http.server.SimpleHTTPRequestHandler):
    def log_message(self, *args):
        pass


def check(directory):
    web = directory / "web"
    downloads = web / "downloads"
    downloads.mkdir(parents=True)
    home = directory / "home"
    home.mkdir()
    arch = {"x86_64": "amd64", "arm64": "arm64"}[platform.machine()]
    binary = downloads / ("noderivo-agent-darwin-" + arch)
    subprocess.run(["go", "build", "-buildvcs=false", "-trimpath", "-mod=readonly",
                    "-ldflags=-s -w -X main.version=local", "-o", binary,
                    "./agent/cmd/noderivo-agent"], cwd=ROOT, check=True,
                   env=dict(os.environ, GOPROXY="off", GOWORK="off", GOOS="darwin",
                            GOARCH=arch, CGO_ENABLED="0", GOTOOLCHAIN="local"))
    digest = hashlib.sha256(binary.read_bytes()).hexdigest()
    binary.with_suffix(".sha256").write_text(f"{digest}  {binary.name}\n")
    key, cert = directory / "key", directory / "cert"
    subprocess.run(["openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes",
                    "-days", "1", "-subj", "/CN=localhost", "-addext",
                    "subjectAltName=IP:127.0.0.1", "-keyout", key, "-out", cert],
                   check=True, stderr=subprocess.DEVNULL)
    context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    context.load_cert_chain(cert, key)
    # Use an explicit shim so even an unusual PATH cannot start a real service.
    shim = directory / "qa-launchctl"
    shim.write_text("""#!/bin/sh
case "$1" in
  print) [ "$2" = "gui/$(id -u)" ];;
  bootstrap) /usr/bin/plutil -lint "$3" && touch "$HOME/bootstrap";;
  *) exit 1;;
esac
""")
    shim.chmod(0o700)
    source = (ROOT / "web/public/install-agent.sh").read_text()
    script = source.replace("launchctl ", "qa-launchctl ")
    assert " launchctl " not in script
    (web / "install-agent.sh").write_text(script)
    env = dict(HOME=str(home), PATH=str(directory) + ":/usr/bin:/bin:/usr/sbin:/sbin",
               CURL_CA_BUNDLE=str(cert), NO_PROXY="*", LC_ALL="C")
    with http.server.ThreadingHTTPServer(("127.0.0.1", 0),
            lambda *args: Handler(*args, directory=web)) as server:
        server.socket = context.wrap_socket(server.socket, server_side=True)
        origin = f"https://127.0.0.1:{server.server_port}"
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        try:
            subprocess.run(["curl", "--proto", "=https", "-fsSL", origin + "/install-agent.sh",
                            "-o", "install-agent.sh"], env=env, cwd=directory, check=True, timeout=10)
            driver = ROOT / "scripts/self-hosted-qa/agent.py"
            token = secrets.token_hex(32)
            subprocess.run([sys.executable, driver, origin],
                           env=env, input=token.encode(), cwd=directory, check=True, timeout=45)
        finally:
            server.shutdown()
            thread.join()
    base = home / ".noderivo-agent"
    assert (home / "bootstrap").exists()
    assert (base / "token").read_text().strip() == token
    assert (base / "server").read_text().strip() == origin
    assert not list(base.glob("stage.*"))
    subprocess.run(["codesign", "--verify", "--strict", base / "agent"], check=True)
    assert subprocess.check_output([base / "agent", "--version"], text=True).strip() == "noderivo-agent local"
    print("PASS", arch, "loopback HTTPS, checksum, signature, version, hidden input, plist (launchctl simulated)")


if __name__ == "__main__":
    if sys.platform != "darwin" or os.getuid() == 0:
        sys.exit("Run as a macOS login user.")
    with tempfile.TemporaryDirectory(prefix="noderivo-mac-install-") as tmp:
        check(pathlib.Path(tmp))
