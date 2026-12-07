# NodeRivo

English | [简体中文](README.zh-CN.md)

NodeRivo lets teams discover infrastructure resources and connect to them from a browser or a local client. An Agent runs on each managed machine. Workspaces group users and resources, and Gateways carry session traffic.

[Official documentation](https://docs.noderivo.com/)　[English](https://docs.noderivo.com/en/) · [简体中文](https://docs.noderivo.com/zh/)

| What would you like to do? | Start here |
| --- | --- |
| Use the hosted service | [Create an account](https://console.noderivo.com/#/account/signup), [sign in](https://console.noderivo.com/) or [join your team](en/docs/hosted.md). |
| Run your own instance | [Start a local console](en/docs/quickstart.md), then [deploy a Gateway](en/docs/self-hosting.md). |
| Access an existing resource | [Find a resource in the console](en/docs/console.md). |
| Understand or contribute to the code | [Architecture](en/ARCHITECTURE.md), [security](en/SECURITY.md) and [contributing](en/CONTRIBUTING.md). |

## First local startup

After setting the database passwords, administrator hash and default Gateway file as described in the [quickstart](en/docs/quickstart.md), run these commands from the repository root:

```sh
make compose-config
docker compose --env-file .env -f deploy/compose.yaml up -d --build
curl -fsS http://localhost:8088/healthz
```

Open `http://localhost:8088` and sign in. To connect real machines, configure HTTPS and a reachable Gateway. For example, discover a PostgreSQL port, start a local CLI listener, then use your database client and its existing credentials.

## Development and license

Run `go test ./...` from the repository root. In `web/`, use Node.js 22 and run `npm ci && npm run build`.

The 0.1.0 source distribution supports a fresh database. The Controller, Gateway, Agent, CLI and Vue console build from the public repository. The project's original code and documentation use AGPL-3.0-only. Third-party components retain their own licenses. If you modify the program and users interact with that version over a network, offer them its corresponding source as required by section 13. See the repository's LICENSE file and the [GNU license text](https://www.gnu.org/licenses/agpl-3.0.html).
