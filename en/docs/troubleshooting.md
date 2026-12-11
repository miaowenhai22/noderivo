# Troubleshooting

English | [简体中文](../../docs/troubleshooting.md)

## The console starts with an empty catalog
Check the selected workspace, machine status and last inventory report. Clear resource filters and inspect hidden entries.

## A browser resource fails to open
Check the owner-enabled HTTP Profile, wildcard DNS, certificate coverage and forwarded Host header. Verify that the assigned Gateway is reachable from both the client and the Agent.

## Local startup fails
Inspect Compose server logs, route file permissions and the two database passwords. Preserve the existing volume while diagnosing startup.
