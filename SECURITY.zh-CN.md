# 安全边界

[English](SECURITY.md) | 简体中文

Console Session、CLI Token 和 Node Token 对应不同身份。Server 在 Workspace 内解析 Resource、Capability 与 Placement。存在多个有效位置时需要显式选择。目标应用继续负责自身登录和授权。

浏览器访问需要 Owner 确认 HTTP/1.1 Profile。部署方需配置 HTTPS Console、Resource 通配 DNS/TLS、分别指向 Console 与 Gateway 的 Host 转发规则，并同步配置 NODERIVO_CONSOLE_ORIGIN 与 NODERIVO_ACCESS_ZONE。资源通配域名应只指向分配给它的 Gateway。仅信任实际反向代理地址，并在 HTTPS 下启用 Secure Cookie。

CLI 监听本机回环地址。Agent 主动出站，连接依据服务端校验的目标。启用 Docker 采集会赋予 Agent 较高的本机 Docker Socket 权限。单 Controller 重启会中断活动连接，重新连接需经过授权。

## 私下报告漏洞

请注明受影响的 NodeRivo 版本、复现步骤和可能的影响。提交前请移除令牌、Cookie、私钥及可识别部署的信息。[通过 GitHub 私下报告漏洞](https://github.com/miaowenhai22/noderivo/security/advisories/new)
