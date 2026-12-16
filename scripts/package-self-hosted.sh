#!/bin/sh
set -eu
exec python3 - "$(dirname "$0")/.." "${1:-dist/self-hosted}" <<'PY'
import gzip
import hashlib
import io
from pathlib import Path
import sys
import tarfile

root, dest = (Path(s).resolve() for s in sys.argv[1:])
src = root / "deploy/self-hosted"
docs = root / "docs/public" if (root / "docs/public/LICENSE").exists() else root
names = """.env.example compose.yaml images.env manage.py proxy.conf install.sh
doctor.sh backup.sh restore.sh upgrade.sh""".split()
files = {name: src / name for name in names}
files.update({"init-controller-db.sh": root / "deploy/init-controller-db.sh",
              "LICENSE": docs / "LICENSE"})
for name, lang in [("README.md", "en"), ("README.zh-CN.md", "")]:
    files[name] = docs / lang / "docs/self-hosting.md"
dest.mkdir(parents=True, exist_ok=True)
version = dict(line.split("=", 1) for line in files["images.env"].read_text().splitlines())["BUNDLE"]
base = "noderivo-self-hosted-" + version
archive = dest / (base + ".tar.gz")
content = {}
for name, file in sorted(files.items()):
    if file.is_symlink() or (name.endswith(".sh") and not file.stat().st_mode & 0o111):
        raise SystemExit("Invalid file or missing execute bit: " + name)
    data = file.read_bytes()
    if name.startswith("README"):
        data = data.split(b"<!-- bundle:start -->")[1].split(b"<!-- bundle:end -->")[0].lstrip()
    if b"\r" in data or not data.endswith(b"\n") or b"/Users/" in data:
        raise SystemExit("Invalid line endings or path: " + name)
    content[name] = data
with archive.open("wb") as raw, gzip.GzipFile(filename="", fileobj=raw, mode="wb", mtime=0) as gz:
    with tarfile.open(fileobj=gz, mode="w") as tar:
        for name, data in content.items():
            info = tarfile.TarInfo(base + "/" + name)
            info.size = len(data)
            info.mode = 0o755 if name.endswith(".sh") else 0o644
            tar.addfile(info, io.BytesIO(data))
with tarfile.open(archive) as tar:
    for name, data in content.items():
        if tar.extractfile(base + "/" + name).read() != data:
            raise SystemExit("Archive validation failed: " + name)
line = hashlib.sha256(archive.read_bytes()).hexdigest() + "  " + archive.name
(dest / "SHA256SUMS").write_text(line + "\n")
print(line)
PY
