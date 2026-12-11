<script setup lang="ts">
import { locale, setLocale } from './i18n'

defineProps<{ inMenu?: boolean }>()

const languages = [
  { code: 'zh-CN', name: '简体中文' },
  { code: 'en', name: 'English' },
] as const

function selectLanguage(event: Event) {
  const code = (event.target as HTMLSelectElement).value
  if (code === 'zh-CN' || code === 'en') setLocale(code)
}
</script>

<template>
  <label v-if="inMenu" class="menu-language">
    <span><span lang="zh-CN">语言</span> / <span lang="en">Language</span></span>
    <select :value="locale" @change="selectLanguage">
      <option v-for="language in languages" :key="language.code" :value="language.code" :lang="language.code">{{ language.name }}</option>
    </select>
  </label>
  <div v-else class="auth-languages" role="group" aria-label="语言 / Language">
    <template v-for="(language, index) in languages" :key="language.code">
      <span v-if="index" aria-hidden="true">·</span>
      <button type="button" :lang="language.code" :aria-pressed="locale === language.code"
        @click="setLocale(language.code)">{{ language.name }}</button>
    </template>
  </div>
</template>

<style scoped>
.auth-languages { display: flex; align-items: center; gap: 8px; margin-top: 8px; color: var(--muted, #53685c); }
.auth-languages button { padding: 8px 2px; color: inherit; background: transparent; font-size: 13px; font-weight: 400; }
.auth-languages button[aria-pressed="true"] { font-weight: 700; }
.auth-languages button:hover { color: inherit; background: transparent; text-decoration: underline; }
.menu-language { display: flex; align-items: center; justify-content: space-between; gap: 12px; margin: 0; padding: 8px 15px; white-space: nowrap; }
.menu-language select { width: auto; margin: 0; padding: 5px; font-size: 13px; }
.menu-language select:focus-visible { outline: 2px solid currentColor; }
</style>
