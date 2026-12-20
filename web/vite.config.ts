import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'

// The build goes into the Go package that embeds it. File names carry no
// hash so a rebuild from the same sources produces the same files, which
// CI checks against the committed copy.
export default defineConfig({
  plugins: [react()],
  build: {
    outDir: '../internal/web/dist',
    emptyOutDir: true,
    assetsDir: 'assets',
    rollupOptions: {
      output: {
        entryFileNames: 'assets/app.js',
        chunkFileNames: 'assets/[name].js',
        assetFileNames: 'assets/[name][extname]',
      },
    },
  },
  // `npm run dev` proxies the API to `cnpg-admin serve` on its default port.
  server: { proxy: { '/api': 'http://127.0.0.1:8484' } },
})
