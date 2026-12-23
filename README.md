# NodeRivo · Remote access to private web apps, SSH and databases

English | [简体中文](README.zh-CN.md)

**Find a service by name and connect without exposing its port to the internet.** Open a Grafana dashboard in your browser or use the NodeRivo CLI to connect your usual PostgreSQL client to a private database.

Install the Agent on a Linux server. It connects outbound and discovers services for your team’s searchable directory. Use hosted NodeRivo or self-host the Controller and Gateway on your own infrastructure.

**[Try it online](https://console.noderivo.com/#/account/signup)** · [Self-host](en/docs/self-hosting.md) · [Local demo](en/docs/quickstart.md) · [Sign in](https://console.noderivo.com/)

![Example console showing three resources on app-01: a web dashboard, SSH access, and the orders database listening on port 5432.](media/resource-list-en.png)

*Console with sample data. Open the dashboard in your browser, or start a CLI connection and sign in to PostgreSQL with your usual database client.*

## First try: find a real service

If registration is open, register with an email address, open the verification message, and set a username and password. The hosted service runs the console and default Gateway for you. Your personal workspace starts empty.

- **Joining a team?** Give your username to the workspace owner. Once added, refresh the console, switch to the team's workspace, and open **Resources**. Search for a service name or port you recognize.
- **Trying your own machine?** Use a Linux amd64 machine where you have sudo or root access. Open **Infrastructure → Connect server** and follow the instructions to install the Agent on that machine. Once it comes online and reports its first inventory, open **Resources**. For example, if PostgreSQL is listening on port 5432, search for `5432` and open the resource to see where it runs and how to connect.
- **Connecting a Mac or Linux arm64 host?** See [Agent installation](en/docs/agent-install.md) for supported builds, login requirements and limits.

[Hosted walkthrough](en/docs/hosted.md) · [Access resources from the console](en/docs/console.md) · [Full documentation](https://docs.noderivo.com/en/)

## Run it yourself

- **Deploy the full stack.** Follow the [self-hosting guide](en/docs/self-hosting.md) to obtain or package the 0.1.2-r1 candidate. Run PostgreSQL, Controller, Web and Gateway from pinned images on one Linux amd64 host with DNS, HTTPS and host Nginx. Use your own accounts and domains.
- **Explore the console locally.** Follow the [local quickstart](en/docs/quickstart.md) to build from source with a fresh database volume. The example route is a placeholder. Real connections require a reachable Gateway.

[Architecture](ARCHITECTURE.md) · [Security](SECURITY.md) · [Contributing](CONTRIBUTING.md)

## Development and license

Run `go test ./...` from the repository root. In `web/`, use Node.js 22 and run `npm ci && npm run build`.

The 0.1.2 source distribution supports a fresh database. The Controller, Gateway, Agent, CLI and Vue console build from the public repository. The project's original code and documentation use AGPL-3.0-only. Third-party components retain their own licenses. If you modify the program and users interact with that version over a network, offer them its corresponding source as required by section 13. See the repository's LICENSE file and the [GNU license text](https://www.gnu.org/licenses/agpl-3.0.html).
