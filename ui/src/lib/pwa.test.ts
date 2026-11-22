import { readFileSync } from 'node:fs'
import { runInNewContext } from 'node:vm'
import { describe, expect, it, vi } from 'vitest'

const worker = readFileSync('public/sw.js', 'utf8')

function workerEvents(fetch: ReturnType<typeof vi.fn>, extra: Record<string, unknown> = {}) {
  const handlers: Record<string, (event: Record<string, unknown>) => void> = {}
  // No `caches` global: a worker that touched the Cache API would throw here.
  runInNewContext(worker, { URL, Response, fetch, self: {
    location: { origin: 'https://controller.example' },
    addEventListener: (name: string, handler: (event: Record<string, unknown>) => void) => { handlers[name] = handler },
    ...extra,
  } })
  return handlers
}

describe('installed app safety', () => {
  it('does not intercept API calls, mutations, assets or other origins', () => {
    const fetch = vi.fn()
    const handlers = workerEvents(fetch)
    const respondWith = vi.fn()
    for (const request of [
      { url: 'https://controller.example/api/v1/devices', method: 'GET', mode: 'navigate' },
      { url: 'https://controller.example/api/v1/site/apply', method: 'POST', mode: 'navigate' },
      { url: 'https://controller.example/assets/main.js', method: 'GET', mode: 'cors' },
      { url: 'https://other.example/', method: 'GET', mode: 'navigate' },
    ]) handlers.fetch({ request, respondWith })
    expect(respondWith).not.toHaveBeenCalled()
    expect(fetch).not.toHaveBeenCalled()
  })
  it('returns a static no-store offline page, without cached network data', async () => {
    const handlers = workerEvents(vi.fn().mockRejectedValue(new Error('offline')))
    let response!: Promise<Response>
    handlers.fetch({ request: { url: 'https://controller.example/devices', method: 'GET', mode: 'navigate' },
      respondWith: (value: Promise<Response>) => { response = value } })
    const result = await response
    expect(result.status).toBe(503)
    expect(result.headers.get('Cache-Control')).toBe('no-store')
    expect(await result.text()).toContain('Nothing has been changed or queued while offline')
  })
  it('does not replace real authorization or server failures with offline success', async () => {
    const expected = new Response('Forbidden', { status: 403 })
    const handlers = workerEvents(vi.fn().mockResolvedValue(expected))
    let response!: Promise<Response>
    handlers.fetch({ request: { url: 'https://controller.example/', method: 'GET', mode: 'navigate' },
      respondWith: (value: Promise<Response>) => { response = value } })
    expect(await response).toBe(expected)
  })
  it('shows a push as a notification and stores nothing from it', async () => {
    const fetch = vi.fn()
    const showNotification = vi.fn().mockResolvedValue(undefined)
    const handlers = workerEvents(fetch, { registration: { showNotification } })
    const waits: Promise<unknown>[] = []
    const push = (data: unknown) => handlers.push({ data, waitUntil: (p: Promise<unknown>) => waits.push(p) })
    push({ json: () => ({ v: 1, title: 'Critical: Device offline', body: 'Gateway', incident: 7, at: 1_700_000_000 }) })
    push({ json: () => { throw new SyntaxError('not JSON') } })
    push(null)
    // A time far in the future is not trusted as the notification's time.
    push({ json: () => ({ v: 1, title: 'Recovered: Device offline', body: 'Gateway', incident: 7, at: 99_999_999_999 }) })
    await Promise.all(waits)
    expect(showNotification.mock.calls).toEqual([
      ['Critical: Device offline', { body: 'Gateway', icon: '/app-icon-192.png', tag: 'oonfeewrt-incident-7', data: { incident: 7 }, timestamp: 1_700_000_000_000 }],
      ['oonfeeWRT alert', { body: 'Open Alerts on your controller for details.', icon: '/app-icon-192.png', tag: 'oonfeewrt-alert', data: { incident: 0 } }],
      ['oonfeeWRT alert', { body: 'Open Alerts on your controller for details.', icon: '/app-icon-192.png', tag: 'oonfeewrt-alert', data: { incident: 0 } }],
      ['Recovered: Device offline', { body: 'Gateway', icon: '/app-icon-192.png', tag: 'oonfeewrt-incident-7', data: { incident: 7 } }],
    ])
    expect(fetch).not.toHaveBeenCalled()
  })
  it('never navigates an open controller window on a click: it focuses one already on the incident or opens a new one', async () => {
    const click = async (windows: Record<string, unknown>[]) => {
      const openWindow = vi.fn().mockResolvedValue(undefined)
      const handlers = workerEvents(vi.fn(), { clients: { matchAll: vi.fn().mockResolvedValue(windows), openWindow } })
      const close = vi.fn()
      let done!: Promise<unknown>
      handlers.notificationclick({ notification: { close, data: { incident: 7 } }, waitUntil: (p: Promise<unknown>) => { done = p } })
      await done
      expect(close).toHaveBeenCalled()
      return openWindow
    }
    const navigate = vi.fn()
    const busy = { url: 'https://controller.example/devices?sheet=adopt', navigate, focus: vi.fn() }
    const opened = await click([{ url: 'https://other.example/', navigate, focus: vi.fn() }, busy])
    expect(opened).toHaveBeenCalledWith('/alerts?incident=7')
    expect(navigate).not.toHaveBeenCalled()
    expect(busy.focus).not.toHaveBeenCalled()
    const showing = { url: 'https://controller.example/alerts?incident=7', navigate, focus: vi.fn().mockResolvedValue(undefined) }
    expect(await click([busy, showing])).not.toHaveBeenCalled()
    expect(showing.focus).toHaveBeenCalled()
    expect(navigate).not.toHaveBeenCalled()
  })
})
