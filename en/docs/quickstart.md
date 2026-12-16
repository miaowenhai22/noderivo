# Start a local console

English | [简体中文](../../docs/quickstart.md)

Install Docker Compose v2.24+, Go 1.25, Python 3, Make, Bash and OpenSSL. Use a fresh source directory and a new database volume. Preserve any existing .env file. The local console lets you try sign-in, workspace navigation and the resource catalog. To connect real machines, also [deploy a Gateway](self-hosting.md).

## 1. Set the initial credentials

```sh
cp .env.example .env
chmod 600 .env
openssl rand -hex 32
openssl rand -hex 32
make SHELL=/bin/bash password-hash
```

Put the two random values in POSTGRES_PASSWORD and NODERIVO_DB_APP_PASSWORD respectively. The last command asks for an administrator password. In the environment file, put the resulting bcrypt hash in NODERIVO_ADMIN_PASSWORD_HASH and keep the single quotes around it. Save the original password for sign-in.

Set these values in the same file for loopback HTTP testing. Use HTTPS and Secure cookies in a real deployment.

```dotenv
NODERIVO_BIND_ADDRESS=127.0.0.1
NODERIVO_HTTP_PORT=8088
NODERIVO_CONSOLE_HOST=localhost
NODERIVO_CONSOLE_ORIGIN=https://localhost
NODERIVO_COOKIE_SECURE=false
NODERIVO_ACCESS_ZONE=r.example.net
```

## 2. Configure a default Gateway

The Controller reads a route file on startup. This command generates a random key in a private directory and prints its absolute path. Assign that path to NODERIVO_GATEWAYS_FILE. Docker must be able to mount it, and UID 65532 inside the container must be able to read the file.

```sh
python3 - <<'PY'
import json, os, secrets
from pathlib import Path
folder = Path.home() / ".config" / "noderivo-quickstart"
folder.mkdir(mode=0o700, parents=True, exist_ok=True)
os.chmod(folder, 0o700)
path = folder / "gateways.json"
with path.open("x") as f:
    json.dump({"default": {"origin": "https://gw.example.net", "access_zone": "r.example.net", "key": secrets.token_hex(32)}}, f)
path.chmod(0o644)
print(path)
PY
```

Keep this file and key when restarting the deployment. The sample uses reserved example domains.

## 3. Start and sign in

Keep the original secrets and route file on subsequent starts. This example exposes HTTP on loopback and provides an HTTPS origin for Controller validation. Use real DNS and trusted certificates for remote access. The build commands read VERSION explicitly to override older build defaults in the Compose template.

```sh
make compose-config
version=$(cat VERSION)
docker compose --env-file .env -f deploy/compose.yaml build \
  --build-arg RELEASE_VERSION="$version" --build-arg AGENT_RELEASE_VERSION="$version" server web
docker compose --env-file .env -f deploy/compose.yaml up -d --no-build --wait
docker compose --env-file .env -f deploy/compose.yaml ps
curl -fsS http://localhost:8088/healthz
```

After the health check returns {"status":"ok"}, open `http://localhost:8088` and sign in as admin with the password from step 1. An empty resource list is expected until the first Agent reports inventory. Enable mail in Platform management, then verify a recovery address in Account and security.

To stop the services while preserving data, run `docker compose --env-file .env -f deploy/compose.yaml stop`. For startup issues, run `logs server` with the same Compose options and check the database credentials, administrator hash and route file permissions.
