# Architecture

English | [简体中文](ARCHITECTURE.zh-CN.md)

The Controller authenticates users, selects a Gateway, resolves allowed targets and records audits. PostgreSQL stores identities, inventory and configuration.

```text
Control
  Web / CLI ──── sign in, select a resource, request access ──→ Controller → PostgreSQL
  Agent     ──── registration, heartbeat, inventory ──────────→ Controller

Data
  Browser / CLI ──→ Gateway ←── Agent ──→ authorized address and port
```

## From a machine to a resource

| Object | What it represents |
| --- | --- |
| Workspace | The boundary for members, machines, and resource permissions. Platform administrators and workspace owners have different responsibilities. |
| Node and Agent | A node represents a managed machine. Its Agent connects outbound and reports listening ports and container endpoints. |
| Resource and placement | Users find and request access to a resource. A placement identifies the machine and target address the Agent can reach. |
| Business | A group of related resources for easier navigation. Workspace membership governs access. |

## What happens when you connect

1. Select a resource in the console or CLI. The Controller checks your identity, workspace membership, access policy, and target placement.
2. The Controller selects a Gateway using the machine override, workspace setting, or deployment default, in that order. It instructs the Agent to connect to that Gateway.
3. For CLI access, connect your client to the local loopback listener. For browser access, open the enabled HTTP Profile on its resource-specific origin. The Gateway carries session traffic, and the Agent dials the authorized target.
4. The Controller tracks the session and records its audit events. If a single-instance Controller restarts, request a new connection.

Hosted and self-managed Gateways share the same implementation. The Controller limits session starts per hour and concurrent sessions per workspace only to routes an operator explicitly marks as official. [Security](SECURITY.md) · [Self-hosting](en/docs/self-hosting.md)
