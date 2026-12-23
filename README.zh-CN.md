# NodeRivo · 远程访问内网 Web 应用、SSH 和数据库

[English](README.md) | 简体中文

**按名称查找服务，无需把业务端口开放到公网。** 你可以在浏览器里打开内网 Grafana 仪表盘，也可以通过 NodeRivo CLI 建立连接，再用常用的 PostgreSQL 客户端访问数据库。

在 Linux 服务器上安装 Agent 后，它会主动连出并发现服务，团队成员可以在资源清单中搜索服务名或端口。你可以使用官方托管版，也可以自行部署控制器和网关。

**[在线试用](https://console.noderivo.com/#/account/signup)** · [单机自建](docs/self-hosting.md) · [本地试用](docs/quickstart.md) · [已有账号登录](https://console.noderivo.com/)

![控制台示例：app-01 的资源清单列出了可打开的网页后台、SSH 入口和监听 5432 的订单数据库。](media/resource-list-zh.png)

*控制台示例数据。网页后台直接在浏览器打开；数据库通过 CLI 建立连接，再用自己的数据库客户端登录。*

## 第一次试用：找到一个真实服务

若登录页开放注册，用可收信的邮箱注册，打开验证邮件，设置用户名和密码。官方平台已经运行控制台和默认网关，登录后会看到自己的空工作空间。

- **团队已经在用？** 把用户名发给空间负责人。对方添加你后，刷新控制台、切换到团队空间，打开「资源」，搜索你熟悉的服务名或端口。
- **用自己的机器试？** 准备一台有 sudo 或 root 权限的 Linux amd64 机器。在「基础设施」点「接入服务器」，按页面指引在该机器上安装 Agent。等机器显示在线并完成首次采集，再打开「资源」。例如，机器上运行着监听 5432 的 PostgreSQL 时，可以搜索 `5432`，打开对应资源查看运行位置和连接方式。
- **接入 Mac 或 Linux arm64？** 参见 [Agent 安装说明](docs/agent-install.md)，确认镜像版本、登录要求和功能限制。

[查看托管试用步骤](docs/hosted.md) · [如何从控制台访问资源](docs/console.md) · [完整中文文档](https://docs.noderivo.com/zh/)

## 自己部署

- **部署完整服务**。按[自建部署指南](docs/self-hosting.md)生成或取得 0.1.2-r1 候选包。在一台 Linux amd64 主机上用固定镜像部署 PostgreSQL、Controller、Web 和 Gateway，准备 DNS、HTTPS 和宿主 Nginx。可使用自己的账号和域名。
- **先体验控制台**。按[本地快速开始](docs/quickstart.md)从源码启动控制台，使用全新数据库卷。示例网关地址仅供启动，连接真实资源需要可达的 Gateway。

## 组件如何协作

Controller 负责登录、授权、目标选择和审计，PostgreSQL 保存配置与资源状态。Gateway 承载会话流量。Agent 在目标机器采集信息，并连接到分配的 Gateway。Web 控制台和 CLI 是用户入口。官方托管与自建使用相同的 Gateway 实现。[系统架构](ARCHITECTURE.zh-CN.md)

## 开发与许可证

在仓库根目录执行 `go test ./...`。Web 控制台位于 `web/`，使用 Node.js 22 执行 `npm ci && npm run build`。数据库集成测试、文档构建与贡献要求见[贡献指南](CONTRIBUTING.zh-CN.md)，安全边界见[安全说明](SECURITY.zh-CN.md)。

项目原创代码和随附文档使用 **AGPL-3.0-only**。修改版通过网络与用户交互时，须按第 13 条向这些用户提供取得该版本对应源码的途径。许可证全文见仓库根目录 `LICENSE`。第三方组件沿用各自的许可证。
