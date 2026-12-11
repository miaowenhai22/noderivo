<script setup lang="ts">
import { displayMessage, t } from './i18n'
import { ref } from 'vue'
import { api } from './api'

defineProps<{ status: Awaited<ReturnType<typeof api.recoveryEmail>> | null; enabled: boolean; loadError: string }>()
const emit = defineEmits<{ refresh: [] }>()
const email = ref('')
const password = ref('')
const sentTo = ref('')
const code = ref('')
const busy = ref(false)
const error = ref('')
const notice = ref('')

async function submit() {
  if (busy.value) return
  busy.value = true
  error.value = notice.value = ''
  try {
    if (sentTo.value) {
      await api.confirmRecoveryEmail(code.value)
      sentTo.value = code.value = email.value = ''
      notice.value = t('恢复邮箱已验证。')
      emit('refresh')
    } else {
      await api.requestRecoveryEmail(email.value, password.value)
      sentTo.value = email.value
    }
  } catch (cause) { error.value = cause instanceof Error ? cause.message : t('请重试') }
  finally { password.value = ''; busy.value = false }
}
</script>

<template>
  <article class="card settings-card">
    <h2>{{ t('密码恢复邮箱') }}</h2>
    <p v-if="loadError" role="alert">{{ displayMessage(loadError) }} <button class="link" @click="emit('refresh')">{{ t('重新读取') }}</button></p>
    <p v-else-if="!status">{{ t('正在读取…') }}</p>
    <template v-else>
      <p>{{ status.verified_email || t('尚未绑定已验证的邮箱') }}</p>
      <p v-if="!enabled" class="muted">{{ t('平台邮件服务尚未启用。') }}</p>
      <p v-if="status.required && !status.verified_email">{{ t('管理平台用户和空间前，请先验证恢复邮箱。') }}</p>
      <details v-if="enabled">
        <summary>{{ status.verified_email ? t('更换恢复邮箱') : t('绑定恢复邮箱') }}</summary>
        <form @submit.prevent="submit">
          <template v-if="sentTo">
            <label>{{ t('发送至 {0} 的验证码', sentTo) }}<input v-model.trim="code" autocomplete="one-time-code" required /></label>
            <small>{{ t('20 分钟内有效。请从邮件中复制验证码。') }}</small>
            <button type="button" class="link" :disabled="busy" @click="sentTo = code = error = ''">{{ t('重新发送或更换地址') }}</button>
          </template>
          <template v-else>
            <label>{{ t('恢复邮箱') }}<input v-model.trim="email" type="email" autocomplete="email" maxlength="254" required /></label>
            <label>{{ t('当前登录密码') }}<input v-model="password" type="password" autocomplete="current-password" required /></label>
          </template>
          <button :disabled="busy">{{ busy ? t('正在提交…') : sentTo ? t('确认绑定') : t('发送验证码') }}</button>
        </form>
      </details>
    </template>
    <p v-if="error" role="alert" class="error">{{ displayMessage(error) }}</p>
    <p v-if="notice" role="status">{{ displayMessage(notice) }}</p>
  </article>
</template>
