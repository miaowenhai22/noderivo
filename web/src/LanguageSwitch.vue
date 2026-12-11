<script setup lang="ts">
import { locale, setLocale } from './i18n'

defineProps<{ inMenu?: boolean }>()

const languages = [
  { code: 'zh-CN', name: '简体中文' },
  { code: 'en', name: 'English' },
] as const
</script>

<template>
  <div v-if="inMenu" class="menu-language" role="group" aria-label="语言 / Language">
    <small><span lang="zh-CN">语言</span> / <span lang="en">Language</span></small>
    <div class="language-options">
      <button v-for="language in languages" :key="language.code" type="button" :lang="language.code"
        :aria-pressed="locale === language.code" @click="setLocale(language.code)">
        <span class="language-check" aria-hidden="true">{{ locale === language.code ? '✓' : '' }}</span>{{ language.name }}
      </button>
    </div>
  </div>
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
.menu-language { padding: 8px 10px; }
.menu-language small { display: block; margin: 0 5px 4px; color: var(--muted, #627168); }
.language-options { display: flex; gap: 4px; }
.language-options button { display: inline-flex; align-items: center; gap: 3px; min-height: 40px; padding: 6px 8px; white-space: nowrap; font-size: 14px; font-weight: 400; }
.language-options button[aria-pressed="true"] { background: var(--surface-hover, #edf5f0); font-weight: 700; }
.language-options button:focus-visible { outline: 2px solid currentColor; outline-offset: -2px; }
.language-check { width: 1em; }
</style>
