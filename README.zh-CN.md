# NodeRivo

[English](README.md) | 简体中文

NodeRivo 帮助团队发现服务器上的服务，并从浏览器或本地工具访问它们。例如，你可以找到某台机器上的 PostgreSQL 端口，用 CLI 建立本机回环连接，再用自己的数据库客户端登录。Agent 从目标机器主动出站，应用继续使用原有的账号和权限。

[官方文档](https://docs.noderivo.com/) · [中文文档](https://docs.noderivo.com/zh/) · [English documentation](https://docs.noderivo.com/en/) · [官方控制台](https://console.noderivo.com/)

## 可以用它做什么

- **发现资源**：采集宿主机监听和容器入口，按机器、名称或端口查找。
- **组织团队资源**：按工作空间隔离成员和机器，把相关资源归到同一个业务。
- **访问目标**：通过 CLI 连接 SSH、PostgreSQL 或 TCP 服务；通过负责人启用的 HTTP Profile 在浏览器打开服务。

## 开始使用

| 方式 | 第一步 | 如何确认成功 |
| --- | --- | --- |
| 官方托管 | [创建账号](https://console.noderivo.com/#/account/signup)，验证邮箱后登录。在「基础设施」添加机器并安装 Agent，或让已有团队的负责人添加你的用户名。 | 机器上线或团队空间出现在空间选择器中。[加入指南](docs/hosted.md) |
| 完全自建 | 准备 Docker Compose v2 和 Go 1.25，复制 `.env.example` 为 `.env`，按[本地快速开始](docs/quickstart.md)配置数据库密码、管理员摘要和默认网关文件。 | 从仓库根目录运行以下命令，打开 `http://localhost:8088`，用初始管理员账号登录。 |

```sh
make compose-config
docker compose --env-file .env -f deploy/compose.yaml up -d --build
curl -fsS http://localhost:8088/healthz
```

此版本面向全新安装。远程接入真实机器需要 HTTPS 和可达的 Gateway，详见[自建部署](docs/self-hosting.md)。

## 组件如何协作

Controller 负责登录、授权、目标选择和审计，PostgreSQL 保存配置与资源状态。Gateway 承载会话流量。Agent 在目标机器采集信息，并连接到分配的 Gateway。Web 控制台和 CLI 是用户入口。官方托管与自建使用相同的 Gateway 实现。[系统架构](ARCHITECTURE.md)

## 开发与许可证

在仓库根目录执行 `go test ./...`。Web 控制台位于 `web/`，使用 Node.js 22 执行 `npm ci && npm run build`。数据库集成测试、文档构建与贡献要求见[贡献指南](CONTRIBUTING.md)，安全边界见[安全说明](SECURITY.md)。

项目原创代码和随附文档使用 **AGPL-3.0-only**。修改版通过网络与用户交互时，须按第 13 条向这些用户提供取得该版本对应源码的途径。许可证全文见仓库根目录 `LICENSE`。第三方组件沿用各自的许可证。
