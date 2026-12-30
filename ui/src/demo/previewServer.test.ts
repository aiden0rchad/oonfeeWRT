import { describe, expect, it, vi } from 'vitest'
import { isolatedDemo } from '../../vite.demo.config'

type Handler = (req: { url?: string }, res: { statusCode: number; setHeader: (k: string, v: string) => void; end: (body: string) => void }, next: () => void) => void

function middleware(): Handler {
  let handler: Handler | undefined
  const plugin = isolatedDemo() as { configurePreviewServer: (server: unknown) => void }
  plugin.configurePreviewServer({ middlewares: { use: (h: Handler) => { handler = h } } })
  return handler!
}

describe('demo preview server', () => {
  it('answers an API path with 404 instead of the app, and still maps a nested asset path to the asset', () => {
    const handle = middleware()
    for (const url of ['/api/v1/devices/5/ports', '/api', '/api?x=1']) {
      const res = { statusCode: 200, setHeader: vi.fn(), end: vi.fn() }
      const next = vi.fn()
      handle({ url }, res, next)
      expect(res.statusCode, url).toBe(404)
      expect(next, url).not.toHaveBeenCalled()
    }
    const req = { url: '/devices/5/assets/index-abc.js' }
    const next = vi.fn()
    handle(req, { statusCode: 200, setHeader: vi.fn(), end: vi.fn() }, next)
    expect(req.url).toBe('/assets/index-abc.js')
    expect(next).toHaveBeenCalled()
    const page = { url: '/apiary/devices' }
    handle(page, { statusCode: 200, setHeader: vi.fn(), end: vi.fn() }, next)
    expect(page.url).toBe('/apiary/devices')
  })
})
