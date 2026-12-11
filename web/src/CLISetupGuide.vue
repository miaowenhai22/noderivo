<script setup lang="ts">
import { t } from './i18n'
import { ref } from 'vue'

defineProps<{ summary: string }>()
const origin = import.meta.env.VITE_CLI_CONSOLE_ORIGIN || window.location.origin
const installCommand = `curl -fsSL ${origin}/install-cli.sh | sudo sh -s -- ${origin}`
const loginCommand = `noderivo login ${origin}`
const copied = ref('')
const copyError = ref(false)

async function copy(command: string) {
  copied.value = ''
  copyError.value = false
  try {
    await navigator.clipboard.writeText(command)
    copied.value = command
  } catch {
    copyError.value = true
  }
}
</script>

<template>
  <details class="first-use cli-setup">
    <summary>{{ summary }}</summary>
    <div class="command-block">
      <div><strong>{{ t('1. 在本机安装 CLI（macOS / Linux）') }}</strong><button type="button" class="link" @click="copy(installCommand)">{{ copied === installCommand ? t('已复制') : t('复制安装命令') }}</button></div>
      <code>{{ installCommand }}</code>
    </div>
    <p>{{ t('安装后运行') }} <code>noderivo version</code> {{ t('检查版本。') }}</p>
    <div class="command-block">
      <div><strong>{{ t('2. 登录当前控制台') }}</strong><button type="button" class="link" @click="copy(loginCommand)">{{ copied === loginCommand ? t('已复制') : t('复制登录命令') }}</button></div>
      <code>{{ loginCommand }}</code>
    </div>
    <p>{{ t('在终端输入控制台用户名和密码。已安装 CLI 或登录过期时，从登录这一步开始。') }}</p>
    <p v-if="copyError" role="alert">{{ t('复制失败，请手动选择命令。') }}</p>
  </details>
</template>
