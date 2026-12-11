# 开发与贡献

[English](CONTRIBUTING.md) | 简体中文

使用 Go 1.25、Node.js 22 和 Python 3。在独立工作区运行与修改范围对应的检查。

| 范围 | 命令 |
| --- | --- |
| Go 服务、Agent 和 CLI | 仓库根目录执行 `go test ./...`、`go vet ./...` |
| 数据库与访问控制 | 将 `NODERIVO_TEST_DATABASE_URL` 指向独立 PostgreSQL 测试实例，再运行 Go 测试；使用含主机及端口的 URL，用户需有 CREATEDB 且为非超级用户 |
| Web | 在 `web/` 运行 `npm ci` 和 `npm run build` |
| Agent 安装器 | 仓库根目录执行 `python3 scripts/test-install-agent.py` |

提交变更时请说明受影响组件、预期行为及验证结果。测试夹具使用虚构节点、示例域名与文档用途的地址。复现与安全问题请参阅 [SECURITY.md](SECURITY.zh-CN.md)。

提交贡献前，请确认你有权按本项目的 AGPL-3.0-only 条款分发所提交的内容。引用第三方代码时请保留其版权及许可声明。

官方文档直接使用仓库的 Markdown 原文。在 `site/` 中用 Node.js 22 执行 `npm ci`、`npm run build` 和 `npm run preview` 可查看静态站。修改页面或示例时，同时检查侧栏、跨页链接和命令可执行性。
