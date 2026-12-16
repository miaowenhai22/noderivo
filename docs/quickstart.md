# 启动本地控制台

[English](../en/docs/quickstart.md) | 简体中文

准备 Docker Compose v2.24+、Go 1.25、Python 3、Make、Bash 和 OpenSSL。在全新源码目录和空数据库卷中操作。已有 `.env` 时先核对部署，避免覆盖。这个示例可以体验登录、工作空间和资源目录。连接真实机器还需要部署数据网关，见[自建部署](self-hosting.md)。

## 1. 配置首次登录

```sh
cp .env.example .env
chmod 600 .env
openssl rand -hex 32
openssl rand -hex 32
make SHELL=/bin/bash password-hash
```

将两次生成的随机串分别填入 `.env` 的 `POSTGRES_PASSWORD` 和 `NODERIVO_DB_APP_PASSWORD`。最后一条命令提示输入管理员密码，把输出的 bcrypt 摘要填入 `NODERIVO_ADMIN_PASSWORD_HASH`，保留值两侧的单引号。记住输入的明文密码以便首次登录。

在同一份 `.env` 中设置以下值。HTTP 调试使用回环地址。正式部署请启用 HTTPS 和 Secure Cookie。

```dotenv
NODERIVO_BIND_ADDRESS=127.0.0.1
NODERIVO_HTTP_PORT=8088
NODERIVO_CONSOLE_HOST=localhost
NODERIVO_CONSOLE_ORIGIN=https://localhost
NODERIVO_COOKIE_SECURE=false
NODERIVO_ACCESS_ZONE=r.example.net
```

## 2. 登记默认网关

Controller 启动时会读取网关配置。下面生成一个带随机密钥的本地配置文件，保存到仅当前用户可进入的目录。将命令输出的绝对路径填入 `.env` 的 `NODERIVO_GATEWAYS_FILE`。Docker 需要能挂载该文件，容器内 UID 65532 需要能读取它。

```sh
python3 - <<'PY'
import json, os, secrets
from pathlib import Path
folder = Path.home() / ".config" / "noderivo-quickstart"
folder.mkdir(mode=0o700, parents=True, exist_ok=True)
os.chmod(folder, 0o700)
path = folder / "gateways.json"
with path.open("x") as f:
    json.dump({"default": {"origin": "https://gw.example.net", "access_zone": "r.example.net", "key": secrets.token_hex(32)}}, f)
path.chmod(0o644)
print(path)
PY
```

本示例使用保留域名。再次启动同一部署时沿用已有配置文件与密钥。

## 3. 启动并登录

仅在初次配置时生成密码和路由，已有部署保留原文件。示例将浏览器入口绑定到回环 HTTP，配置中的 HTTPS Origin 用于 Controller 的地址校验。要连接实际资源，请切换到真实域名和可信证书。下面显式读取源码版本，避免沿用 Compose 模板中的旧构建版本。

```sh
make compose-config
version=$(cat VERSION)
docker compose --env-file .env -f deploy/compose.yaml build \
  --build-arg RELEASE_VERSION="$version" --build-arg AGENT_RELEASE_VERSION="$version" server web
docker compose --env-file .env -f deploy/compose.yaml up -d --no-build --wait
docker compose --env-file .env -f deploy/compose.yaml ps
curl -fsS http://localhost:8088/healthz
```

健康检查返回 `{"status":"ok"}` 后，打开本地控制台 `http://localhost:8088`，用 `admin` 和第一步设置的密码登录。首次安装的资源目录为空。接入 Agent 后可以在「基础设施」看到机器，在「资源」看到可访问入口。管理员可在「平台管理」配置邮件，在「账户与安全」绑定恢复邮箱。

要暂停服务并保留数据，执行 `docker compose --env-file .env -f deploy/compose.yaml stop`。如果控制台无法打开，先用相同 Compose 参数运行 `logs server`，检查数据库连接、管理员密码摘要和网关文件的读取权限。
