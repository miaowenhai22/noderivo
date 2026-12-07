# Architecture

The Controller authenticates users, selects a Gateway, resolves allowed targets and records audits. PostgreSQL stores identities, inventory and configuration.

```text
Control
  Web / CLI ──── sign in, select a resource, request access ──→ Controller → PostgreSQL
  Agent     ──── registration, heartbeat, inventory ──────────→ Controller

Data
  Browser / CLI ──→ Gateway ←── Agent ──→ authorized address and port
```

A **workspace** isolates members, nodes and resources. A **node** represents a managed machine. A **resource** is the object users discover and access. A **placement** binds it to a machine and an allowed target. A **business** groups resources for navigation and does not grant access.

For each connection the Controller verifies membership, policy and placement. The machine's Gateway override takes priority over a workspace selection, followed by the deployment default. The Agent opens its data connection to that Gateway. The CLI listens on a loopback port. An HTTP Profile uses a separate resource origin for browser access.

Hosted and self-managed Gateways share the same implementation. The Controller applies commercial workspace quotas only to routes an operator explicitly marks as official. Active sessions are interrupted when a single-instance Controller restarts. [Security](SECURITY.md) · [Self-hosting](docs/self-hosting.md)
