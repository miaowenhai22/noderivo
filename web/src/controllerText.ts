import { displayMessage, locale } from './i18n'
import english from './en.json'

// Older controllers return formatted descriptions instead of message IDs.
// Match complete, known formats and leave their variable data untouched.
const formats = [
  '发现 PostgreSQL 服务 {0}',
  '发现 {0} 个业务 Compose 项目',
  '反向代理容器 {0} 正在运行',
  '网络组件 {0} 正在运行',
  '监控组件 {0} 正在运行',
  'systemd 服务 {0} 正在运行',
  '反向代理服务 {0} 正在运行',
  '网络服务 {0} 正在运行',
  'Noderivo 控制服务 {0} 正在运行',
  '监控服务 {0} 正在运行',
  '存在 {0} 个公网发布端口',
  '运行 {0} 个容器',
  '运行 {0} 个 Compose 项目',
  '登记了 {0} 个可连接服务',
  '对外提供 {0}',
  '{0} 直接提供内容',
  '{0} 个容器',
  '{0} 访问目标已停止',
  '节点 {0} 已离线',
  '内存使用率为 {0}%',
  '磁盘 {0} 使用率为 {1}%',
  'Docker 采集失败：{0}',
  '容器 {0} 不健康',
  '容器 {0} 状态异常（{1}）',
  'Swarm 服务 {0} 有 {1}/{2} 个副本运行中',
] as const

function matcher(pattern: string) {
  const fragments = pattern.split(/\{\d+\}/).map(part => part.replace(/[.*+?^${}()|[\]\\]/g, '\\$&'))
  return new RegExp('^' + fragments.join('(.+?)') + '$')
}

const descriptions = formats.map(zh => ({
  zh, en: english[zh], chinese: matcher(zh), english: matcher(english[zh]),
}))

export function controllerText(value: string): string {
  const toEnglish = locale.value === 'en'
  for (const description of descriptions) {
    const match = (toEnglish ? description.chinese : description.english).exec(value)
    if (match) {
      const pattern = toEnglish ? description.en : description.zh
      return pattern.replace(/\{(\d+)\}/g, (_, index) => match[Number(index) + 1])
    }
  }
  return displayMessage(value)
}
