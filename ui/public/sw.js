// No network inventory, HTML session, API response, credential or mutation is
// cached or queued. The installed app always requires the live controller.
// A push alert is shown and dropped: nothing from it is stored.
self.addEventListener('install', () => self.skipWaiting())
self.addEventListener('activate', (event) => event.waitUntil(self.clients.claim()))
self.addEventListener('fetch', (event) => {
  const url = new URL(event.request.url)
  if (event.request.method !== 'GET' || event.request.mode !== 'navigate' ||
      url.origin !== self.location.origin || url.pathname.startsWith('/api/')) return
  event.respondWith(fetch(event.request).catch(() => new Response(`<!doctype html>
<html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="color-scheme" content="dark light"><title>Controller unreachable — oonfeeWRT</title>
<style>body{margin:0;min-height:100vh;display:grid;place-items:center;font:15px/1.7 system-ui;background:#0f1114;color:#f2f4f7}main{max-width:420px;padding:32px}h1{font-size:26px;letter-spacing:-.04em}p{color:#a0a6b0}a{display:inline-block;padding:10px 18px;border-radius:9px;background:#1f6fc8;color:white;text-decoration:none}</style>
<main><h1>Your controller is unreachable</h1><p>Connect to your management network or VPN and check that oonfeeWRT is running. Nothing has been changed or queued while offline.</p><a href="/">Try again</a></main></html>`, {
    status: 503, headers: { 'Content-Type': 'text/html; charset=utf-8', 'Cache-Control': 'no-store' },
  })))
})
// A push carries only what internal/alerts/push.go's pushMessage holds:
// urgency and condition, the device, the incident number and the time the
// notice was queued, shown as the notification's time so a late one does not
// look new. Every push shows a notification, as browsers require; one that
// cannot be read shows a generic one. The handler fetches and caches nothing;
// the browser loads the app icon from the controller when it can.
self.addEventListener('push', (event) => {
  let message = {}
  try { message = event.data ? event.data.json() : {} } catch { message = {} }
  if (message === null || typeof message !== 'object') message = {}
  const incident = Number.isSafeInteger(message.incident) && message.incident > 0 ? message.incident : 0
  const title = typeof message.title === 'string' && message.title ? message.title.slice(0, 120) : 'oonfeeWRT alert'
  const body = typeof message.body === 'string' && message.body ? message.body.slice(0, 200) : 'Open Alerts on your controller for details.'
  const at = Number.isSafeInteger(message.at) && message.at > 0 && message.at * 1000 <= Date.now() + 86_400_000 ? message.at * 1000 : 0
  event.waitUntil(self.registration.showNotification(title, {
    body, icon: '/app-icon-192.png', tag: incident ? `oonfeewrt-incident-${incident}` : 'oonfeewrt-alert', data: { incident },
    ...(at ? { timestamp: at } : {}),
  }))
})
// A click focuses a window already showing that incident, or opens a new one.
// It never navigates an open window: that could leave a screen waiting on a
// write result and lose what it shows.
self.addEventListener('notificationclick', (event) => {
  event.notification.close()
  const incident = Number.isSafeInteger(event.notification.data?.incident) ? event.notification.data.incident : 0
  const path = incident > 0 ? `/alerts?incident=${incident}` : '/alerts?tab=delivery'
  const wanted = new URL(path, self.location.origin).href
  event.waitUntil(self.clients.matchAll({ type: 'window', includeUncontrolled: true }).then((windows) => {
    const open = windows.find((client) => client.url === wanted && 'focus' in client)
    return open ? open.focus() : self.clients.openWindow(path)
  }))
})
