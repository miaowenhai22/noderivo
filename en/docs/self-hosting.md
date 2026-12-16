# Deploy your own platform

English | [简体中文](../../docs/self-hosting.md)

## Choose a deployment

For the full stack on one host, use the standalone package below. If you already have a trusted archive and checksum file, go straight to installation. For a console demo, see the [local quickstart](quickstart.md). For separate Controller and Gateway hosts, see “Source deployment” below.

### Create the package from public source

On a packaging machine, check out the [pinned 0.1.2-r1 source](https://github.com/miaowenhai22/noderivo/tree/ac3d3ca74f09a597f069e1080c6d22aa799b50b7). Preserve executable permissions and run these commands from its root using a POSIX shell and Python 3.10+. On macOS, use `shasum -a 256 -c SHA256SUMS` for the last step.

```sh
scripts/package-self-hosted.sh
cd dist/self-hosted
sha256sum -c SHA256SUMS
```

Transfer `noderivo-self-hosted-0.1.2-r1.tar.gz` and `SHA256SUMS` together to the installation host. It needs no source checkout, Git, Go or Node.js. The package pulls images online. See the [Server](https://github.com/noderivo/images/pkgs/container/server) and [Web](https://github.com/noderivo/images/pkgs/container/web) packages.

Expected archive SHA-256 `349f56b1da66e3e8e2e00bd2269fe24c880ffaed5700c871c00942b98159607d`

<!-- bundle:start -->
## Standalone package 0.1.2-r1 (candidate)

Use a fresh Linux amd64 host with root access, rootful Docker Engine on the local socket and default bridge, Compose v2.24+, Python 3.10+, curl, ca-certificates, tar, sha256sum and an existing host Nginx. Allow anonymous pulls from GHCR and mirror.gcr.io. Only expose HTTPS 443. Reserve loopback ports 8088 and 8090. PostgreSQL has no published port.

Point your equivalents of console.example.org, gw.example.org and *.r.example.org at the proxy. Keep both named hosts outside the resource zone. Supply a certificate chain covering all names and a private key. Use DNS validation for wildcard issuance. Adapt proxy.conf including the escaped regex and paths, include it in the Nginx http block, run nginx -t and reload. Listen on the Docker bridge address too and allow port 443 from the project network. Containers resolve the two names to host-gateway and verify HTTPS using the same names. Never map them to container loopback. For private PKI supply --ca with a combined system and private root PEM and configure client trust separately.

Verify the checksums from a trusted source inside a root-controlled directory. Enter three lowercase hostnames in settings and a 12–72 byte password at the prompt. For automation add --config settings --password-file /root/admin.pass with a root-owned 0600 single-line file. Securely remove that file after installation.

~~~sh
sha256sum -c SHA256SUMS
tar xzf noderivo-self-hosted-0.1.2-r1.tar.gz
cd noderivo-self-hosted-0.1.2-r1
cp .env.example settings
vi settings
./install.sh
./doctor.sh
~~~

Sign in as admin, create a node and follow the same-origin installation command on a second Linux amd64 host with systemd. Enter the token separately. The Agent needs outbound HTTPS/WSS and privileged Docker access for container discovery. Verify heartbeat and port identity. As Owner, enable the HTTP Profile and open the service. Check the resource domain and the application's own login. Doctor checks control endpoints, TLS and downloads. Verify application traffic separately.

### Settings and maintenance

images.env pins application images and the package revision. The PostgreSQL 17 digest is also recorded in .env alongside the project name, domains, separate database passwords, bcrypt hash, gateway and mail keys. UID 65532 reads the trust bundle and gateways.json under state. The default route loads at startup without automatic registration. Preserve permissions and never print expanded Compose configuration. Reinstall reuses settings. From a clean shell use docker compose stop and docker compose up -d --wait. On failure check docker compose ps, ports, volume labels, certificates, bridge firewall and matching route keys before retrying install and doctor. Never adopt unknown databases or delete volumes to retry.

Secure cookies are required. Registration defaults off. SMTP is optional. Configure STARTTLS or implicit TLS in platform mail settings, confirm test delivery, then enable. Verify a recovery address in account security and test recovery. Review sender domain and quotas before enabling registration separately and testing it. For emergency local admin reset run docker compose stop server, docker compose run --rm --no-deps server reset-admin-password admin, then docker compose start server.

Freeze writes and configuration changes for ./backup.sh. Encrypt the resulting directory containing credentials and database before taking it off-host. Protect a separate copy of the mail key. Back up proxy certificates and keys separately. Stop the old project to release ports. In a newly extracted matching package run ./restore.sh /absolute/path/to/backup-directory and ./doctor.sh using only a trusted backup with permissions preserved. Verify accounts, workspaces, nodes and new sessions. On failure retain the new volume, stop the new project and start the old one. Later writes will not merge automatically.

./upgrade.sh verifies a backup and recreates services at the same pinned release. Connections close. On failure it attempts restart on the original volume. Cross-version upgrades remain unverified. If schemas are incompatible restore the matching release into a new volume. docker compose down retains the external volume.
### Docker access and browser upgrades

The one-shot helper needs access to the Docker socket as a capability-limited root process. Check the conventional root:docker owner and 0660 mode. Custom socket ownership can cause docker_inspect_failed despite working discovery. Never grant world access. The proxy only fills missing or same-site Fetch Metadata for WebSocket requests whose HTTPS Origin exactly matches Host. Preserve the original Origin. Test both a valid upgrade and denial from another origin.

## CLI sign-in

Under Resources, copy the CLI sign-in command, for example `noderivo login https://console.example.org`. Use the console origin shown in your browser, including any non-default port. Gateway and resource domains are for connections only. Enter your console credentials in the terminal when prompted, then run the connection command for your resource.

<!-- bundle:end -->

## Source deployment

On first start the Controller applies `server/internal/database/schema/001_initial.sql` to an empty PostgreSQL 17 database, then creates the administrator and initial workspace. To reuse a pre-release database, back it up and complete the earlier migrations through 057 first.

Start with the [local console](quickstart.md). Compose runs PostgreSQL, the Controller and Web/Nginx. The database persists in a named volume.

## Run a data Gateway

Prepare a console hostname such as console.example.org, a Gateway hostname such as gw.example.net, a separate wildcard resource domain such as *.r.example.net, and matching DNS and TLS. Set NODERIVO_CONSOLE_HOST and NODERIVO_CONSOLE_ORIGIN to the real console hostname and HTTPS origin, and set NODERIVO_COOKIE_SECURE=true. Update the default route's origin and access_zone to match the Gateway.

Set NODERIVO_ACCESS_ZONE on the Controller to the default route’s access_zone. Reapply the quickstart build and startup commands on the Controller host. If only the mounted route file changed, run `docker compose --env-file .env -f deploy/compose.yaml restart server` to reload it. Active sessions will disconnect.

On the Gateway machine, use the same source revision and create a private gateway.env in its root. Give each Gateway its own key and put the same key in its Controller route entry.

```dotenv
NODERIVO_CONTROLLER_ORIGIN=https://console.example.org
NODERIVO_CONSOLE_ORIGIN=https://console.example.org
NODERIVO_ACCESS_ZONE=r.example.net
NODERIVO_GATEWAY_KEY=<the random key registered for this Gateway>
```

```sh
version=$(cat VERSION)
docker compose --env-file gateway.env -f deploy/gateway.compose.yaml build \
  --build-arg RELEASE_VERSION="$version" gateway
docker compose --env-file gateway.env -f deploy/gateway.compose.yaml up -d --no-build
```

Forward the console hostname to port 8088 on the Controller machine's loopback interface. Forward the Gateway and wildcard resource hostnames to loopback port 8090 on the Gateway machine. Preserve the Host header, support WebSocket upgrade and streaming, and allow long-lived connections. The Gateway does not require database access.

## Connect your first machine

Create a machine under Infrastructure and install the Agent using the instructions for that node. Once the Agent is online, find a target under Resources. Copy its CLI command, or have an owner enable the HTTP Profile for browser access.

Back up PostgreSQL, deployment configuration, Gateway keys and the mail encryption master key. Test restores in isolation. This distribution supports fresh installations.

## Recover an administrator password

Once mail is enabled, bind a verified recovery address under Account and security. Use the sign-in page to request a password reset. Optionally set NODERIVO_REQUIRE_ADMIN_RECOVERY_EMAIL=true to require verification before administrators manage users or workspaces. A self-hosted installation can start without SMTP.

If mail is unavailable, stop all Controller instances and run `docker compose run --rm --no-deps server reset-admin-password admin` with the deployment's usual environment and Compose file. Substitute the actual administrator username. Enter and confirm a new password at the terminal, then start the Controller. Recovery revokes the account's console sessions and CLI tokens.
