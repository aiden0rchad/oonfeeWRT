import { afterEach, describe, expect, it, vi } from 'vitest'
import { endpointID, exclusive, subscribeBrowser, SubscriptionChanged, unsubscribeBrowser } from './push'

/** One browser's push manager, shared by every tab: as a browser can after its push service has dropped a
 *  subscription, it keeps handing back the held one until it is unsubscribed, and subscribe() returns it while it is
 *  held under the same key (another key is refused, as browsers refuse it). */
function stubBrowser(held: string | null, { locks = false } = {}) {
  const made: string[] = []
  const key = (bytes: Uint8Array) => Array.from(bytes).join(',')
  const subscription = (endpoint: string, serverKey: string) => ({
    endpoint, serverKey,
    getKey: (name: string) => new TextEncoder().encode(name).buffer,
    unsubscribe: vi.fn(async () => { if (current?.endpoint === endpoint) current = null; return true }),
  })
  let current = held ? subscription(held, key(Uint8Array.from(atob('BAAA'), (c) => c.charCodeAt(0)))) : null
  const first = current
  const pushManager = {
    getSubscription: vi.fn(async () => current),
    subscribe: vi.fn(async ({ applicationServerKey }: { applicationServerKey: Uint8Array }) => {
      if (current) {
        if (current.serverKey === key(applicationServerKey)) return current
        throw new DOMException('A subscription with a different key exists', 'InvalidStateError')
      }
      current = subscription(`https://push.example.net/send/new-${made.length}`, key(applicationServerKey))
      made.push(current.endpoint)
      return current
    }),
  }
  const registration = { pushManager }
  // The Web Locks API as the specification has it for one lock name: requests are granted in order, one at a time.
  let tail: Promise<unknown> = Promise.resolve()
  const lockManager = { request: (_name: string, task: () => Promise<unknown>) => { const run = tail.then(task); tail = run.catch(() => {}); return run } }
  vi.stubGlobal('navigator', { serviceWorker: { getRegistration: async () => registration, ready: Promise.resolve(registration) }, ...(locks ? { locks: lockManager } : {}) })
  return { pushManager, first, made, replace: (endpoint: string) => { current = subscription(endpoint, current?.serverKey ?? '') } }
}

afterEach(() => { vi.unstubAllGlobals() })

describe('browser push subscription', () => {
  it('turning on ends the subscription the page read, even under the same key, and makes a new one', async () => {
    const browser = stubBrowser('https://push.example.net/send/gone')
    const stored = await subscribeBrowser('BAAA', await endpointID('https://push.example.net/send/gone'))
    expect(browser.first?.unsubscribe).toHaveBeenCalled()
    expect(browser.pushManager.subscribe).toHaveBeenCalledTimes(1)
    expect(stored.endpoint).toBe(browser.made[0])
    expect(stored.endpointID).toBe(await endpointID(browser.made[0]))
  })
  it('a tab that read no subscription replaces nothing once another tab has made one', async () => {
    const browser = stubBrowser(null)
    const first = await subscribeBrowser('BAAA', null)
    await expect(subscribeBrowser('BAAA', null)).rejects.toBeInstanceOf(SubscriptionChanged)
    expect(browser.pushManager.subscribe).toHaveBeenCalledTimes(1)
    expect((await browser.pushManager.getSubscription())?.endpoint).toBe(first.endpoint)
  })
  it('a tab that read a subscription replaces nothing once another tab has ended it', async () => {
    const browser = stubBrowser('https://push.example.net/send/old')
    const old = await endpointID('https://push.example.net/send/old')
    await unsubscribeBrowser(old)
    await expect(subscribeBrowser('BAAA', old)).rejects.toBeInstanceOf(SubscriptionChanged)
    expect(browser.pushManager.subscribe).not.toHaveBeenCalled()
  })
  it('two tabs turning push on at once never let one tab\'s refusal end the subscription the other stored', async () => {
    const browser = stubBrowser(null, { locks: true })
    // Each tab read no subscription; the controller stores the first tab's and refuses the second's.
    const enrol = (refuse: boolean) => exclusive(async () => {
      const made = await subscribeBrowser('BAAA', null)
      await Promise.resolve() // the controller's answer
      if (refuse) {
        await unsubscribeBrowser(made.endpointID)
        throw new Error('refused')
      }
      return made
    })
    const [stored, refused] = await Promise.allSettled([enrol(false), enrol(true)])
    expect(stored.status).toBe('fulfilled')
    expect(refused.status === 'rejected' && refused.reason).toBeInstanceOf(SubscriptionChanged)
    expect((await browser.pushManager.getSubscription())?.endpoint).toBe(stored.status === 'fulfilled' && stored.value.endpoint)
  })
  it('ends only the subscription it was asked to: one made since in another tab is kept', async () => {
    const browser = stubBrowser('https://push.example.net/send/old')
    const old = await endpointID('https://push.example.net/send/old')
    browser.replace('https://push.example.net/send/other-tab')
    await unsubscribeBrowser(old)
    expect(await browser.pushManager.getSubscription()).not.toBeNull()
    await unsubscribeBrowser(await endpointID('https://push.example.net/send/other-tab'))
    expect(await browser.pushManager.getSubscription()).toBeNull()
  })
})
