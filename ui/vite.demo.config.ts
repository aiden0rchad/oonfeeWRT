import { fileURLToPath } from 'node:url'
import { dirname, resolve } from 'node:path'
import { defineConfig, type Plugin } from 'vite'
import react from '@vitejs/plugin-react'

const root = dirname(fileURLToPath(import.meta.url))
const replacements = new Map(['api', 'live', 'pwa', 'push', 'mode'].map((name) => [resolve(root, `src/lib/${name}.ts`), resolve(root, `src/demo/${name}.ts`)]))

export function isolatedDemo(): Plugin {
  return { name: 'isolated-demo', enforce: 'pre',
    resolveId(source, importer) {
      if (!importer || (!source.startsWith('.') && !source.startsWith('/'))) return null
      const candidate = resolve(dirname(importer.split('?')[0]), source.split('?')[0])
      return replacements.get(candidate) ?? replacements.get(`${candidate}.ts`) ?? null
    },
    transformIndexHtml(html) {
      return html.replace('<head>', `<head><meta http-equiv="Content-Security-Policy" content="default-src 'self'; connect-src 'none'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; script-src 'self'; font-src 'self'; object-src 'none'; base-uri 'none'; form-action 'none'">`)
    },
    generateBundle(_options, bundle) {
      for (const item of Object.values(bundle)) {
        if (item.type === 'chunk' && Object.keys(item.modules).some((id) => replacements.has(id.split('?')[0]))) {
          this.error('The isolated demo must not contain the production API, live-channel, service-worker registration or push implementation.')
        }
      }
    },
    // Asset URLs are relative (base './'), so a page at a nested route such as /devices/5/ports asks for
    // /devices/5/assets/…; the preview server answers with the file the path ends in, as the daemon does
    // (internal/daemon/static.go, embeddedSuffix). The demo has no API: /api/ is a 404, never the app's HTML.
    configurePreviewServer(server) {
      server.middlewares.use((req, res, next) => {
        const url = req.url ?? ''
        if (url === '/api' || url.startsWith('/api/') || url.startsWith('/api?')) {
          res.statusCode = 404
          res.setHeader('Content-Type', 'text/plain; charset=utf-8')
          res.end('The demo has no API.\n')
          return
        }
        const match = /^\/(?:[^/?#]+\/)+?((?:assets\/)?[^/?#]+\.(?:js|css|svg|png|webmanifest|json))(\?.*)?$/.exec(url)
        if (match && !url.startsWith('/assets/')) req.url = `/${match[1]}${match[2] ?? ''}`
        next()
      })
    },
  }
}

export default defineConfig({ plugins: [isolatedDemo(), react()], base: './',
  build: { outDir: 'demo-dist', chunkSizeWarningLimit: 700 },
  // Intentionally no daemon proxy: this is a separate, self-contained build.
  server: { host: '127.0.0.1', port: 4180, strictPort: true }, preview: { host: '127.0.0.1', port: 4180, strictPort: true },
})
