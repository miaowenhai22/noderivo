<script setup lang="ts">
import { displayMessage, t } from './i18n'
import { ref } from 'vue'
import { api } from './api'

const props = defineProps<{ purpose: 'signup' | 'reset'; token: string }>()
const emit = defineEmits<{ close: [notice?: string, username?: string] }>()
const email = ref('')
const username = ref('')
const password = ref('')
const busy = ref(false)
const sent = ref(false)
const error = ref('')
async function submit() {
  if (busy.value) return
  error.value = ''
  busy.value = true
  try {
    if (!props.token) {
      await api.requestAccountEmail(props.purpose, email.value.trim())
      sent.value = true
    } else {
      await api.completeAccountEmail(props.purpose, props.token, username.value.trim(), password.value)
      emit('close', props.purpose === 'signup' ? t('账号已创建，请登录你的工作空间。') : t('密码已重设，请用新密码登录。'), username.value.trim())
    }
  } catch (cause) {
    error.value = cause instanceof Error ? cause.message : t('请求失败，请重试')
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <form class="login card" @submit.prevent="submit">
    <h1>{{ purpose === 'signup' ? t('创建账号') : t('找回密码') }}</h1>
    <template v-if="token">
      <label v-if="purpose === 'signup'">{{ t('用户名') }}<input v-model="username" autocomplete="username" required maxlength="100" /></label>
      <label>{{ t('新密码') }}<input v-model="password" type="password" autocomplete="new-password" required minlength="8" maxlength="72" /></label>
    </template>
    <p v-else-if="sent" role="status">{{ t('请查看 {0} 的收件箱。链接在 20 分钟内有效。', email) }}</p>
    <label v-else>{{ t('邮箱') }}<input v-model="email" type="email" autocomplete="email" required maxlength="254" /></label>
    <p v-if="error" role="alert" class="error">{{ displayMessage(error) }}</p>
    <button v-if="!sent" :disabled="busy">{{ busy ? t('正在提交…') : token ? (purpose === 'signup' ? t('完成注册') : t('保存新密码')) : t('发送验证邮件') }}</button>
    <button type="button" class="secondary" :disabled="busy" @click="emit('close')">{{ t('返回') }}</button>
  </form>
</template>
