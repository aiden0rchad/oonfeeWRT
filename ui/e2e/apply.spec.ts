import { expect, test, type Page, type Route } from '@playwright/test'

/**
 * The apply bar, the review sheet and the Settings sections, in a real browser.
 *
 * Every response comes from this file, so no controller or router is involved:
 * the apply endpoints below answer from the test, and what is asserted is what
 * the page sends and shows. Nothing here can write to a device.
 */

const ORIGIN = 'http://127.0.0.1:4173'
const device = (id: number, name: string, role: string, functions: string[]) => ({
  id, name, role, functions, mac: `02:00:00:00:00:0${id}`, host: `192.0.2.${id}`, management_mode: 'managed', adopted: true,
  adopted_at: 1, class: 'A', firmware: 'OpenWrt 25.12.0', last_seen: Math.floor(Date.now() / 1000), poll_state: 'baseline',
  status: 'online', tier: 'baseline', vitals: {},
})
const devices = [device(1, 'Studio gateway', 'gateway', ['gateway', 'switch']), device(2, 'Workspace access point', 'ap', ['ap'])]
const site = () => ({
  name: 'Studio', uuid: '00000000-0000-4000-8000-000000000015',
  wlans: [{
    id: 1, ssid: 'Studio demo', bands: ['2g', '5g'], security_mode: 'psk2', pmf: '1', network_id: 1, group_id: 1, has_key: true,
    roaming: { ft: true, ft_over_ds: false, kv: true, ft_with_psk2: true }, hidden: false, isolate: false, max_assoc: 64,
    allow_uplink: false, enabled: true,
  }],
  meshes: [], uplinks: [], groups: [{ id: 1, name: 'Studio access points', device_ids: [1, 2] }],
  networks: [{ id: 1, name: 'studio', vlan: 1, cidr: '192.0.2.1/24', zone: 'lan', ipv6: { mode: 'preserve', assignment_length: 64 }, enabled: true,
    dhcp: { enabled: true, start: 40, limit: 100, leasetime: '12h' } }],
  zones: [], policies: [], policy_sets: [], policy_capabilities: [], problems: [], overrides: [], overridable: [], override_note: 'SSID and passphrase cannot be overridden',
})
const change = (n: number) => Array.from({ length: n }, (_, i) => ({ config: 'wireless', section: `wifinet${i}`, action: 'update', options: ['ssid'] }))
const dev = (id: number, name: string, role: string, extra: Record<string, unknown> = {}) => ({
  device_id: id, name, role, functions: role === 'gateway' ? ['gateway', 'switch'] : ['ap'], changes: change(2),
  blocked: false, touches_traversal: false, cautions: [], driver_defects: [], ...extra,
})
const radioDeath = {
  wlan: 'Studio demo', defect_id: 'mwlwifi-80211w-unsupported', summary: '802.11w is not properly supported by this radio driver',
  detail: 'measured', confidence: 'measured', severity: 'radio-death', mitigation: 'set PMF to disabled',
}

interface Options {
  role?: 'owner' | 'viewer'
  preview?: unknown
  /** Hold the apply POST open, as a response that never arrives. */
  holdApply?: boolean
  operation?: (polls: number) => Record<string, unknown>
}

async function install(page: Page, options: Options = {}) {
  const calls = { apply: [] as unknown[], previews: 0, polls: 0, writes: [] as string[] }
  await page.addInitScript(() => {
    class FixtureWebSocket {
      static readonly OPEN = 1
      readyState = 0
      onopen: ((event: Event) => void) | null = null
      onclose: ((event: Event) => void) | null = null
      constructor() { queueMicrotask(() => { this.readyState = 1; this.onopen?.(new Event('open')) }) }
      send() {}
      close() { this.readyState = 3; this.onclose?.(new Event('close')) }
    }
    Object.defineProperty(window, 'WebSocket', { value: FixtureWebSocket })
  })
  const model = site()
  const json = (route: Route, body: unknown, status = 200) => route.fulfill({ status, json: body })
  await page.route('**/*', async (route) => {
    const request = route.request()
    const url = new URL(request.url())
    if (url.origin !== ORIGIN) return route.abort('blockedbyclient')
    if (!url.pathname.startsWith('/api/')) return route.continue()
    const path = url.pathname.replace('/api/v1', '')
    const method = request.method()
    if (method !== 'GET') calls.writes.push(`${method} ${path}`)
    switch (true) {
      case path === '/setup': return json(route, { needs_setup: false })
      case path === '/session': return json(route, { admin_id: 1, username: 'operator', role: options.role ?? 'owner', role_label: options.role ?? 'owner', csrf: 'fixture', reauthenticated_until: null })
      case path === '/devices': return json(route, { devices })
      case path === '/devices/trends': return json(route, { from: 0, to: 0, bucket_ms: 300000, resolution: '5m', devices: [] })
      case path === '/site': return json(route, model)
      case path === '/site/mesh-health': return json(route, { links: [], note: 'No configured mesh links.' })
      case path === '/site/roaming-status': return json(route, { ssids: [], skipped: [], note: 'No access point carries a WLAN yet.' })
      case path === '/site/steering-status': return json(route, { devices: [], interval_s: 300, note: 'No adopted device is an access point, so there is no usteer status to show.' })
      case path === '/roaming/neighbours': return json(route, { ran: false })
      case path === '/updates': return json(route, { state: 'unknown', current_version: 'dev', update_available: false, message: 'Development build.' })
      case path === '/alerts': return json(route, { evaluated_at: 1, rules: [], incidents: [], delivery: { configured: false, host: '', enabled: false, last_attempt_at: null, last_success_at: null, last_error: '' }, channels: [], private_ntfy: { allowed: false, changed_at: null, changed_by: '' } })
      case path === '/clients': return json(route, { clients: [], total: 0, limit: 500, offset: 0, facets: { presence: [], connection: [], scope: [] } })
      case path === '/dashboard': return json(route, {})
      case path === '/site/preview':
        calls.previews++
        return json(route, options.preview ?? { site_name: 'Studio', preview_token: 'pv-1', devices: [dev(1, 'Studio gateway', 'gateway'), dev(2, 'Workspace access point', 'ap')], site_errors: [] })
      case path === '/site/apply' && method === 'POST': {
        calls.apply.push(request.postDataJSON())
        if (options.holdApply) return // never answered
        return json(route, { operation_id: (request.postDataJSON() as { operation_id: string }).operation_id, aborted: false,
          devices: [{ device_id: 1, name: 'Studio gateway', outcome: 'applied', changes: 2 }, { device_id: 2, name: 'Workspace access point', outcome: 'applied', changes: 2 }] })
      }
      case path.startsWith('/site/apply/'): {
        calls.polls++
        const id = decodeURIComponent(path.split('/').at(-1)!)
        return json(route, { operation_id: id, created_at: 1, devices: [], ...(options.operation?.(calls.polls) ?? { state: 'completed', write_state: 'possible', result: { aborted: false, devices: [{ device_id: 1, name: 'Studio gateway', outcome: 'applied', changes: 2 }] } }) })
      }
      case method !== 'GET' && path.startsWith('/site/wlans'): {
        const body = request.postDataJSON() as { id: number; ssid: string }
        Object.assign(model.wlans[0], body, { key: undefined })
        return json(route, { wlan: body, problems: [] })
      }
      case method !== 'GET': return json(route, { note: 'saved' })
      default: return json(route, { error: `unmocked fixture route: ${path}` }, 500)
    }
  })
  return calls
}

const bar = (page: Page) => page.getByRole('region', { name: 'Router changes' })
const sheet = (page: Page) => page.getByRole('dialog', { name: 'Review changes' })

async function stageAnEdit(page: Page) {
  await page.goto('/settings?section=wireless')
  await page.getByRole('row', { name: /Studio demo/ }).first().click()
  const panel = page.getByRole('dialog', { name: 'Studio demo' }).or(page.getByRole('complementary', { name: 'Details: Studio demo' }))
  await panel.getByRole('textbox', { name: 'SSID' }).fill('Studio demo 2')
  await panel.getByRole('button', { name: 'Save', exact: true }).click()
}

test('a saved edit shows the bar on every screen, and Review opens the sheet over the page', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 })
  const calls = await install(page)
  await stageAnEdit(page)

  await expect(bar(page).getByText('Settings changed. Nothing has been sent to a device.')).toBeVisible()
  // Nothing has been read from, or sent to, a device by saving.
  expect(calls.previews).toBe(0)
  expect(calls.apply).toEqual([])
  const box = (await bar(page).boundingBox())!
  const rail = (await page.locator('.app-rail').boundingBox())!
  expect(box.height).toBeGreaterThanOrEqual(56)
  expect(box.height).toBeLessThan(80)
  expect(box.x).toBeGreaterThanOrEqual(rail.x + rail.width - 1)
  expect(Math.round(box.y + box.height)).toBe(900)

  for (const name of ['Devices', 'Clients']) {
    await page.getByRole('navigation', { name: 'Main navigation' }).getByRole('button', { name, exact: true }).click()
    await expect(page.getByRole('heading', { level: 1, name })).toBeVisible()
    await expect(bar(page)).toBeVisible()
  }

  await bar(page).getByRole('button', { name: 'Review', exact: true }).click()
  const dialog = sheet(page)
  await expect(dialog).toBeVisible()
  await expect(dialog.getByText('2 devices checked · 4 changes pending')).toBeVisible()
  expect(Math.round((await dialog.boundingBox())!.width)).toBe(720)
  await expect(page.locator('#main-content')).toHaveAttribute('inert', '')
  await page.keyboard.press('Escape')
  await expect(dialog).toHaveCount(0)
  await expect(page.locator('#main-content')).not.toHaveAttribute('inert', '')
})

test('the sheet holds Apply until every acknowledgement is given, then sends the bound preview', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 })
  const calls = await install(page, {
    preview: {
      site_name: 'Studio', preview_token: 'pv-bound',
      devices: [
        dev(1, 'Studio gateway', 'gateway', { touches_traversal: true, cautions: ['a wireless uplink may form a layer-2 loop'] }),
        dev(2, 'Workspace access point', 'ap', { driver_defects: [radioDeath] }),
      ],
      site_errors: [],
    },
  })
  await stageAnEdit(page)
  await bar(page).getByRole('button', { name: 'Preview changes' }).click()
  const dialog = sheet(page)
  const apply = dialog.getByRole('button', { name: /^Apply/ })
  await expect(dialog.getByRole('group', { name: 'Critical: Driver risk' })).toBeVisible()
  await expect(apply).toBeDisabled()
  await expect(dialog.getByText('Acknowledge the notices above first.')).toBeVisible()

  // Open, inline and in place: no disclosure, no popover, and above the button.
  await expect(dialog.locator('details')).toHaveCount(0)
  await expect(dialog.locator('[popover]')).toHaveCount(0)
  const above = await dialog.getByLabel('I understand this can take the radio down until someone power-cycles it').evaluate(
    (el, target) => Boolean(el.compareDocumentPosition(document.querySelector(target)!) & Node.DOCUMENT_POSITION_FOLLOWING),
    '.review-sheet-actions .ui-button[data-kind="primary"]',
  )
  expect(above).toBe(true)

  for (const label of [/I understand — apply the network changes/, 'I reviewed these cautions and want to apply', 'I understand this can take the radio down until someone power-cycles it']) {
    await expect(apply).toBeDisabled()
    await dialog.getByLabel(label).check()
  }
  await expect(apply).toBeEnabled()
  await apply.click()
  await expect.poll(() => calls.apply.length).toBe(1)
  expect(calls.apply[0]).toMatchObject({
    preview_token: 'pv-bound', acknowledge_traversal: true, acknowledge_driver_risk: true, acknowledge_cautions: true,
  })
  expect((calls.apply[0] as { operation_id: string }).operation_id).toMatch(/^[0-9a-f-]{36}$/)
  await expect(dialog.getByText('4 changes applied to 2 devices.')).toBeVisible()
})

test('a reload during an apply recovers the running operation and never sends the write again', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 })
  const calls = await install(page, {
    holdApply: true,
    operation: (polls) => polls < 3
      ? { state: 'running', started_at: 2, devices: [
        { ordinal: 0, device_id: 2, device_mac: 'm2', device_name: 'Workspace access point', state: 'completed', write_state: 'possible', changes: 2 },
        { ordinal: 1, device_id: 1, device_mac: 'm1', device_name: 'Studio gateway', state: 'applying', write_state: 'possible', changes: 2 },
      ] }
      : { state: 'completed', write_state: 'possible', result: { aborted: false, devices: [{ device_id: 1, name: 'Studio gateway', outcome: 'applied', changes: 2 }] } },
  })
  await stageAnEdit(page)
  await bar(page).getByRole('button', { name: 'Preview changes' }).click()
  await sheet(page).getByRole('button', { name: /^Apply/ }).click()
  await expect.poll(() => calls.apply.length).toBe(1)
  const operation = (calls.apply[0] as { operation_id: string }).operation_id

  await page.reload()
  await expect(bar(page).getByText('Applying to Studio gateway (2 of 2). Rollback armed.')).toBeVisible()
  // A progress line: nothing to dismiss, and no Apply to press again.
  await expect(bar(page).getByRole('button', { name: 'Dismiss' })).toHaveCount(0)
  await expect(bar(page).getByRole('button', { name: /^Apply/ })).toHaveCount(0)
  await expect(bar(page).getByText('Previous result: 2 changes applied to 1 device.')).toBeVisible({ timeout: 10_000 })
  expect(calls.apply).toHaveLength(1)
  expect(calls.polls).toBeGreaterThanOrEqual(3)
  expect(await page.evaluate(() => localStorage.getItem('oonfee_last_apply_operation'))).toBeNull()
  expect(operation).toMatch(/^[0-9a-f-]{36}$/)
})

test('a viewer sees every desired-state control disabled with the reason beside it', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 })
  const calls = await install(page, { role: 'viewer' })
  await page.goto('/settings')
  const reason = 'Your account is read-only here. Changing and applying site settings needs an Admin or Owner.'
  await expect(page.getByText(reason)).toHaveCount(1)
  await expect(page.getByRole('button', { name: 'Preview changes' })).toBeDisabled()
  for (const [section, button] of [['wireless', 'Add a WLAN'], ['networks', 'Add a network'], ['groups', 'Add a group']] as const) {
    await page.goto(`/settings?section=${section}`)
    await expect(page.getByRole('button', { name: button })).toBeDisabled()
    await expect(page.getByText(reason)).toHaveCount(1)
  }
  await page.goto('/settings?section=wireless')
  await page.getByRole('row', { name: /Studio demo/ }).first().click()
  const panel = page.getByRole('dialog', { name: 'Studio demo' }).or(page.getByRole('complementary', { name: 'Details: Studio demo' }))
  await expect(panel.getByRole('button', { name: 'Save', exact: true })).toBeDisabled()
  expect(calls.writes).toEqual([])
})

for (const viewport of [{ width: 1920, height: 1080 }, { width: 1440, height: 900 }, { width: 1024, height: 768 }, { width: 390, height: 844 }, { width: 320, height: 640 }]) {
  test(`${viewport.width}px: sections, panel, bar and sheet fit without sideways scrolling`, async ({ page }) => {
    await page.setViewportSize(viewport)
    await install(page, {
      preview: { site_name: 'Studio', preview_token: 'pv', devices: [dev(1, 'Studio gateway', 'gateway', { touches_traversal: true }), dev(2, 'Workspace access point', 'ap', { driver_defects: [radioDeath] })], site_errors: [] },
    })
    const overflow = () => page.evaluate(() => {
      const main = document.querySelector('#main-content')!
      return { document: document.documentElement.scrollWidth - innerWidth, main: main.scrollWidth - main.clientWidth }
    })
    for (const section of ['', 'networks', 'wireless', 'groups']) {
      await page.goto(section ? `/settings?section=${section}` : '/settings')
      await expect(page.locator('.settings-content h2').first()).toBeVisible()
      const sizes = await overflow()
      expect(sizes.document).toBeLessThanOrEqual(1)
      expect(sizes.main).toBeLessThanOrEqual(1)
      // No text under 12 px in the section.
      const small = await page.evaluate(() => [...document.querySelectorAll('.settings-content *')]
        .filter((el) => el.childElementCount === 0 && (el.textContent ?? '').trim() && parseFloat(getComputedStyle(el).fontSize) < 12)
        .map((el) => (el.textContent ?? '').trim().slice(0, 30)))
      expect(small).toEqual([])
    }

    await stageAnEdit(page)
    await expect(bar(page)).toBeVisible()
    const box = (await bar(page).boundingBox())!
    if (viewport.width < 720) expect(box.height).toBeGreaterThanOrEqual(88)
    else expect(box.height).toBeLessThan(80)
    expect(box.x + box.width).toBeLessThanOrEqual(viewport.width + 1)

    await bar(page).getByRole('button', { name: 'Preview changes' }).click()
    const dialog = sheet(page)
    await expect(dialog.getByRole('group', { name: 'Critical: Driver risk' })).toBeVisible()
    const sheetBox = (await dialog.boundingBox())!
    if (viewport.width < 1024) expect(Math.round(sheetBox.width)).toBe(viewport.width)
    else expect(Math.round(sheetBox.width)).toBe(720)
    const inside = await dialog.evaluate((el) => el.scrollWidth - el.clientWidth)
    expect(inside).toBeLessThanOrEqual(1)
    const body = await page.locator('.review-sheet-body').evaluate((el) => el.scrollWidth - el.clientWidth)
    expect(body).toBeLessThanOrEqual(1)
  })
}

test('Policy Master table fits at 1024 px without sideways scrolling', async ({ page }) => {
  await page.setViewportSize({ width: 1024, height: 768 })
  await install(page)
  await page.route('**/api/v1/site/policies', (route) => route.fulfill({ json: { rows: [], capabilities: [] } }))
  await page.goto('/policy?tab=master')
  await expect(page.getByRole('tab', { name: 'Master table' })).toHaveAttribute('aria-selected', 'true')
  await expect(page.locator('.dg-scroll')).toBeVisible()
  const scroll = await page.locator('.dg-scroll').evaluate((el) => el.scrollWidth - el.clientWidth)
  expect(scroll).toBeLessThanOrEqual(0)
})
