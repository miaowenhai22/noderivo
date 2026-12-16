# Troubleshooting

English | [简体中文](../../docs/troubleshooting.md)

## The console starts with an empty catalog
Check the selected workspace, machine status and last inventory report. Clear resource filters and inspect hidden entries.

## A browser resource fails to open
Check the owner-enabled HTTP Profile, wildcard DNS, certificate coverage and forwarded Host header. Verify that the assigned Gateway is reachable from both the client and the Agent.

## Local startup fails
Inspect Compose server logs, route file permissions and the two database passwords. Preserve the existing volume while diagnosing startup.

## The browser works but CLI sign-in returns EOF or a certificate error

1. Copy the sign-in command from Resources. Use the HTTPS origin of the console. Exclude Gateway and resource domains and any browser page path.
2. In the same terminal and on the same machine as the CLI, run `curl -fsS https://console.example.org/healthz` with your actual console hostname. Expect `{"status":"ok"}`. If the connection closes early, check DNS, proxies, the certificate chain and reverse proxy logs. The browser may use separate proxy and trust settings. For a private CA, verify trust in the terminal client as well.
3. A healthy endpoint confirms reachability only. Sign in again and check `noderivo whoami` and `noderivo workspace`. For a 401 from the sign-in endpoint, check the credentials and account status. Keep passwords, cookies and tokens out of diagnostic reports.

## The tunnel is ready but SSH reports Permission denied (publickey)

On the machine running the CLI, run `ssh -p PORT USER@127.0.0.1`. Use the local port reported by the tunnel and the Linux account on the target. Check that account’s authorized keys and the key selected by the client. A key authorized for a regular user does not grant root access. Verify the server host key fingerprint through a trusted channel before connecting.

If the CLI runs inside a VM, the listener is inside that VM. To use a client on your computer, run the CLI there as well. Keep the private key on the SSH client.
