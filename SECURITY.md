# Security boundaries

English | [简体中文](SECURITY.zh-CN.md)

Console sessions, CLI tokens and node credentials represent different identities. Resource, capability and placement checks are scoped to a workspace. Choose a placement explicitly when multiple targets qualify. Applications behind a resource continue to enforce their own login and permissions.

Browser access requires an HTTP/1.1 Profile confirmed by a workspace owner. Use HTTPS for the console and a separate wildcard DNS domain with TLS for resources. Route console requests to the console host and resource requests to the assigned Gateway, preserving the original Host. Set `NODERIVO_CONSOLE_ORIGIN` and `NODERIVO_ACCESS_ZONE` accordingly. Trust forwarded headers only from the actual reverse proxy. Use Secure cookies in HTTPS deployments.

The CLI listens on loopback. The Agent connects outbound and dials the authorized target. Docker socket access grants significant privileges on the machine. A Controller restart interrupts active connections.

## Report a vulnerability privately

Include the affected NodeRivo version, steps to reproduce the issue, and its potential impact. Remove tokens, cookies, private keys, and identifying deployment details before submitting. [Report a vulnerability privately on GitHub](https://github.com/miaowenhai22/noderivo/security/advisories/new)
