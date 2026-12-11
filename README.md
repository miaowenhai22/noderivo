# NodeRivo · A searchable directory of services on your servers

English | [简体中文](README.zh-CN.md)

“Which machine runs the orders database? Where do I open the admin dashboard?” If you manage Linux servers or regularly ask teammates for service addresses, NodeRivo gives your team one place to find them. Search by name, open a web service with browser access enabled, or copy a connection command for SSH or your database client.

**[Try it online](https://console.noderivo.com/#/account/signup)** · [Self-host locally](en/docs/quickstart.md) · [Sign in](https://console.noderivo.com/)

![Example console showing three resources on app-01: a web dashboard, SSH access, and the orders database listening on port 5432.](media/resource-list-en.png)

*Console with sample data. Open the dashboard in your browser, or start a CLI connection and sign in to PostgreSQL with your usual database client.*

## First try: find a real service

Register with an email address, open the verification message, and set a username and password. The hosted service runs the console and default Gateway for you. Your personal workspace starts empty.

- **Joining a team?** Give your username to the workspace owner. Once added, refresh the console, switch to the team's workspace, and open **Resources**. Search for a service name or port you recognize.
- **Trying your own machine?** Use a Linux amd64 machine where you have sudo or root access. Open **Infrastructure → Connect server** and follow the instructions to install the Agent on that machine. Once it comes online and reports its first inventory, open **Resources**. For example, if PostgreSQL is listening on port 5432, search for `5432` and open the resource to see where it runs and how to connect.

[Hosted walkthrough](en/docs/hosted.md) · [Access resources from the console](en/docs/console.md) · [Full documentation](https://docs.noderivo.com/en/)

## Run it yourself

To start a local console with Docker Compose and a fresh database volume, follow the [local quickstart](en/docs/quickstart.md). For remote access to services, configure HTTPS and a reachable Gateway using the [self-hosting guide](en/docs/self-hosting.md).

[Architecture](en/ARCHITECTURE.md) · [Security](en/SECURITY.md) · [Contributing](en/CONTRIBUTING.md)

## Development and license

Run `go test ./...` from the repository root. In `web/`, use Node.js 22 and run `npm ci && npm run build`.

The 0.1.0 source distribution supports a fresh database. The Controller, Gateway, Agent, CLI and Vue console build from the public repository. The project's original code and documentation use AGPL-3.0-only. Third-party components retain their own licenses. If you modify the program and users interact with that version over a network, offer them its corresponding source as required by section 13. See the repository's LICENSE file and the [GNU license text](https://www.gnu.org/licenses/agpl-3.0.html).
