# Use the console

English | [简体中文](../../docs/console.md)

On bilingual console builds, use **English / 简体中文** below the sign-in form or in the username menu after signing in. The console initially follows your browser language and remembers your choice in this browser. Switching languages keeps your current form open.

The sign-in page and the account menu both link to the official documentation. Select a workspace before searching for its resources.

| Task | Where to go | What to check |
| --- | --- | --- |
| Connect a machine | Open Infrastructure, create a node and install its Agent | The machine appears online with a recent inventory report. |
| Find a port | Search Resources by name, machine or port. Expand container groups | Check the protocol, port and running state. |
| Organize a resource | A workspace owner can rename or hide entries, including in bulk | Find renamed entries by their display name. Use the visibility filter to restore hidden entries. |
| Group by business | Link a resource to a business from either page | The business lists the resource and its connection options. |
| Connect | Use the CLI command shown for the resource, or open an enabled HTTP Profile | Connect your client to the local CLI listener or sign in to the target web application. |
| Change the data route | An owner selects a registered Gateway for the workspace or overrides it for one machine | New connections use the selected route. |
| Recover a password | Verify a recovery address in Account and security, then use Forgot password on the sign-in page | Sign in with the new password. Existing console sessions and CLI tokens are revoked. |

## Connect with the CLI

Open **Install CLI** under Resources or in the connection dialog. Install it on your computer, then copy the sign-in command. Replace the example with your console HTTPS origin, including any port and excluding the path and fragment. Enter your console credentials when prompted.

```sh
noderivo login https://console.example.org
noderivo whoami
noderivo workspace
```

Run `noderivo workspace` to list accessible workspaces and your role in each. Run `noderivo workspace <workspace-id>` before listing resources or running a connection command for that workspace. The CLI saves this choice locally, so it can differ from the browser selection.

Copy the connection command for the target resource and leave the terminal open. On the same machine as the CLI, point your SSH or database client at `127.0.0.1` and the reported port. Use the target service’s own credentials. [Troubleshoot sign-in and connections](troubleshooting.md)

If the list is empty, check the selected workspace, Agent status and active filters. Unresolved discovery candidates describe inventory that needs review. Access also depends on target health, authorization and Gateway availability. [Architecture](../../ARCHITECTURE.md) · [Security boundaries](../../SECURITY.md)
