<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { api, type MailSettings } from './api'

const emit = defineEmits<{ options: [value: { signup: boolean; recovery: boolean }] }>()
const state = ref<MailSettings>()
const form = ref({ implicit_tls: false, host: '', port: 587, from: '', user: '', password: '' })
const saved = ref('')
const dirty = computed(() => JSON.stringify(form.value) !== saved.value)
const recipient = ref('')
const busy = ref(false)
const error = ref('')
const notice = ref('')
function show(s: MailSettings) {
  state.value = s
  const route = s.draft ?? s.active
  if (route) form.value = { implicit_tls: route.implicit_tls ?? false, host: route.host, port: route.port, from: route.from, user: route.user, password: '' }
  saved.value = JSON.stringify(form.value)
  emit('options', { signup: s.signup, recovery: !!s.active })
}
async function load() {
  error.value = ''
  try { show(await api.platformMail()) } catch (e) { error.value = String(e instanceof Error ? e.message : e) }
}
onMounted(load)
function presetPort() {
  form.value.port = form.value.implicit_tls ? 465 : 587
}
async function submit(action: 'draft' | 'test' | 'activate' | 'signup') {
  if (!state.value || busy.value) return
  busy.value = true; error.value = ''; notice.value = ''
  try {
    const body = action === 'draft' ? form.value : action === 'test' ? { recipient: recipient.value } : action === 'signup' ? { enabled: !state.value.signup } : {}
    const s = await api.updateMail(action, { ...body, revision: state.value.revision })
    show(s)
    notice.value = action === 'draft' ? '草稿已保存，可发送测试邮件。' : action === 'activate' ? '邮件配置已生效。' : action === 'signup' ? '注册策略已更新。' : ''
  } catch (e) { error.value = e instanceof Error ? e.message : '请求失败' }
  finally { busy.value = false }
}
</script>

<template>
  <section class="settings-grid">
    <article class="card settings-card">
      <h2>当前邮件服务</h2>
      <template v-if="state">
        <p>{{ state.source }}<template v-if="state.active"> · {{ state.active.from }}</template></p>
        <p v-if="state.active" class="muted">{{ state.active.host }}:{{ state.active.port }} · {{ state.active.implicit_tls ? 'SSL/TLS 直连' : 'STARTTLS' }} · {{ state.active.has_password ? '已设置凭据' : '无认证' }}</p>
        <p>公开注册{{ state.signup ? '已开启' : '已关闭' }} · 邮箱找回{{ state.active ? '已启用' : '未配置' }}</p>
        <button class="secondary" :disabled="busy || dirty || (!state.signup && !state.active)" @click="submit('signup')">{{ state.signup ? '关闭公开注册' : '开放公开注册' }}</button>
      </template>
      <p v-else-if="!error">正在读取邮件设置…</p>
      <p v-if="error" class="error" role="alert">{{ error }} <button class="link" :disabled="busy" @click="load">重新载入</button></p>
      <p v-if="notice" role="status">{{ notice }}</p>
    </article>
    <article v-if="state" class="card settings-card">
      <h2>配置发信服务</h2>
      <p v-if="!state.key_ready" class="error">请在 Controller 部署环境设置 NODERIVO_MAIL_MASTER_KEY 后重启，再保存草稿。</p>
      <form @submit.prevent="submit('draft')">
        <label>SMTP 主机<input v-model.trim="form.host" required placeholder="smtp.example.com" /></label>
        <label class="mail-tls"><input v-model="form.implicit_tls" type="checkbox" @change="presetPort" /> 使用 SSL/TLS 直连</label>
        <small>{{ form.implicit_tls ? '先建立 TLS 连接，再登录 SMTP 服务。' : '使用 STARTTLS 升级连接后再登录。' }}</small>
        <label>端口<input v-model.number="form.port" type="number" min="1" max="65535" required /></label>
        <label>发件地址<input v-model.trim="form.from" type="email" required /></label>
        <label>SMTP 用户名（可选）<input v-model.trim="form.user" autocomplete="off" /></label>
        <label>SMTP 密码<input v-model="form.password" type="password" autocomplete="new-password" :placeholder="(state.draft ?? state.active)?.has_password ? '已设置，留空保留原密码' : '输入 SMTP 专用密码'" /></label>
        <small v-if="(state.draft ?? state.active)?.has_password">更换主机、端口或用户名后，需重新填写密码。</small>
        <button :disabled="busy || !state.key_ready">保存草稿</button>
      </form>
    </article>
    <article v-if="state?.draft" class="card settings-card">
      <h2>测试并启用草稿</h2>
      <p>{{ state.draft.from }} · {{ state.draft.host }}:{{ state.draft.port }} · {{ state.draft.implicit_tls ? 'SSL/TLS 直连' : 'STARTTLS' }}</p>
      <p v-if="dirty" class="muted">请先保存表单修改，再测试或启用。</p>
      <form @submit.prevent="submit('test')">
        <label>测试收件地址<input v-model.trim="recipient" type="email" required /></label>
        <button class="secondary" :disabled="busy || dirty">发送测试邮件</button>
      </form>
      <p v-if="state.tested_at" role="status">{{ new Date(state.tested_at).toLocaleString() }} · {{ state.test_result === 'accepted' ? 'SMTP 已接受，请检查收件箱' : state.test_result }}</p>
      <button :disabled="busy || dirty || state.test_result !== 'accepted'" @click="submit('activate')">已收到邮件，启用此配置</button>
    </article>
    <p v-else-if="state?.tested_at" class="muted">最近试发 · {{ new Date(state.tested_at).toLocaleString() }} · {{ state.test_result === 'accepted' ? 'SMTP 已接受' : state.test_result }}</p>
  </section>
</template>

<style scoped>
label.mail-tls { display: flex; align-items: center; gap: .5rem; }
.mail-tls input { width: auto; }
</style>
