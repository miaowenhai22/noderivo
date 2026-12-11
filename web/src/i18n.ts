import { ref } from 'vue'
import english from './en.json'

type Locale = 'zh-CN' | 'en'
const preferenceKey = 'noderivo.console.language'

function initialLocale(): Locale {
  try {
    const saved = localStorage.getItem(preferenceKey)
    if (saved === 'en' || saved === 'zh-CN') return saved
  } catch { /* Browser storage may be unavailable. */ }
  for (const language of navigator.languages ?? [navigator.language]) {
    if (/^zh(?:-|$)/i.test(language)) return 'zh-CN'
    if (/^en(?:-|$)/i.test(language)) return 'en'
  }
  return 'zh-CN'
}

export const locale = ref<Locale>(initialLocale())
document.documentElement.lang = locale.value

export function setLocale(next: Locale) {
  locale.value = next
  document.documentElement.lang = next
  try { localStorage.setItem(preferenceKey, next) } catch { /* Keep the in-memory selection. */ }
}

export function t(message: keyof typeof english, ...values: unknown[]): string {
  const pattern = locale.value === 'en' ? english[message] : message
  return values.length ? pattern.replace(/\{(\d+)\}/g, (_, index) => String(values[Number(index)])) : pattern
}

// Controller versions can return either language. Translate only known messages
// at their display sites so identifiers, user input, and API payloads stay intact.
const chineseByEnglish = new Map(Object.entries(english).map(([zh, en]) => [en, zh]))

export function displayMessage(value: string): string {
  if (locale.value === 'zh-CN') return chineseByEnglish.get(value) ?? value
  return Object.hasOwn(english, value) ? english[value as keyof typeof english] : value
}
