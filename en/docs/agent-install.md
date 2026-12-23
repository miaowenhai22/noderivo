# Connect an Agent

These instructions apply to a Web image built from this source tree. Older images may only include Linux amd64 downloads. The requirements for the self-hosted control plane are separate.

1. Create a node for the target machine under Infrastructure in your HTTPS console.
2. Run the generated command in an interactive terminal on that machine. The script downloads the native Agent and its SHA-256 checksum from the console. Use a trusted console. The checksum only verifies consistency with that server.
3. Paste the unique token at the hidden prompt. Keep it out of command lines and logs. Check the first report and test resource access separately.

| Platform | Lifecycle |
| --- | --- |
| Intel and Apple Silicon macOS | Run as the logged-in desktop user without sudo. The LaunchAgent starts at login and is unavailable during sleep or after logout. |
| Linux amd64 and arm64 with systemd | Install as root or with sudo. Check with systemctl status noderivo-agent. |
| Linux amd64 and arm64 without systemd | Install as a normal user and run ~/.noderivo-agent/run manually or through a supervisor. |

On macOS the installer verifies the download checksum, ad hoc signs unsigned Intel builds locally, verifies the signature and runs a version check. This provides neither publisher authentication nor Apple notarization. Stop on verification errors and check the source and version. Mac inventory covers the host and interfaces. Automatic port discovery is unavailable. Managed upgrades require Linux amd64 with systemd. Rerun the installer on other platforms.

User installs store a private token under ~/.noderivo-agent. Reinstallation replaces the configuration for that user. Inspect or stop the Mac job with the commands below. To prevent restart at login, move ~/Library/LaunchAgents/com.noderivo.agent.plist outside that directory after stopping. Revoke the node identity before deleting credentials permanently.

```sh
launchctl print "gui/$(id -u)/com.noderivo.agent"
launchctl bootout "gui/$(id -u)/com.noderivo.agent"
```

For offline builds run `scripts/package-agent-offline.sh` on a Mac with Go, Apple command line tools and cached modules. Verify SHA256SUMS, extract the appropriate tar.gz and run `./connect.sh --server https://console.example.org` with your own console origin. This runs in the foreground only. The generated pkg is for local testing and lacks Developer ID signing and notarization.
