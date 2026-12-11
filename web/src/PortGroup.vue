<script setup lang="ts">
import { t } from './i18n'
import type { ComponentRecord } from './api'

defineProps<{
  group: { name: string; items: ComponentRecord[]; total: number; host: boolean }
  expanded?: boolean
  statusLabel: (item: ComponentRecord) => string
}>()

function shortName(name: string) {
  return name.replace(/(\.\d+)\.[a-z0-9]{25}$/, '$1')
}

function statusSummary(items: ComponentRecord[], label: (item: ComponentRecord) => string) {
  const counts = new Map<string, number>()
  for (const item of items) counts.set(label(item), (counts.get(label(item)) || 0) + 1)
  return [...counts].map(([status, count]) => count + t(' 个') + status).join(' · ')
}
</script>

<template>
  <details v-if="group.host || group.total > 1" class="port-group" :open="expanded">
    <summary><strong :title="group.name">{{ shortName(group.name) }}</strong><small>{{ group.items.length < group.total ? t('匹配 ') + group.items.length + ' / ' : '' }}{{ group.total }} {{ t('个入口 ·') }} {{ statusSummary(group.items, statusLabel) }}</small></summary>
    <small v-if="shortName(group.name) !== group.name" class="port-instance">{{ group.name }}</small>
    <slot v-for="item in group.items" :key="item.id" :resource="item" :grouped="true" />
  </details>
  <slot v-else :resource="group.items[0]" :grouped="false" />
</template>
