# Contribute

English | [简体中文](CONTRIBUTING.zh-CN.md)

Use Go 1.25, Node.js 22 and Python 3. From the repository root, run `go test ./...` and `go vet ./...`. To include database and access-control tests, set `NODERIVO_TEST_DATABASE_URL` to a dedicated PostgreSQL instance. Use a non-superuser account with CREATEDB and include the host and port.

Build the console with `npm ci && npm run build` in `web/`. Check Agent installation changes with `python3 scripts/test-install-agent.py`.

Maintain both language versions when a workflow changes. Run `npm ci` and `npm run build` in `site/`, then `npm run preview` to review navigation, links and examples.

In your contribution, describe affected components, expected behavior and tests. Use fictional fixtures. Confirm that you can distribute your contribution under AGPL-3.0-only and preserve third-party license notices. [Security](SECURITY.md)
