import react from '@vitejs/plugin-react'
import { defineConfig } from 'vite'

export default defineConfig({
  plugins: [react()],
  // The controller's content policy blocks inline code, so nothing may be inlined.
  build: { assetsInlineLimit: 0, modulePreload: { polyfill: false } },
})
