"""Single-host lifecycle for the immutable 0.1.0 images."""
import argparse
import base64
import fcntl
import getpass
import hashlib
import json
import os
from pathlib import Path
import platform
import re
import secrets
import shutil
import stat
import subprocess
import sys
import tempfile

ROOT = Path(__file__).resolve().parent
ENV = ROOT / ".env"
STATE = ROOT / "state"
ROUTES = STATE / "gateways.json"
TRUST = STATE / "trust.pem"
DOCKER = ["docker", "--host", "unix:///var/run/docker.sock"]
COMPOSE = DOCKER + ["compose", "-f", "compose.yaml", "--env-file", ".env"]
UP = ["up", "-d", "--wait", "--wait-timeout", "150", "--pull", "never"]


def check(condition, message):
    if not condition:
        raise SystemExit(message)


def run(cmd, *, data=None, out=subprocess.PIPE, step=None):
    result = subprocess.run(cmd, input=data, stdout=out, stderr=subprocess.PIPE)
    check(result.returncode == 0, step or ("Failed: " + " ".join(cmd[:8])))
    return result.stdout


def docker(*args, **kw):
    return run(DOCKER + list(args), **kw)


def dc(*args, **kw):
    return run(COMPOSE + list(args), **kw)


def read(path):
    values = {}
    for line in path.read_text().splitlines():
        if not line or line.startswith("#"):
            continue
        key, sep, value = line.partition("=")
        check(sep and key not in values, "Invalid or duplicate setting in " + path.name)
        values[key] = value.strip("'")
    return values


def private(path):
    info = path.lstat()
    check(stat.S_ISREG(info.st_mode) and info.st_uid == 0 and not info.st_mode & 0o077,
          f"Require root-owned private file (0600): {path.name}")


def domains(cfg):
    hosts = [cfg[k] for k in ("CONSOLE", "GATEWAY", "ZONE")]
    for host in hosts:
        check(len(host) <= 210 and "." in host and not host.split(".")[-1].isdigit()
              and all(re.fullmatch(r"[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?", s)
                      for s in host.split(".")), "Use lowercase DNS names without scheme or port")
    check(len(set(hosts)) == 3 and not any(h.endswith("." + hosts[2]) for h in hosts[:2]),
          "Console, Gateway and resource zone must be separate")


def acquire(images):
    for key in ("SERVER", "WEB", "PG"):
        image = images[key]
        docker("pull", "-q", image, step="Image pull failed: " + key)
        refs = json.loads(docker("image", "inspect", "--format", "{{json .RepoDigests}}", image))
        check(image in refs, "Digest mismatch: " + key)


def initialize(args, images):
    cfg = read(args.config)
    check(set(cfg) == {"CONSOLE", "GATEWAY", "ZONE"}, "Check settings against .env.example")
    domains(cfg)
    if args.password_file:
        private(args.password_file)
        password = args.password_file.read_bytes().removesuffix(b"\n")
    else:
        check(sys.stdin.isatty(), "Use --password-file for noninteractive setup")
        password = getpass.getpass("New admin password: ").encode()
        check(password == getpass.getpass("Confirm: ").encode(), "Passwords differ")
    check(12 <= len(password) <= 72 and not any(c in password for c in (b"\n", b"\r", b"\0")),
          "Use one line, 12 to 72 bytes")
    hashed = docker("run", "--rm", "-i", "--network", "none", "--entrypoint",
                    "/noderivo-hash", images["SERVER"], data=password, step="Password hashing failed")
    cfg.update(images, ADMIN_HASH=hashed.decode().strip(),
               MAIL_KEY=base64.b64encode(secrets.token_bytes(32)).decode(),
               **{k: secrets.token_hex(32) for k in ("DB_ROOT", "DB_APP", "GW_KEY")})
    routes = {"default": {"origin": "https://" + cfg["GATEWAY"], "access_zone": cfg["ZONE"],
                          "key": cfg["GW_KEY"], "official": False}}
    save(cfg, json.dumps(routes).encode(), args.ca.read_bytes())


def save(cfg, routes, trust):
    cfg["PROJECT"] = "nr" + secrets.token_hex(10)
    with tempfile.TemporaryDirectory(dir=ROOT) as tmp:
        path = Path(tmp) / "new"
        path.mkdir()
        (path / "gateways.json").write_bytes(routes)
        (path / "trust.pem").write_bytes(trust)
        for file in path.iterdir():
            file.chmod(0o400)
            os.chown(file, 65532, 65532)
        # Single quotes preserve bcrypt dollar signs through Compose interpolation.
        (path / "initial").write_text("".join(f"{k}='{v}'\n" for k, v in cfg.items()))
        path.rename(STATE)
    (STATE / "initial").rename(ENV)


def validate(cfg):
    private(ENV)
    domains(cfg)
    allowed = {"CONSOLE", "GATEWAY", "ZONE", "SERVER", "WEB", "PG", "BUNDLE", "PROJECT",
               "ADMIN_HASH", "DB_ROOT", "DB_APP", "GW_KEY", "MAIL_KEY"}
    check(set(cfg) == allowed, "Unexpected .env settings. Restore the original configuration")
    check(re.fullmatch("nr[0-9a-f]{20}", cfg["PROJECT"]), "Invalid project")
    check(STATE.lstat().st_mode & 0o777 == 0o700 and STATE.stat().st_uid == 0,
          "state must be root:0700")
    for file in (ROUTES, TRUST):
        info = file.lstat()
        check(info.st_uid == 65532 and stat.S_ISREG(info.st_mode) and info.st_mode & 0o777 == 0o400,
              "Expected owner 65532 and mode 0400 on " + file.name)
    try:
        route = json.loads(ROUTES.read_bytes())["default"]
    except (ValueError, KeyError, TypeError):
        sys.exit("Invalid state/gateways.json or missing default route")
    check(route["origin"] == "https://" + cfg["GATEWAY"] and route["access_zone"] == cfg["ZONE"]
          and route["key"] == cfg["GW_KEY"] and not route.get("official"),
          "Check default Gateway origin, zone, key and official flag")
    check(len(base64.b64decode(cfg["MAIL_KEY"], validate=True)) == 32, "Invalid mail key")
    check(cfg["DB_ROOT"] != cfg["DB_APP"] and all(re.fullmatch("[0-9a-f]{64}", cfg[k])
          for k in ("DB_ROOT", "DB_APP", "GW_KEY")), "Invalid or reused secrets")
    check(re.fullmatch(r"\$2[aby]\$12\$[./A-Za-z0-9]{53}", cfg["ADMIN_HASH"]), "Invalid bcrypt")
    images = read(ROOT / "images.env")
    check(all(cfg[k] == v for k, v in images.items()), "Incompatible image manifest")
    config = json.loads(dc("config", "--format", "json", step="Compose configuration invalid"))
    # Compose config may escape dollars for round-tripping the serialized model.
    rendered = config["services"]["server"]["environment"]["NODERIVO_ADMIN_PASSWORD_HASH"]
    check(rendered in (cfg["ADMIN_HASH"], cfg["ADMIN_HASH"].replace("$", "$$")),
          "Compose altered bcrypt value")


def volume(cfg, create=False):
    name = cfg["PROJECT"] + "_data"
    if create and name not in docker("volume", "ls", "-q").decode().splitlines():
        check(not (STATE / "ready").exists(), "Volume missing. Recover into a fresh directory")
        docker("volume", "create", "--label", "nr.owner=" + cfg["PROJECT"], name)
    label = docker("volume", "inspect", "-f", '{{index .Labels "nr.owner"}}', name)
    check(label.decode().strip() == cfg["PROJECT"], "Refusing unknown database volume")


def pg(*args, **kw):
    return dc("exec", "-T", "postgres", *args, **kw)


def sql(query):
    return pg("psql", "-XAt", "-U", "postgres", "-d", "noderivo", "-c", query,
              step="Database check failed").strip()


def start(cfg, dump=None):
    volume(cfg, True)
    dc(*UP, "postgres", step="PostgreSQL failed readiness")
    check(sql("select count(*) from pg_roles where rolname='noderivo_app' and not rolsuper "
              "and not rolbypassrls") == b"1", "Application role missing or unsafe")
    if sql("select count(*) from pg_tables where schemaname='public'") == b"0":
        check(not (STATE / "ready").exists(), "Existing database is empty")
        if dump:
            with dump.open("rb") as stream:
                restore = subprocess.run(COMPOSE + ["exec", "-T", "postgres", "pg_restore",
                    "-1", "-U", "postgres", "-d", "noderivo"], stdin=stream, capture_output=True)
                check(restore.returncode == 0, "Restore failed, keep this project stopped")
    else:
        check(not dump and sql("select version from schema_migrations") == b"v1/001_initial.sql",
              "Refusing unknown or non-empty restore database")
    dc(*UP, step="Readiness failed. Check 8088/8090, DB login, route mount and docker compose ps")
    cid = dc("ps", "-q", "server").decode().strip()
    actual = json.loads(docker("inspect", "--format", "{{json .Config.Env}}", cid))
    check("NODERIVO_ADMIN_PASSWORD_HASH=" + cfg["ADMIN_HASH"] in actual,
          "Incorrect bcrypt interpolation in running Controller")
    (STATE / "ready").touch()
    print("Ready", cfg["PROJECT"], "https://" + cfg["CONSOLE"])


def doctor(cfg):
    volume(cfg)
    for role, image in (("server", "SERVER"), ("web", "WEB"), ("gateway", "SERVER"), ("postgres", "PG")):
        cid = dc("ps", "-q", role).decode().strip()
        check(cid, role + " stopped")
        info = json.loads(docker("inspect", cid))[0]
        check(info["Config"]["Image"] == cfg[image] and info["State"].get("Health", {}).get(
              "Status", "healthy") == "healthy", role + " image/readiness mismatch")
        if role in ("server", "gateway"):
            target = cfg["GATEWAY" if role == "server" else "CONSOLE"]
            ip = next(line.split()[0] for line in Path(info["HostsPath"]).read_text().splitlines()
                      if target in line.split()[1:])
            path = "/api/v1/gateway/" + ("sessions" if role == "server" else "web/permit")
            code = docker("run", "--rm", "--network", "container:" + cid, "-i",
                          "-v", str(TRUST) + ":/trust.pem:ro", "--entrypoint", "curl", cfg["WEB"],
                          "--cacert", "/trust.pem", "--resolve", target + ":443:" + ip,
                          "--max-time", "10", "-so", "/dev/null", "-w", "%{http_code}",
                          "-H", "@-", "https://" + target + path,
                          data=("Authorization: Bearer " + cfg["GW_KEY"] + "\n").encode(),
                          step=role + " cannot reach " + target + " via host-gateway TLS")
            # Authenticated control endpoints require a WebSocket handshake.
            check(code in (b"400", b"426"), role + " peer rejected key or route")
    check(sql("select version from schema_migrations") == b"v1/001_initial.sql", "Unknown schema")
    for port, host in ((8088, cfg["CONSOLE"]), (8090, cfg["GATEWAY"])):
        run(["curl", "-fsS", "--max-time", "8", "-H", "Host: " + host,
             f"http://127.0.0.1:{port}/healthz"], step=f"Check port {port}")
    def https(host, path, *extra):
        return run(["curl", "--cacert", str(TRUST), "-sS", "--max-time", "60", *extra,
                    "https://" + host + path], step="Check DNS, certificate or proxy for " + host + path)
    https(cfg["GATEWAY"], "/healthz", "-f")
    status = https("probe." + cfg["ZONE"], "/", "-o", "/dev/null", "-w", "%{http_code}")
    check(status in (b"400", b"403", b"404"), "Unexpected wildcard proxy response")
    check(json.loads(https(cfg["CONSOLE"], "/api/v1/version", "-f"))["version"] == "0.1.0",
          "Unexpected Controller version")
    console = cfg["CONSOLE"]
    for path, keys in (("/downloads/agent-release.json", ["agent", "updater"]),
                       ("/cli-release.json", ["linux-amd64"])):
        manifest = json.loads(https(console, path, "-f"))
        check(manifest["version"] == "0.1.0", "Unexpected release " + path)
        for key in keys:
            item = manifest.get("artifacts", manifest)[key]
            check(item["url"].startswith("/downloads/noderivo-") and
                  hashlib.sha256(https(console, item["url"], "-f")).hexdigest() == item["sha256"],
                  "Download mismatch: " + key)
    print("OK: permissions, images, schema, ports, both control endpoints, TLS and downloads")
    print("Verify SMTP delivery before enabling recovery or registration")


FILES = (".env", "gateways.json", "trust.pem", "images.env", "compose.yaml", "db.dump")


def checksum(path):
    h = hashlib.sha256()
    with path.open("rb") as stream:
        for block in iter(lambda: stream.read(1048576), b""):
            h.update(block)
    return h.hexdigest()


def backup(cfg):
    volume(cfg)
    folder = Path(tempfile.mkdtemp(prefix="backup-", dir=ROOT))
    for path in (ENV, ROUTES, TRUST, ROOT / "images.env", ROOT / "compose.yaml"):
        shutil.copyfile(path, folder / path.name)
    with (folder / "db.dump").open("wb") as stream:
        pg("pg_dump", "-Fc", "-U", "postgres", "noderivo", out=stream, step="Dump failed")
    with (folder / "db.dump").open("rb") as stream:
        result = subprocess.run(COMPOSE + ["exec", "-T", "postgres", "pg_restore", "-f", "/dev/null"],
                                stdin=stream, capture_output=True)
        check(result.returncode == 0, "Backup decode failed")
    (folder / "checksums.json").write_text(json.dumps({n: checksum(folder / n) for n in FILES}))
    verify(folder)
    print("Protected backup:", folder, flush=True)


def verify(folder):
    check(folder.stat().st_mode & 0o077 == 0, "Backup directory must be private")
    private(folder / "checksums.json")
    sums = json.loads((folder / "checksums.json").read_bytes())
    for name in FILES:
        private(folder / name)
        check(checksum(folder / name) == sums[name], "Damaged backup: " + name)
    for name in ("images.env", "compose.yaml"):
        check(checksum(ROOT / name) == sums[name], "Use the matching release package")


def main():
    parser = argparse.ArgumentParser()
    commands = parser.add_subparsers(dest="command", required=True)
    install = commands.add_parser("install", description="Initialize or resume without changing credentials")
    install.add_argument("--config", type=Path, default=Path("settings"))
    install.add_argument("--password-file", type=Path)
    install.add_argument("--ca", type=Path, default=Path("/etc/ssl/certs/ca-certificates.crt"))
    commands.add_parser("doctor")
    commands.add_parser("backup")
    commands.add_parser("restore").add_argument("backup", type=Path)
    commands.add_parser("upgrade", description="Back up, verify, then recreate the same pinned release")
    args = parser.parse_args()
    for key in ("config", "password_file", "ca", "backup"):
        if getattr(args, key, None):
            setattr(args, key, getattr(args, key).resolve())
    os.chdir(ROOT)
    os.umask(0o077)
    check(os.getuid() == 0 and platform.system() == "Linux" and platform.machine() == "x86_64"
          and sys.version_info >= (3, 10), "Requires root, Linux amd64, Python 3.10+")
    check(shutil.which("docker") and shutil.which("curl"), "Install Docker and curl")
    os.environ.clear()
    os.environ.update(PATH="/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", HOME="/root")
    lock = (ROOT / ".lock").open("a")
    fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
    version = docker("compose", "version", "--short", step="Install Docker Compose v2.24+")
    match = re.match(rb"v?(\d+)\.(\d+)", version)
    check(match and tuple(map(int, match.groups())) >= (2, 24), "Install Docker Compose v2.24+")
    docker("info", "--format", "{{.OSType}}", step="Start the local Docker daemon")
    check(ROOT.stat().st_uid == 0 and not ROOT.stat().st_mode & 0o022,
          "Use a root-owned package directory without group or world write access")
    images = read(ROOT / "images.env")
    if args.command == "restore":
        check(not ENV.exists() and not STATE.exists(), "Restore only in a new unpacked directory")
        b = args.backup
        verify(b)
        cfg = read(b / ".env")
        check(all(cfg[k] == images[k] for k in images), "Wrong backup release")
        acquire(cfg)
        save(cfg, (b / "gateways.json").read_bytes(), (b / "trust.pem").read_bytes())
        (STATE / "restoring").touch()
        validate(cfg)
        start(cfg, b / "db.dump")
        (STATE / "restoring").unlink()
        return
    check(not (STATE / "restoring").exists(), "Incomplete restore. Use another clean directory")
    if args.command == "install" and not ENV.exists():
        if (STATE / "initial").exists():
            (STATE / "initial").rename(ENV)
        else:
            check(not STATE.exists(), "Missing .env. Recover from backup")
            acquire(images)
            initialize(args, images)
    check(ENV.exists(), "Run install.sh first")
    cfg = read(ENV)
    validate(cfg)
    if args.command == "doctor":
        doctor(cfg)
    elif args.command == "backup":
        backup(cfg)
    elif args.command == "upgrade":
        doctor(cfg)
        backup(cfg)
        acquire(cfg)
        try:
            dc(*UP, "--force-recreate", "server", "gateway", "web", step="Recreation failed")
            doctor(cfg)
        except (SystemExit, OSError, ValueError, KeyError, StopIteration):
            print("Same-release recovery. Retaining the database and pinned images", file=sys.stderr)
            start(cfg)
            raise
    else:
        start(cfg)


if __name__ == "__main__":
    try:
        main()
    except (ValueError, KeyError, OSError, StopIteration, TypeError) as exc:
        sys.exit("Check configuration, permissions and Docker host mappings: " + type(exc).__name__)
