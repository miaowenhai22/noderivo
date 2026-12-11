<script setup lang="ts">
import { t } from './i18n'
import type { WorkspaceAccess } from './api'
defineProps<{ items: WorkspaceAccess[]; active: WorkspaceAccess | null; busy: boolean; admin: boolean }>()
const selected = defineModel<string>({required: true})
defineEmits<{change: []}>()
</script>

<template>
  <div v-if="active" class="space-context">
    <select v-if="items.length > 1" v-model="selected" :aria-label="t('工作空间')" :disabled="busy" @change="$emit('change')">
      <option v-for="space in items" :key="space.id" :value="space.id">{{ space.name }} · {{ space.role === 'owner' ? t('我管理') : t('成员') }}</option>
      <option v-if="admin" value="create">{{ t('＋ 新建工作空间') }}</option>
    </select>
    <span v-else :title="active.name">{{ active.name }}</span>
  </div>
</template>
