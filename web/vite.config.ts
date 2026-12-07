import { defineConfig, loadEnv } from 'vite'
import vue from '@vitejs/plugin-vue'

export default defineConfig(({ mode, command }) => {
  const env = loadEnv(mode, '.', 'NODERIVO_DEV_')
  const target = env.NODERIVO_DEV_API_ORIGIN || 'http://localhost:8080'
  const proxy = { target, changeOrigin: true }
  return {
    define: {
      'import.meta.env.VITE_CLI_CONSOLE_ORIGIN': JSON.stringify(command === 'serve' && env.NODERIVO_DEV_API_ORIGIN ? new URL(target).origin : ''),
    },
    resolve: { extensions: ['.ts', '.mts', '.tsx', '.mjs', '.js', '.jsx', '.json'] },
    plugins: [vue()],
    server: {
      proxy: { '/api': proxy, '/healthz': proxy },
    },
  }
})
