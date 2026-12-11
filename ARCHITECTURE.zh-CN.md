# 系统架构

[English](ARCHITECTURE.md) | 简体中文

NodeRivo 由 Controller、Gateway、Agent、Web 控制台和 CLI 组成。配置与授权集中在 Controller，业务数据经过为目标机器选定的 Gateway。

```text
控制连接
  Web / CLI ── 登录、选择资源、请求授权 ──→ Controller ──→ PostgreSQL
  Agent     ── 注册、心跳、采集结果 ─────→ Controller

数据连接
  浏览器 / CLI ──→ Gateway ←── Agent ──→ 已授权的目标地址与端口
```

## 从机器到可访问的资源

| 对象 | 用途 |
| --- | --- |
| Workspace | 隔离机器、资源、成员和访问权限。平台管理员与空间负责人承担不同职责。 |
| Node 与 Agent | Node 表示受管机器。Agent 主动建立控制连接，上报监听端口和容器证据。 |
| Resource 与 Placement | Resource 是用户查找和授权的对象。Placement 记录它在哪台机器运行及可以拨号的目标。 |
| Business | 用业务名称组织已有资源，便于查找，成员权限仍由 Workspace 管理。 |

## 一次连接

1. 用户在 Console 或 CLI 选择资源。Controller 校验身份、空间成员关系、访问策略和目标位置。
2. Controller 按机器覆盖、空间选择和部署默认值决定 Gateway，并通知 Agent 建立数据连接。
3. CLI 在本机回环地址监听。浏览器则使用资源独立域名和已启用的 HTTP Profile。网关承载用户与 Agent 的连接，Agent 只拨号到授权目标。
4. Controller 维护审计和会话生命周期。单实例重启会中断活动访问，用户可重新发起授权。

托管与自建使用同一套 Gateway。自建默认线路可省略 `official` 字段。运营者明确标记为官方的线路才执行按空间计数的小时启动次数与并发配额。[自建部署](docs/self-hosting.md) · [安全边界](SECURITY.zh-CN.md)
