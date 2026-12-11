# Deploy your own platform

English | [简体中文](../../docs/self-hosting.md)

On first start the Controller applies `server/internal/database/schema/001_initial.sql` to an empty PostgreSQL 17 database, then creates the administrator and initial workspace. To reuse a pre-release database, back it up and complete the earlier migrations through 057 first.

Start with the [local console](quickstart.md). Compose runs PostgreSQL, the Controller and Web/Nginx. The database persists in a named volume.

## Run a data Gateway

Prepare a console hostname such as console.example.org, a Gateway hostname such as gw.example.net, a separate wildcard resource domain such as *.r.example.net, and matching DNS and TLS. Set NODERIVO_CONSOLE_HOST and NODERIVO_CONSOLE_ORIGIN to the real console hostname and HTTPS origin, and set NODERIVO_COOKIE_SECURE=true. Update the default route's origin and access_zone to match the Gateway.

On the Gateway machine, create a private gateway.env. Give each Gateway its own key and put the same key in its Controller route entry.

```dotenv
NODERIVO_CONTROLLER_ORIGIN=https://console.example.org
NODERIVO_CONSOLE_ORIGIN=https://console.example.org
NODERIVO_ACCESS_ZONE=r.example.net
NODERIVO_GATEWAY_KEY=<the random key registered for this Gateway>
```

```sh
docker compose --env-file gateway.env -f deploy/gateway.compose.yaml up -d --build
```

Forward the console hostname to port 8088 on the Controller machine's loopback interface. Forward the Gateway and wildcard resource hostnames to loopback port 8090 on the Gateway machine. Preserve the Host header, support WebSocket upgrade and streaming, and allow long-lived connections. The Gateway does not require database access.

## Connect your first machine

Create a machine under Infrastructure and install the Agent using the instructions for that node. Once the Agent is online, find a target under Resources. Copy its CLI command, or have an owner enable the HTTP Profile for browser access.

Back up PostgreSQL, deployment configuration, Gateway keys and the mail encryption master key. Test restores in isolation. This distribution supports fresh installations.

## Recover an administrator password

Once mail is enabled, bind a verified recovery address under Account and security. Use the sign-in page to request a password reset. Optionally set NODERIVO_REQUIRE_ADMIN_RECOVERY_EMAIL=true to require verification before administrators manage users or workspaces. A self-hosted installation can start without SMTP.

If mail is unavailable, stop all Controller instances and run `docker compose run --rm --no-deps server reset-admin-password admin` with the deployment's usual environment and Compose file. Substitute the actual administrator username. Enter and confirm a new password at the terminal, then start the Controller. Recovery revokes the account's console sessions and CLI tokens.
