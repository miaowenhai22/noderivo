import { redirectToPreferredLanguage } from './preferred-language.mjs'
import { defineConfig } from 'vitepress'
import { mkdirSync, copyFileSync, readFileSync, writeFileSync, rmSync } from 'node:fs'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

const site = fileURLToPath(new URL('../', import.meta.url))
const pages = [
  ['README.md', '首页', 'Overview'],
  ['docs/hosted.md', '在线试用', 'Try NodeRivo online'],
  ['docs/console.md', '使用控制台', 'Use the console'],
  ['docs/quickstart.md', '自建快速开始', 'Local quickstart'],
  ['docs/self-hosting.md', '自建部署', 'Self-hosting'],
  ['docs/agent-install.md', '安装 Agent', 'Install the Agent'],
  ['ARCHITECTURE.md', '系统架构', 'Architecture'],
  ['docs/faq.md', '常见问题', 'FAQ'],
  ['docs/troubleshooting.md', '故障排查', 'Troubleshooting'],
  ['SECURITY.md', '安全边界', 'Security'],
  ['CONTRIBUTING.md', '参与贡献', 'Contributing']
]
const sourceDir = resolve(site, '.pages')
rmSync(sourceDir, { recursive: true, force: true })
const locales = {}
// The public repository uses root-level English references and paired guide directories.
function sourceFile(file, language) {
  if (file.startsWith('docs/')) return language === 'zh' ? file : 'en/' + file
  return language === 'zh' ? file.replace('.md', '.zh-CN.md') : file
}

const routes = new Map()
for (const language of ['en', 'zh']) {
  for (const [file] of pages) {
    routes.set(resolve(site, '..', sourceFile(file, language)),
      '/' + language + '/' + (file === 'README.md' ? '' : file.replace(/\.md$/, '')))
  }
}
for (const language of ['en', 'zh']) {
  const chinese = language === 'zh'
  const sidebar = []
  for (const [file, zh, en] of pages) {
    const name = file === 'README.md' ? 'index.md' : file
    const target = resolve(sourceDir, language, name)
    mkdirSync(dirname(target), { recursive: true })
    const source = resolve(site, '..', sourceFile(file, language))
    const markdown = readFileSync(source, 'utf8')
      .replace(/\]\(([^():#\s]+\.md)(#[^)]*)?\)/g, (link, path, anchor) => {
        const route = routes.get(resolve(dirname(source), path))
        return route ? '](' + route + (anchor || '') + ')' : link
      })
      .replaceAll('](https://docs.noderivo.com/', '](/')
    writeFileSync(target, markdown)
    if (file === 'README.md') {
      const screenshot = 'resource-list-' + language + '.png'
      mkdirSync(resolve(dirname(target), 'media'), { recursive: true })
      copyFileSync(resolve(site, '../media', screenshot), resolve(dirname(target), 'media', screenshot))
    }
    sidebar.push({ text: chinese ? zh : en, link: '/' + language + '/' + (name === 'index.md' ? '' : name.replace(/\.md$/, '')) })
  }
  const home = new URL(chinese ? '/zh-CN/' : '/', process.env.NODERIVO_WEBSITE_ORIGIN || 'https://noderivo.com').href
  locales[language] = {
    label: chinese ? '简体中文' : 'English',
    lang: chinese ? 'zh-CN' : 'en',
    title: chinese ? 'NodeRivo 官方文档' : 'NodeRivo Documentation',
    themeConfig: {
      sidebar, home, logoLink: home,
      nav: [
        { text: chinese ? '产品' : 'Product', link: home + '#features', target: '_self' },
        { text: chinese ? '文档' : 'Docs', link: '/' + language + '/', activeMatch: '^/' + language + '/' },
        { text: 'GitHub', link: 'https://github.com/miaowenhai22/noderivo' },
        { text: chinese ? '控制台' : 'Console', link: 'https://console.noderivo.com/', target: '_self' }
      ],
      outlineTitle: chinese ? '本页目录' : 'On this page',
      docFooter: { prev: chinese ? '上一页' : 'Previous', next: chinese ? '下一页' : 'Next' }
    }
  }
}

copyFileSync(resolve(site, 'index.md'), resolve(sourceDir, 'index.md'))
mkdirSync(resolve(sourceDir, 'public'))
copyFileSync(resolve(site, '.vitepress/theme/logo.svg'), resolve(sourceDir, 'public', 'logo.svg'))
copyFileSync(resolve(site, '..', 'LICENSE'), resolve(sourceDir, 'public', 'LICENSE.txt'))

export default defineConfig({
  title: 'NodeRivo Documentation', lang: 'en', locales, srcDir: sourceDir,
  outDir: resolve(site, 'dist'),
  transformHtml(html, _id, { page }) {
    if (page === 'index.md') {
      return html.replace('<head>', () => '<head><script>(' + redirectToPreferredLanguage.toString() + ')()</script>')
    }
  },
  sitemap: { hostname: 'https://docs.noderivo.com' },
  themeConfig: {
    home: locales.en.themeConfig.home,
    siteTitle: 'NodeRivo', logo: '/logo.svg',
    search: {
      provider: 'local',
      options: {
        miniSearch: {
          options: {
            tokenize: (text) => Array.from(
              new Intl.Segmenter('zh', { granularity: 'word' }).segment(text),
              word => word.isWordLike ? word.segment : ''
            ).filter(Boolean)
          }
        },
        locales: {
          zh: { translations: { button: { buttonText: '搜索文档', buttonAriaLabel: '搜索文档' }, modal: { noResultsText: '未找到结果', resetButtonTitle: '清除搜索' } } }
        }
      }
    }
  }
})
