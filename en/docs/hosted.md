# Try NodeRivo online

English | [简体中文](../../docs/hosted.md)

NodeRivo operates the Controller and default Gateway. When the sign-in page offers **Create account**, register with an email address. If registration is closed, contact the platform administrator for an account. [Create an account](https://console.noderivo.com/#/account/signup) · [Sign in](https://console.noderivo.com/)

## Create an account

Choose **Create account**, enter your email and select **Send verification email**. Open the link within 20 minutes, choose a username and password, then sign in. Your new workspace starts empty.

## Join an existing team

Give your username to the owner of the team's workspace. The owner adds your existing account in **Workspace settings**. Refresh the console and select the team's workspace.

## Connect a machine

In a workspace you own, open **Infrastructure**, select **Connect server** and follow that machine's Agent installation instructions. When the Agent is online and has reported its inventory, look under **Resources**. Members can access resources already connected by the team. [Console guide](console.md)

### Try it: connect to PostgreSQL on the server’s loopback address

Suppose PostgreSQL listens on `127.0.0.1:5432` on the server. Keep that address and the existing inbound firewall rules. In **Resources**, search for `5432`, open the matching resource, and select **PostgreSQL**. On first use, follow the console instructions to install the CLI on your own computer and sign in. Run the connection command from the console. Once the connection is ready, point your database client at the local address and port printed in the terminal and sign in with your existing database credentials.

The Agent needs outbound connectivity to the hosted Controller and its assigned Gateway, and it must be able to reach the target service from the server. For a web dashboard, a workspace owner confirms and enables HTTP/1.1 browser access for that resource. Authorized members can then select **Open web page**.

The default route uses the hosted Gateway. For a dedicated data path, have the platform operator register your Gateway, then select it in workspace settings. To operate your own Controller, database and identity system, see [self-hosting](self-hosting.md).

Once connected, use the [console guide](console.md) to find a resource and choose a connection method. See [security boundaries](../../SECURITY.md) for workspace permissions and authentication at the target.
