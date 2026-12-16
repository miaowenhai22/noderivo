# 自建与运行范围

[English](../en/docs/self-hosting.md) | 简体中文

## 选择部署方式

完整单机部署使用下方独立包。已有可信归档与校验文件时直接安装。若只想试用控制台，见[本地快速开始](quickstart.md)。需要分别部署控制机和网关机时，跳到后面的「源码部署」。

### 从公开仓生成安装包

在打包机检出[0.1.2-r1 固定打包提交](https://github.com/miaowenhai22/noderivo/tree/ac3d3ca74f09a597f069e1080c6d22aa799b50b7)，保留脚本执行权限，在源码根目录用 POSIX shell 和 Python 3.10+ 执行。校验命令适用于 Linux，macOS 可用 `shasum -a 256 -c SHA256SUMS`。

```sh
scripts/package-self-hosted.sh
cd dist/self-hosted
sha256sum -c SHA256SUMS
```

将 `noderivo-self-hosted-0.1.2-r1.tar.gz` 和 `SHA256SUMS` 一起交给安装主机。目标机无需源码、Git、Go 或 Node.js。此包会联网拉取镜像，应用镜像见 [Server](https://github.com/noderivo/images/pkgs/container/server) 和 [Web](https://github.com/noderivo/images/pkgs/container/web)。

归档 SHA-256 校验值 `349f56b1da66e3e8e2e00bd2269fe24c880ffaed5700c871c00942b98159607d`

<!-- bundle:start -->
## 独立安装包 0.1.2-r1（候选）

使用全新 Linux amd64 主机、root、Docker Engine（本地 rootful socket、默认 bridge）、Compose v2.24+、Python 3.10+、curl、ca-certificates、tar、sha256sum 和已有的宿主 Nginx。需能匿名拉取 GHCR 和 mirror.gcr.io。四个服务运行在同一台主机。公网只放行 HTTPS 443，保留回环端口 8088、8090，数据库不发布端口。

1. 将 console.example.org、gw.example.org 和 *.r.example.org 换成自己的 DNS，全部指向代理。Console 和 Gateway 必须在资源区外。提供覆盖三个名称的证书链和私钥，通配证书可用 DNS 验证签发。按 proxy.conf 替换域名（含转义正则）和证书路径，在 Nginx http 块中加载，用 nginx -t 检查再重载。代理也须监听 Docker 默认桥地址，允许项目网络访问 443。容器把两个主机名解析到 host-gateway，使用相同 HTTPS 名称验证证书。不要将它们指向容器回环。私有 CA 用 --ca 指定包含系统根和客户根的 PEM，并向客户端单独提供信任配置。
2. 在仅 root 可写目录核对可信渠道取得的校验值。执行以下命令，编辑 settings 的三个小写域名，密码提示输入 12–72 字节。自动安装可加 --config settings --password-file /root/admin.pass，文件为 root 持有的 0600 单行，使用后安全移走。

~~~sh
sha256sum -c SHA256SUMS
tar xzf noderivo-self-hosted-0.1.2-r1.tar.gz
cd noderivo-self-hosted-0.1.2-r1
cp .env.example settings
vi settings
./install.sh
./doctor.sh
~~~

用 admin 登录自己的 Console，创建节点，在另一台 Linux amd64 systemd 主机按控制台同源安装命令操作，单独输入 Token。Agent 需要出站 HTTPS/WSS，Docker 发现需要高权限 Docker 访问。确认在线和端口身份后，由空间负责人启用 HTTP Profile，打开资源，核对资源域及应用自身登录。诊断只验证控制端点、TLS 和下载，业务链路需单独验证。

### 配置和维护

images.env 固定应用镜像和包版本。首次拉取的 PostgreSQL 17 摘要、项目名、域名、独立数据库密码、管理员 bcrypt、网关密钥和邮件密钥保存在 .env。state 下的证书与 gateways.json 只读挂载给 UID 65532。default 在启动时加载，禁止自动注册。保留目录权限，不要打印 Compose 展开配置。重复安装沿用原配置。仅使用干净 shell，日常执行 docker compose stop 和 docker compose up -d --wait。启动失败先检查 docker compose ps、端口冲突和卷标签，核对证书、桥接防火墙和路由键，再执行安装及诊断。未知卷或旧迁移禁止接管。不要删除卷重试。

默认 Secure Cookie，关闭公开注册，不需要 SMTP。平台管理中配置 STARTTLS 或隐式 TLS，试发确认后启用。在账户安全中验证恢复邮箱，测试找回。开放注册前检查发信、域名和配额，在平台邮件设置单独启用并实测注册。忘记管理员密码且无法收信时，依次执行 docker compose stop server、docker compose run --rm --no-deps server reset-admin-password admin 和 docker compose start server。

冻结配置与业务写入后运行 ./backup.sh，备份含凭据和数据库。加密后离机保存，另存邮件密钥并单独保护。代理证书和私钥另备。恢复时先停原项目释放端口，在全新解压目录执行 ./restore.sh /绝对路径/backup-目录 和 ./doctor.sh。仅使用可信、权限完整、同版本备份。核对账号、空间、节点和新会话。失败保留新卷排查，切回前先停止新项目，再启动原项目。注意切换后的新增写入不会自动合并。

./upgrade.sh 仅验证备份并按原摘要重建同版服务，活动连接中断，失败尝试以原卷重启。跨版本待验证，数据库不兼容时禁止直接降级，按上面的新卷流程恢复配套版本。docker compose down 保留外部卷。
### Docker 权限和浏览器长连接

按需辅助进程以受限 root 访问 Docker socket。核对常规属主 root:docker 和权限 0660。自定义属主可能导致发现正常而连接报 docker_inspect_failed。不要开放全局读写。代理仅在 WebSocket 的 HTTPS Origin 与 Host 一致时，将缺失或 same-site 的 Fetch Metadata 补为 same-origin。保留原始 Origin，同时验证正常握手和异源拒绝。

## CLI 登录

在「资源」页复制 CLI 登录命令，例如 `noderivo login https://console.example.org`。使用浏览器访问控制台的完整地址，保留非默认端口。网关和资源域名仅用于连接。先在本机终端按提示输入控制台账号和密码，再运行目标资源的连接命令。

<!-- bundle:end -->

## 源码部署

首次启动时，Controller 在 PostgreSQL 17 空库执行 `server/internal/database/schema/001_initial.sql`，创建管理员和初始空间。使用已有的首版候选库时，先备份并确认旧迁移已完整执行到 057。

从[本地启动](quickstart.md)开始。Compose 示例提供 PostgreSQL、Server 和 Web/Nginx，默认仅在本机回环地址发布 Console。数据库数据存放在 Compose volume 中。

## 部署可连接资源的 Gateway

准备 Console 域名（例如 `console.example.org`）、网关域名（`gw.example.net`）和独立资源通配域名（`*.r.example.net`）。分别配置 DNS 和 TLS。Controller 环境中的 `NODERIVO_CONSOLE_HOST` 与 `NODERIVO_CONSOLE_ORIGIN` 指向实际 Console，启用 `NODERIVO_COOKIE_SECURE=true`。将[快速开始](quickstart.md)生成的 default 条目改为实际网关 Origin 与资源域。

将 Controller 的 `NODERIVO_ACCESS_ZONE` 与默认路由的 `access_zone` 设为同一个资源域。保存配置后，在控制机按快速开始的构建和启动命令重新创建服务。仅修改挂载的路由文件时，运行 `docker compose --env-file .env -f deploy/compose.yaml restart server` 重新加载，活动会话会断开。

在网关机使用同一版源码，在源码根目录创建仅运维人员可读的 `gateway.env`。网关密钥必须与 Controller 对应路由一致。

```dotenv
NODERIVO_CONTROLLER_ORIGIN=https://console.example.org
NODERIVO_CONSOLE_ORIGIN=https://console.example.org
NODERIVO_ACCESS_ZONE=r.example.net
NODERIVO_GATEWAY_KEY=<填入该网关在 Controller 登记的随机密钥>
```

```sh
version=$(cat VERSION)
docker compose --env-file gateway.env -f deploy/gateway.compose.yaml build \
  --build-arg RELEASE_VERSION="$version" gateway
docker compose --env-file gateway.env -f deploy/gateway.compose.yaml up -d --no-build
```

外层 HTTPS 代理保留原始 Host 和 WebSocket Upgrade。将 Console 转发至控制机回环端口 8088，将网关与资源通配域名转发至网关机回环端口 8090。支持流式传输及长连接。网关只需要自己的配置和密钥。

## 接入第一台机器

在「基础设施」创建机器，按控制台给出的指令在目标 Linux 主机安装 Agent。看到节点在线后，在「资源」找到目标入口。使用 CLI 复制页面提供的连接命令；通过浏览器访问 HTTP 服务前，由空间负责人确认并启用 HTTP Profile。普通成员只能使用所在空间已授权的目标。

备份 PostgreSQL、部署配置、网关密钥与邮件加密主密钥，恢复演练使用隔离环境。此版面向全新安装。

## 管理员忘记密码

邮件服务启用后，在「账户与安全」验证恢复邮箱，以后可用登录页的「忘记密码」重设。托管部署可在 Controller 设置 `NODERIVO_REQUIRE_ADMIN_RECOVERY_EMAIL=true`，要求管理员完成验证后再管理用户和空间。自建默认可无邮箱启动。

如果无法收件，在部署目录停下所有 Controller 实例，再执行 `docker compose run --rm --no-deps server reset-admin-password admin`，将最后一个参数替换为管理员用户名。按提示输入并确认新密码，随后启动 Controller。重置会撤销该账号的 Console 会话与 CLI Token。
