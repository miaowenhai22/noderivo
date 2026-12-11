<script setup lang="ts">
import { displayMessage, t } from './i18n'
import { computed, onMounted, ref } from 'vue'
import { api, type NodeRecord, type WorkspaceAccess, type WorkspaceMember, type WorkspaceSettings } from './api'

const props = defineProps<{ workspace: WorkspaceAccess; nodes: NodeRecord[]; userId?: string }>()
const emit = defineEmits<{ renamed: [id: string, name: string]; ownershipChanged: [] }>()
const owner = computed(() => props.workspace.role === 'owner')
const section = ref<'members' | 'gateway'>('members')
const editingName = ref(false)
const name = ref('')
const nameSaving = ref(false)
const nameError = ref('')
const members = ref<WorkspaceMember[]>([])
const membersLoaded = ref(false)
const membersError = ref('')
const memberNotice = ref('')
const username = ref('')
const adding = ref(false)
const removing = ref('')
const memberSaving = ref(false)
const settings = ref<WorkspaceSettings>()
const gatewayError = ref('')
const gatewayNotice = ref('')
const gatewayEditor = ref<string | null>(null)
const gatewayDraft = ref('')
const gatewaySaving = ref(false)
const defaultOrigin = computed(() => settings.value?.preferences.default || settings.value?.inherited || '')
const nodeGroups = computed(() => {
  const specific: NodeRecord[] = [], inherited: NodeRecord[] = []
  for (const node of props.nodes) {
    const group = settings.value?.preferences.nodes[node.id] ? specific : inherited
    group.push(node)
  }
  return [{ key: 'default', title: t('空间默认网关'), items: [{ id: '', name: t('空间默认网关') }] }, { key: 'specific', title: t('单独指定'), items: specific }, { key: 'inherited', title: t('继承默认网关'), items: inherited }]
})
const inheritedOpen = ref(false)
function message(e: unknown) { return e instanceof Error ? e.message : t('请求失败，请重试') }
async function rename() {
  const value = name.value.trim()
  if (!owner.value || !value || nameSaving.value) return
  nameSaving.value = true
  nameError.value = ''
  try {
    await api.renameWorkspace(props.workspace.id, value)
    emit('renamed', props.workspace.id, value)
    editingName.value = false
  } catch (e) { nameError.value = message(e) }
  finally { nameSaving.value = false }
}
async function loadMembers() {
  membersError.value = ''
  try {
    members.value = (await api.workspaceMembers(props.workspace.id)).items
    membersLoaded.value = true
  } catch (e) { membersError.value = message(e) }
}
async function saveMember(member?: WorkspaceMember) {
  if (!membersLoaded.value || !owner.value || memberSaving.value || (!member && !username.value.trim())) return
  memberSaving.value = true
  membersError.value = memberNotice.value = ''
  try {
    if (member) {
      await api.removeWorkspaceMember(props.workspace.id, member.user_id)
      members.value = members.value.filter(item => item.user_id !== member.user_id)
      memberNotice.value = t('已移除 ') + member.username
      removing.value = ''
    } else {
      const added = await api.addWorkspaceMember(props.workspace.id, username.value.trim())
      members.value = [...members.value.filter(item => item.user_id !== added.user_id), added]
      username.value = ''
      adding.value = false
      memberNotice.value = t('已添加 ') + added.username
    }
  } catch (e) { membersError.value = message(e) }
  finally { memberSaving.value = false }
}
const successor = ref('')
async function handover(action: 'offer' | 'accept' | 'cancel') {
  if (memberSaving.value) return
  memberSaving.value = true
  membersError.value = memberNotice.value = ''
  try {
    await api.changeWorkspaceOwner(props.workspace.id, action, successor.value)
    successor.value = ''
    emit('ownershipChanged')
    await loadMembers()
    memberNotice.value = action === 'accept' ? t('已接任空间负责人') : action === 'cancel' ? t('已取消交接') : t('已提交，等待对方确认接任')
  } catch (e) { membersError.value = message(e) }
  finally { memberSaving.value = false }
}
async function loadSettings() {
  gatewayError.value = ''
  try { settings.value = await api.workspaceSettings(props.workspace.id) }
  catch (e) { gatewayError.value = message(e) }
}
function preference(node: string) {
  return (node ? settings.value?.preferences.nodes[node] : settings.value?.preferences.default) || ''
}
function gatewayLabel(origin: string) {
  if (!origin) return t('未配置')
  if (!settings.value?.gateways.includes(origin)) return t('已撤下 · ') + origin
  if (!settings.value.official) return origin
  return origin + (settings.value.official[origin] ? t(' · 官方额度') : t(' · 无商业配额'))
}
function editGateway(node: string) {
  gatewayEditor.value = node
  gatewayDraft.value = preference(node)
  gatewayNotice.value = gatewayError.value = ''
}
async function saveGateway() {
  const node = gatewayEditor.value, origin = gatewayDraft.value
  if (node === null || !settings.value || !owner.value || gatewaySaving.value) return
  gatewaySaving.value = true
  gatewayError.value = ''
  try {
    await api.setGateway(props.workspace.id, node, origin)
    if (node) settings.value.preferences.nodes[node] = origin
    else settings.value.preferences.default = origin
    gatewayEditor.value = null
    gatewayNotice.value = t('已保存，新连接按此设置接入')
  } catch (e) { gatewayError.value = message(e) }
  finally { gatewaySaving.value = false }
}
onMounted(() => { void loadMembers(); void loadSettings() })
</script>

<template>
  <section class="page-heading"><div>
    <div class="ws-context"><strong>{{ workspace.name }}</strong><span>{{ t('我的角色 ·') }} {{ owner ? t('空间负责人') : t('成员') }}</span>
      <button v-if="owner && !editingName" class="link" @click="name = workspace.name; nameError = ''; editingName = true">{{ t('修改名称') }}</button>
    </div>
    <form v-if="owner && editingName" class="ws-form" @submit.prevent="rename">
      <label>{{ t('Workspace 名称') }}<input v-model="name" maxlength="100" required /></label>
      <button :disabled="nameSaving || !name.trim() || name.trim() === workspace.name">{{ t('保存名称') }}</button>
      <button type="button" class="link" :disabled="nameSaving" @click="editingName = false">{{ t('取消') }}</button>
      <span v-if="nameError" class="error" role="alert">{{ displayMessage(nameError) }}</span>
    </form>
  </div></section>
  <div class="resource-access-filters" role="group" :aria-label="t('Workspace 管理内容')">
    <button :class="{ active: section === 'members' }" :aria-pressed="section === 'members'" @click="section = 'members'">{{ t('成员') }}</button>
    <button :class="{ active: section === 'gateway' }" :aria-pressed="section === 'gateway'" @click="section = 'gateway'">{{ t('接入网关') }}</button>
  </div>
  <section v-if="section === 'members'" class="card settings-card ws-panel">
    <div class="ws-heading"><h2>{{ t('空间成员') }} <small v-if="membersLoaded">{{ members.length }} {{ t('人') }}</small></h2>
      <button v-if="owner && membersLoaded && !adding" class="secondary" :disabled="memberSaving" @click="adding = true; membersError = memberNotice = ''">{{ t('添加成员') }}</button>
    </div>
    <p class="muted">{{ t('空间负责人维护成员、资源和网关。成员可查看空间资源，使用已授权的连接方式。') }}</p>
    <form v-if="adding && owner" class="ws-form" @submit.prevent="saveMember()">
      <label>{{ t('已有账号的用户名') }}<input v-model="username" required maxlength="100" autocomplete="off" /></label>
      <button :disabled="memberSaving || !username.trim()">{{ t('确认添加') }}</button>
      <button type="button" class="link" :disabled="memberSaving" @click="adding = false; username = ''; membersError = ''">{{ t('取消') }}</button>
    </form>
    <p v-if="membersError" class="error" role="alert">{{ displayMessage(membersError) }} <button v-if="!membersLoaded" class="link" @click="loadMembers">{{ t('重试') }}</button></p>
    <p v-else-if="!membersLoaded" role="status">{{ t('正在读取成员…') }}</p>
    <p v-if="memberNotice" role="status">{{ displayMessage(memberNotice) }}</p>
    <div v-for="member in members" :key="member.user_id" class="ws-row">
      <div><strong>{{ member.username }}</strong><small>{{ member.role === 'owner' ? t('空间负责人') : t('成员') }}{{ member.user_id === userId ? t(' · 我') : '' }}</small></div>
      <div v-if="owner && member.role === 'member'" class="ws-actions">
        <template v-if="removing === member.user_id">
          <span>{{ t('移除后将失去本空间访问权限。') }}</span>
          <button class="secondary" :disabled="memberSaving" @click="saveMember(member)">{{ t('确认移除') }}</button>
          <button class="link" :disabled="memberSaving" @click="removing = ''">{{ t('取消') }}</button>
        </template>
        <button v-else class="link danger" :disabled="memberSaving" @click="removing = member.user_id; membersError = memberNotice = ''">{{ t('移除') }}</button>
      </div>
    </div>
    <p v-if="workspace.last_recovery">{{ t('最近一次平台恢复 ·') }} {{ workspace.last_recovery }}</p>
    <p v-if="owner && workspace.kind === 'personal'" class="muted">{{ t('当前 Controller 版本尚不支持此空间直接转移负责人。') }}</p>
    <p v-if="owner && workspace.kind !== 'personal' && membersLoaded && !members.some(m => m.role === 'member')" class="muted">{{ t('需要转移负责人时，请先将接收人添加为成员。') }}</p>
    <p v-if="owner && workspace.kind !== 'personal' && members.some(m => m.role === 'member')" class="muted">{{ t('接任后，原负责人保留成员权限，当前启用的') }} {{ workspace.enabled_profiles }} {{ t('个网页入口将停用，需由新负责人重新确认。') }}</p>
    <form v-if="owner && workspace.kind !== 'personal' && membersLoaded && members.some(m => m.role === 'member')" class="ws-form" @submit.prevent="handover('offer')">
      <label>{{ t('转移负责人') }}<select v-model="successor" required><option value="" disabled>{{ t('选择空间成员') }}</option><option v-for="m in members.filter(m => m.role === 'member')" :key="m.user_id" :value="m.user_id">{{ m.username }}</option></select></label>
      <button :disabled="memberSaving || !successor">{{ t('发起转移') }}</button>
    </form>
    <p v-if="workspace.next_owner_id">{{ t('等待') }} {{ members.find(m => m.user_id === workspace.next_owner_id)?.username || t('接收人') }} {{ t('接任。接任时将停用当前启用的') }} {{ workspace.enabled_profiles }} {{ t('个网页入口，并关闭本空间网页连接。') }}
      <button v-if="owner" class="link" :disabled="memberSaving" @click="handover('cancel')">{{ t('取消交接') }}</button>
      <button v-if="workspace.next_owner_id === userId" :disabled="memberSaving" @click="handover('accept')">{{ t('确认接任') }}</button>
    </p>
  </section>
  <section v-else class="card settings-card ws-panel">
    <h2>{{ t('接入网关') }}</h2><p class="muted">{{ t('浏览器和 CLI 按目标机器选择网关。修改后对新连接生效。') }}</p>
    <p v-if="gatewayError" class="error" role="alert">{{ displayMessage(gatewayError) }} <button v-if="!settings" class="link" @click="loadSettings">{{ t('重试') }}</button></p>
    <p v-if="gatewayNotice" role="status">{{ displayMessage(gatewayNotice) }}</p>
    <p v-if="!settings && !gatewayError" role="status">{{ t('正在读取网关设置…') }}</p>
    <template v-if="settings">
      <template v-for="group in nodeGroups" :key="group.key">
        <template v-if="group.items.length">
          <h3 v-if="group.key === 'specific'">{{ t('单独指定') }} <small>{{ group.items.length }} {{ t('台') }}</small></h3>
          <button v-if="group.key === 'inherited'" class="ws-disclosure" :aria-expanded="inheritedOpen" @click="inheritedOpen = !inheritedOpen">{{ inheritedOpen ? '▾' : '▸' }} {{ group.title }}（{{ group.items.length }} {{ t('台）') }}</button>
          <template v-if="group.key !== 'inherited' || inheritedOpen">
            <div v-for="row in group.items" :key="row.id" :class="['ws-entry', { 'ws-default': !row.id }]">
              <div class="ws-row">
                <div><strong>{{ row.name }}</strong><small><template v-if="!row.id">{{ settings.preferences.default ? t('空间指定') : t('继承部署默认') }} · </template>{{ gatewayLabel(preference(row.id) || defaultOrigin) }}</small></div>
                <button v-if="owner && gatewayEditor !== row.id" class="link" :disabled="gatewaySaving" @click="editGateway(row.id)">{{ row.id ? t('更改网关') : t('修改默认网关') }}</button>
              </div>
              <form v-if="owner && gatewayEditor === row.id" class="ws-form" @submit.prevent="saveGateway">
                <label>{{ row.id ? row.name + t('的接入网关') : t('默认接入网关') }}<select v-model="gatewayDraft" :disabled="gatewaySaving">
                  <option value="">{{ row.id ? t('继承空间默认 · ') + gatewayLabel(defaultOrigin) : t('继承部署默认 · ') + gatewayLabel(settings.inherited) }}</option>
                  <option v-if="preference(row.id) && !settings.gateways.includes(preference(row.id))" :value="preference(row.id)" disabled>{{ gatewayLabel(preference(row.id)) }}</option>
                  <option v-for="origin in settings.gateways" :key="origin" :value="origin">{{ gatewayLabel(origin) }}</option>
                </select></label>
                <button :disabled="gatewaySaving || gatewayDraft === preference(row.id)">{{ t('保存网关') }}</button>
                <button type="button" class="link" :disabled="gatewaySaving" @click="gatewayEditor = null; gatewayError = ''">{{ t('取消') }}</button>
              </form>
            </div>
          </template>
        </template>
      </template>
      <p v-if="!nodes.length" class="muted">{{ t('接入第一台机器后，可为它单独指定网关。') }}</p>
    </template>
  </section>
</template>
