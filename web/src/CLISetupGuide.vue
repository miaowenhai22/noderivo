<script setup lang="ts">
import { t } from './i18n'
import { ref } from 'vue'

defineProps<{ connectCommand?: string }>()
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
  <div class="first-use cli-setup">
    <div class="command-block cli-login">
      <div>
        <strong>{{ t('CLI 登录') }}</strong>
        <code>{{ loginCommand }}</code>
        <button type="button" class="link" @click="copy(loginCommand)">{{ copied === loginCommand ? t('已复制') : t('复制登录命令') }}</button>
      </div>
    </div>
    <p v-if="connectCommand">{{ t('首次使用、切换控制台或登录过期时，在终端用当前控制台地址登录。按提示输入用户名和密码。已登录可直接连接。') }}</p>
    <details>
      <summary>{{ t('安装 CLI') }} (macOS / Linux)</summary>
      <div class="command-block">
        <div><strong>{{ t('在本机终端运行') }}</strong><button type="button" class="link" @click="copy(installCommand)">{{ copied === installCommand ? t('已复制') : t('复制安装命令') }}</button></div>
        <code>{{ installCommand }}</code>
      </div>
      <p>{{ t('安装后运行') }} <code>noderivo version</code> {{ t('检查版本。') }}{{ t('然后用上方命令登录当前控制台。') }}</p>
    </details>
    <div v-if="connectCommand" class="command-block primary-command">
      <div>
        <strong>{{ t('建立连接') }}</strong>
        <button type="button" @click="copy(connectCommand)">{{ copied === connectCommand ? t('连接命令已复制') : t('复制连接命令') }}</button>
      </div>
      <code>{{ connectCommand }}</code>
    </div>
    <p v-if="copyError" role="alert">{{ t('复制失败，请手动选择命令。') }}</p>
  </div>
</template>
