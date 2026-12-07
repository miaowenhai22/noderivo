<script setup>
import DefaultTheme from 'vitepress/theme'
import { useData } from 'vitepress'
import { computed } from 'vue'

const { lang, theme } = useData()
const chinese = computed(() => lang.value === 'zh-CN')
</script>

<template>
  <DefaultTheme.Layout>
    <template #doc-after>
      <footer class="product-footer">
        <a class="product-brand" :href="theme.home"><img src="/logo.svg" alt="" width="24" height="24">NodeRivo</a>
        <nav :aria-label="chinese ? '页脚' : 'Footer'">
          <a :href="theme.home">{{ chinese ? '官网' : 'Website' }}</a>
          <a href="https://github.com/miaowenhai22/noderivo">GitHub</a>
          <a :href="theme.home + 'privacy/'">{{ chinese ? '隐私' : 'Privacy' }}</a>
          <a :href="theme.home + 'terms/'">{{ chinese ? '条款' : 'Terms' }}</a>
          <a :href="theme.home + 'contact/'">{{ chinese ? '联系' : 'Contact' }}</a>
        </nav>
      </footer>
    </template>
  </DefaultTheme.Layout>
</template>
