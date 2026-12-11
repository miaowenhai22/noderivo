# 自建与运行范围

[English](../en/docs/self-hosting.md) | 简体中文

首次启动时，Controller 在 PostgreSQL 17 空库执行 `server/internal/database/schema/001_initial.sql`，创建管理员和初始空间。使用已有的首版候选库时，先备份并确认旧迁移已完整执行到 057。

从[本地启动](quickstart.md)开始。Compose 示例提供 PostgreSQL、Server 和 Web/Nginx，默认仅在本机回环地址发布 Console。数据库数据存放在 Compose volume 中。

## 部署可连接资源的 Gateway

准备 Console 域名（例如 `console.example.org`）、网关域名（`gw.example.net`）和独立资源通配域名（`*.r.example.net`）。分别配置 DNS 和 TLS。Controller 环境中的 `NODERIVO_CONSOLE_HOST` 与 `NODERIVO_CONSOLE_ORIGIN` 指向实际 Console，启用 `NODERIVO_COOKIE_SECURE=true`。将[快速开始](quickstart.md)生成的 default 条目改为实际网关 Origin 与资源域。

在网关机创建仅运维人员可读的 `gateway.env`，填写以下字段。

```dotenv
NODERIVO_CONTROLLER_ORIGIN=https://console.example.org
NODERIVO_CONSOLE_ORIGIN=https://console.example.org
NODERIVO_ACCESS_ZONE=r.example.net
NODERIVO_GATEWAY_KEY=<填入该网关在 Controller 登记的随机密钥>
```

```sh
docker compose --env-file gateway.env -f deploy/gateway.compose.yaml up -d --build
```

外层 HTTPS 代理保留原始 Host 和 WebSocket Upgrade。将 Console 转发至控制机回环端口 8088，将网关与资源通配域名转发至网关机回环端口 8090。支持流式传输及长连接。网关只需要自己的配置和密钥。

## 接入第一台机器

在「基础设施」创建机器，按控制台给出的指令在目标 Linux 主机安装 Agent。看到节点在线后，在「资源」找到目标入口。使用 CLI 复制页面提供的连接命令；通过浏览器访问 HTTP 服务前，由空间负责人确认并启用 HTTP Profile。普通成员只能使用所在空间已授权的目标。

备份 PostgreSQL、部署配置、网关密钥与邮件加密主密钥，恢复演练使用隔离环境。此版面向全新安装。

## 管理员忘记密码

邮件服务启用后，在「账户与安全」验证恢复邮箱，以后可用登录页的「忘记密码」重设。托管部署可在 Controller 设置 `NODERIVO_REQUIRE_ADMIN_RECOVERY_EMAIL=true`，要求管理员完成验证后再管理用户和空间。自建默认可无邮箱启动。

如果无法收件，在部署目录停下所有 Controller 实例，再执行 `docker compose run --rm --no-deps server reset-admin-password admin`，将最后一个参数替换为管理员用户名。按提示输入并确认新密码，随后启动 Controller。重置会撤销该账号的 Console 会话与 CLI Token。
