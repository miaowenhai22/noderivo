# Frequently asked questions

English | [简体中文](../../docs/faq.md)

## Can I choose the region?
Owners can select among routes registered for their workspace. A machine can inherit the workspace route or use its own override.

## Does a workspace login also sign me into a database?
The database still requires its own credentials. NodeRivo authorizes the connection to its target.

## What happens when the Controller restarts?
With a single Controller instance, active sessions end. Reconnect after the Controller is available.

## Do I need a hosted account, a special browser or a dedicated terminal?

A fully self-hosted deployment uses your own console, accounts, database and Gateway. Regular browsers and the CLI work when clients can resolve and reach the required domains and trust their HTTPS certificates. Adding a dedicated Gateway to a hosted workspace still leaves accounts and authorization on the hosted console. See [self-hosting](self-hosting.md).

## Can I install offline?

The installer pulls images by digest from public registries. The installation host needs internet access. Each Agent also needs outbound connectivity to the console and its assigned Gateway.

## Can I use upgrade.sh to move to a new version?

The current script verifies a backup and recreates services with the same pinned images. Before changing versions, verify database compatibility, restore and rollback separately. Keep the original volume.
