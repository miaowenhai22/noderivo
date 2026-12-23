# Agent 接入

适用于由当前源码构建的 Web。老版本镜像的下载目录可能只有 Linux amd64。自建控制端的宿主机要求和 Agent 的平台支持分别判断。

1. 在自己的 HTTPS 控制台进入「基础设施」，为目标机器创建独立节点。
2. 在目标机器交互终端执行该页面生成的安装命令。脚本从同一控制台下载对应架构的 Agent 和 SHA-256 校验文件。仅使用可信的控制台，摘要只能检查下载内容与该站提供的文件是否一致。
3. 看到提示后输入节点令牌，不要把令牌放进命令或聊天记录。等待节点上线并确认首次报告。单独验证目标资源的连通性。

| 系统 | 运行方式 |
| --- | --- |
| macOS Intel、Apple Silicon | 登录桌面的普通用户执行，无需 sudo。LaunchAgent 登录后运行，注销或睡眠时不可用 |
| Linux amd64、arm64 有 systemd | root 或 sudo 安装系统服务，使用 systemctl status noderivo-agent 查看 |
| Linux amd64、arm64 无 systemd | 普通用户安装后执行 ~/.noderivo-agent/run，需要常驻时由本机服务管理器启动 |

Mac 安装器对下载文件先验摘要，对未签名的 Intel 构建在本机做 ad hoc 签名，再验证签名并执行版本检查。这不会认证发布者，也不包含 Apple 公证。校验失败请停止安装，检查来源及版本。Mac 上报主机和网卡信息，暂不自动发现监听端口。托管升级仅适用于 Linux amd64 systemd，其余平台用新版向导重新安装。

用户级安装会在 ~/.noderivo-agent 保存令牌。每用户一个实例，重复安装将替换配置。在 Mac 上用以下命令检查或停止任务。停止后将 ~/Library/LaunchAgents/com.noderivo.agent.plist 移出该目录以防下次登录启动。永久移除时先在控制端撤销身份，再清理对应的本地凭据。

```sh
launchctl print "gui/$(id -u)/com.noderivo.agent"
launchctl bootout "gui/$(id -u)/com.noderivo.agent"
```

离线使用时，可在装有 Go、Apple 命令行工具并已缓存依赖的 Mac 上从仓库根目录执行 `scripts/package-agent-offline.sh`。核对 SHA256SUMS 后解压对应 tar.gz，执行 `./connect.sh --server https://console.example.org`，替换成自己的控制台地址。该入口只在前台运行。脚本生成的 pkg 供本地验证，未做正式签名和公证。
