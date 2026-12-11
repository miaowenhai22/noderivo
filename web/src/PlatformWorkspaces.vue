<script setup lang="ts">
import { displayMessage, t } from './i18n'
import { computed, onMounted, ref, watch } from 'vue'
import { api, type ManagedWorkspace, type UserIdentity } from './api'

const props = defineProps<{userId: string; users: UserIdentity[]}>()
const creating = defineModel<boolean>('creating')
const emit = defineEmits<{created: [id: string, owner: string]; changed: []; deleted: [id: string]}>()
const items = ref<ManagedWorkspace[]>([])
const loaded = ref(false)
const name = ref('')
const owner = ref(props.userId)
const requestId = ref(crypto.randomUUID())
const recoveryEnabled = ref(false)
const recovering = ref('')
const deleting = ref('')
const successor = ref('')
const reason = ref('')
const error = ref('')
const notice = ref('')
const busy = ref(false)
const activeUsers = computed(() => props.users.filter(u => u.status === 'active'))
watch([name, owner], () => { requestId.value = crypto.randomUUID() }, {flush:'sync'})
watch(creating, open => {
  if (open) { owner.value = props.userId; recovering.value = ''; name.value = ''; error.value = '' }
})
async function load() {
  error.value = ''
  try {
    const directory = await api.managedWorkspaces()
    items.value = directory.items
    loaded.value = true
    recoveryEnabled.value = directory.owner_recovery_enabled
  }
  catch (e) { error.value = (e as Error).message }
}
async function create() {
  if (busy.value || !name.value.trim()) return
  busy.value = true
  error.value = notice.value = ''
  try {
    const result = await api.createWorkspace(name.value.trim(), owner.value, requestId.value)
    notice.value = t('已创建“') + name.value.trim() + '”'
    emit('created', result.id, owner.value)
    name.value = ''
    await load()
  } catch (e) { error.value = (e as Error).message }
  finally { busy.value = false }
}
async function removeUnused(item: ManagedWorkspace) {
  if (busy.value || !item.can_delete || deleting.value !== item.id) return
  busy.value = true
  error.value = notice.value = ''
  try {
    await api.deleteUnusedWorkspace(item.id)
    notice.value = t('已删除“') + item.name + '”'
    emit('deleted', item.id)
  } catch (e) {
    await load()
    error.value = (e as Error).message
    return
  } finally { busy.value = false; deleting.value = '' }
  await load()
}
async function recover(item: ManagedWorkspace) {
  if (busy.value || !reason.value.trim() || !successor.value) return
  busy.value = true
  error.value = notice.value = ''
  try {
    await api.changeWorkspaceOwner(recovering.value, 'recover', successor.value, reason.value.trim(), item.owner_id)
    recovering.value = ''
    notice.value = t('负责人已更换，原负责人的本空间访问已撤销')
    await load()
    emit('changed')
  } catch (e) { error.value = (e as Error).message }
  finally { busy.value = false }
}
onMounted(load)
</script>
<template>
  <section class="card settings-card ws-panel">
    <div class="ws-heading"><h2>{{ t('空间目录') }}</h2>
      <button v-if="loaded && !creating" :disabled="busy" @click="creating = true">{{ t('新建工作空间') }}</button>
    </div>
    <p v-if="!loaded && !error" role="status">{{ t('正在读取空间目录…') }}</p>
    <p v-if="loaded && !items.length && !error && !creating" class="muted">{{ t('暂无工作空间') }}</p>
    <p v-if="notice" role="status">{{ displayMessage(notice) }}</p>
    <p v-if="error" class="error" role="alert">{{ displayMessage(error) }} <button class="link" @click="load">{{ t('刷新目录') }}</button></p>
    <form v-if="creating" class="ws-form" @submit.prevent="create">
      <label>{{ t('空间名称') }}<input v-model="name" required maxlength="100" :disabled="busy" /></label>
      <label>{{ t('空间负责人') }}<select :aria-label="t('空间负责人')" v-model="owner" :disabled="busy"><option v-for="u in activeUsers" :key="u.id" :value="u.id">{{ u.username }}</option></select></label>
      <button :disabled="busy || !name.trim() || !activeUsers.some(u => u.id === owner)">{{ t('创建工作空间') }}</button><button type="button" class="link" :disabled="busy" @click="creating = false">{{ t('取消') }}</button>
    </form>
    <div v-for="item in items" :key="item.id" class="ws-entry">
      <div class="ws-row"><div><strong>{{ item.name === 'Personal' ? item.owner_name + t(' 的工作空间') : item.name }}</strong>
          <small>{{ t('负责人') }} {{ item.owner_name }}{{ item.owner_status === 'disabled' ? t('（已停用）') : '' }}</small></div>
        <button v-if="recoveryEnabled && item.kind !== 'personal' && recovering !== item.id" class="link" :disabled="busy" @click="recovering = item.id; successor = reason = ''; creating = false">{{ t('恢复负责人') }}</button>
      </div>
        <button v-if="item.can_delete && deleting !== item.id" class="link danger" :disabled="busy" @click="deleting = item.id">{{ t('删除空空间') }}</button>
        <div v-if="item.can_delete && deleting === item.id" class="ws-form">
          <span>{{ t('永久删除「{0}」？', item.name) }}</span>
          <button class="danger-button" :disabled="busy" @click="removeUnused(item)">{{ t('确认删除') }}</button>
          <button class="link" :disabled="busy" @click="deleting = ''">{{ t('取消') }}</button>
        </div>
      <details><summary>{{ t('空间详情') }}</summary><small>Workspace ID · <code>{{ item.id }}</code></small>
      </details>
      <form v-if="recovering === item.id" class="ws-form" @submit.prevent="recover(item)">
        <p>{{ t('用于负责人离职等情况。确认后原负责人将失去此空间访问权限。当前启用的') }} {{ item.enabled_profiles }} {{ t('个网页入口将停用，现有网页连接将关闭。') }}</p>
        <label>{{ t('新负责人') }}<select v-model="successor" required><option value="" disabled>{{ t('选择账号') }}</option><option v-for="u in activeUsers.filter(u => u.id !== item.owner_id)" :key="u.id" :value="u.id">{{ u.username }}</option></select></label>
        <label>{{ t('恢复原因（空间成员可见）') }}<input v-model="reason" required maxlength="500" /></label>
        <button :disabled="busy || !successor || !reason.trim()">{{ t('确认更换') }}</button><button type="button" class="link" :disabled="busy" @click="recovering = ''">{{ t('取消') }}</button>
      </form>
    </div>
  </section>
</template>
