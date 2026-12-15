import path from 'path'
import tailwindcss from '@tailwindcss/vite'
import { tanstackRouter } from '@tanstack/router-plugin/vite'
import react from '@vitejs/plugin-react'
import { defineConfig } from 'vite'

// 控制台挂在 /console 下，构建产物由网关从 internal/webui/static 内嵌托管。
export default defineConfig({
  plugins: [tanstackRouter({ target: 'react', autoCodeSplitting: true }), react(), tailwindcss()],
  base: '/console/',
  resolve: { alias: { '@': path.resolve(import.meta.dirname, './src') } },
  build: {
    outDir: '../internal/webui/static',
    emptyOutDir: true,
    // ECharts 单独成块（约 600KB，只有带图表的页面加载，长期缓存）
    chunkSizeWarningLimit: 700,
    rolldownOptions: {
      output: { codeSplitting: { groups: [{ name: 'echarts', test: /node_modules[\\/](echarts|zrender)[\\/]/ }] } },
    },
  },
  // 开发时代理到网关（LITEGATE_URL 可改，默认本机 4000）
  server: {
    proxy: {
      '/api': process.env.LITEGATE_URL ?? 'http://localhost:4000',
      '/v1': process.env.LITEGATE_URL ?? 'http://localhost:4000',
    },
  },
})
