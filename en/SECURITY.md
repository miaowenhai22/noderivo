# Security boundaries

Console sessions, CLI tokens and node credentials represent different identities. Resource, capability and placement checks are scoped to a workspace. Applications behind a resource continue to enforce their own login and permissions.

Browser access requires an HTTP/1.1 Profile confirmed by a workspace owner. Configure a distinct resource wildcard domain and TLS, forward the original Host to the assigned Gateway, and trust only the real reverse proxy. Use Secure cookies in HTTPS deployments.

The CLI listens on loopback. The Agent connects outbound and dials the authorized target. Docker socket access grants significant privileges on the machine. A Controller restart interrupts active connections.

## Report a vulnerability privately

Include the affected NodeRivo version, steps to reproduce the issue, and its potential impact. Remove tokens, cookies, private keys, and identifying deployment details before submitting. [Report a vulnerability privately on GitHub](https://github.com/miaowenhai22/noderivo/security/advisories/new)
