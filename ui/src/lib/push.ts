/**
 * Web Push in this browser, for Alerts → Delivery. Nothing here prompts except `requestPermission`, which the
 * Delivery tab calls only from a click. The isolated demo replaces this module (src/demo/push.ts).
 */
export type PushSupport = 'supported' | 'insecure' | 'unsupported' | 'demo'

export function pushSupport(): PushSupport {
  if (!window.isSecureContext) return 'insecure'
  return 'serviceWorker' in navigator && 'PushManager' in window && 'Notification' in window ? 'supported' : 'unsupported'
}

/** Reads the permission without asking for it. */
export const notificationPermission = (): NotificationPermission => Notification.permission

/** Shows the browser's permission prompt. Call it synchronously from a click handler, before any await. */
export const requestPermission = (): Promise<NotificationPermission> => Notification.requestPermission()

export interface BrowserSubscription { endpoint: string; endpointID: string; keys: { p256dh: string; auth: string } }

const base64url = (bytes: ArrayBuffer | null) => bytes == null ? ''
  : btoa(String.fromCharCode(...new Uint8Array(bytes))).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '')

function decodeKey(key: string): Uint8Array<ArrayBuffer> {
  const text = atob(key.replace(/-/g, '+').replace(/_/g, '/') + '='.repeat((4 - key.length % 4) % 4))
  return Uint8Array.from(text, (c) => c.charCodeAt(0))
}

/** The controller's name for an endpoint (alerts.pushEndpointID): the first 8 bytes of its SHA-256, in hex. */
export async function endpointID(endpoint: string): Promise<string> {
  const digest = new Uint8Array(await crypto.subtle.digest('SHA-256', new TextEncoder().encode(endpoint)))
  return Array.from(digest.slice(0, 8), (b) => b.toString(16).padStart(2, '0')).join('')
}

async function described(subscription: PushSubscription): Promise<BrowserSubscription> {
  return { endpoint: subscription.endpoint, endpointID: await endpointID(subscription.endpoint),
    keys: { p256dh: base64url(subscription.getKey('p256dh')), auth: base64url(subscription.getKey('auth')) } }
}

const existing = async () => (await navigator.serviceWorker.getRegistration('/'))?.pushManager.getSubscription() ?? null

/** This browser's current subscription, if any. Never prompts. */
export async function currentSubscription(): Promise<BrowserSubscription | null> {
  const subscription = await existing()
  return subscription ? described(subscription) : null
}

/** The worker the app registered at start (pwa.ts), registered again only if that failed. */
async function registration(): Promise<ServiceWorkerRegistration> {
  if (!await navigator.serviceWorker.getRegistration('/')) {
    await navigator.serviceWorker.register('/sw.js', { scope: '/', updateViaCache: 'none' })
  }
  let timer = 0
  const late = new Promise<never>((_, reject) => {
    timer = window.setTimeout(() => reject(new Error('The app\'s service worker did not start, so push could not be turned on. Reload the page and try again.')), 10_000)
  })
  try { return await Promise.race([navigator.serviceWorker.ready, late]) } finally { window.clearTimeout(timer) }
}

/**
 * Runs `task` while no other tab of this site runs one: changes to this browser's one push subscription, from the
 * identity check through the controller's answer and any cleanup, never interleave. Without the Web Locks API
 * (older browsers) the task runs unserialised.
 */
export async function exclusive<T>(task: () => Promise<T>): Promise<T> {
  // The lock's promise resolves to the task's promise; awaiting it flattens the two.
  return 'locks' in navigator && navigator.locks ? await navigator.locks.request('oonfeewrt-push-subscription', task) : task()
}

/** Thrown when this browser's subscription is no longer the one the page read, such as after another tab changed it. */
export class SubscriptionChanged extends Error {}

/**
 * Subscribes this browser afresh with the controller's public key, ending first any subscription it holds: that one
 * may be the subscription its push service reported gone, which the browser can keep handing back. `expected` is the
 * endpoint ID of the subscription the page read, or null when it read none; if the browser now holds another (another
 * tab turned push on or off meanwhile), nothing is ended or made and SubscriptionChanged is thrown. Notification
 * permission must already be granted.
 */
export async function subscribeBrowser(publicKey: string, expected: string | null): Promise<BrowserSubscription> {
  const worker = await registration()
  const held = await worker.pushManager.getSubscription()
  if ((held ? (await described(held)).endpointID : null) !== expected) {
    throw new SubscriptionChanged('This browser\'s push subscription changed after this page read it, perhaps in another tab, so nothing was replaced.')
  }
  await held?.unsubscribe()
  return described(await worker.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: decodeKey(publicKey) }))
}

/** Ends this browser's subscription with its push service, only if it is still the one named by `endpointID`. */
export async function unsubscribeBrowser(endpointID: string): Promise<void> {
  const subscription = await existing()
  if (subscription && (await described(subscription)).endpointID === endpointID) await subscription.unsubscribe()
}

/** A starting name for this browser's card, such as "Firefox on Mac". */
export function browserName(): string {
  const agent = navigator.userAgent
  const browser = /Edg\//.test(agent) ? 'Edge' : /Firefox\//.test(agent) ? 'Firefox' : /Chrome\//.test(agent) ? 'Chrome'
    : /Safari\//.test(agent) ? 'Safari' : 'Browser'
  const system = /iPhone/.test(agent) ? 'iPhone' : /iPad/.test(agent) ? 'iPad' : /Android/.test(agent) ? 'Android'
    : /Mac OS X/.test(agent) ? 'Mac' : /Windows/.test(agent) ? 'Windows' : /Linux/.test(agent) ? 'Linux' : ''
  return system ? `${browser} on ${system}` : browser
}
