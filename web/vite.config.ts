import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'
import { fileURLToPath } from 'node:url'

// The build goes into the Go package that embeds it. File names carry no
// hash so a rebuild from the same sources produces the same files, which
// CI checks against the committed copy.
export default defineConfig({
  plugins: [react(), tailwindcss()],
  resolve: { alias: { '@': fileURLToPath(new URL('./src', import.meta.url)) } },
  build: {
    outDir: '../internal/web/dist',
    emptyOutDir: true,
    assetsDir: 'assets',
    // Never inline assets as data: URLs; the server's CSP allows only 'self'
    // for fonts.
    assetsInlineLimit: 0,
    // Recharts and the Radix primitives make one ~1 MB script (about 290 kB
    // gzipped, which the server sends); fine for a dashboard on one route.
    chunkSizeWarningLimit: 1200,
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
