import { expect, test, type Locator, type Page } from '@playwright/test'

const pageErrors = new WeakMap<Page, string[]>()
test.beforeEach(async ({ page }) => {
  const errors: string[] = []
  pageErrors.set(page, errors)
  page.on('pageerror', (error) => errors.push(error.message))
})
test.afterEach(async ({ page }) => {
  expect(pageErrors.get(page)).toEqual([])
})

const dashboardObservedAt = Date.now() - 240_000
const dashboardTimes = Array.from(
  { length: 72 },
  (_, index) => dashboardObservedAt - (71 - index) * 300_000,
)

function wanMetric(
  kind: string,
  unit: string,
  value: number | null,
  samples: Array<number | null>,
  status: 'fresh' | 'last_observed' | 'unavailable' = 'fresh',
) {
  return {
    kind,
    unit,
    meaning: `${kind} from the selected default-route interface`,
    status,
    value,
    as_of: value == null ? null : dashboardObservedAt,
    points: samples.map((sample, index) => ({ ts: dashboardTimes[index], value: sample })),
  }
}

const dashboard = {
  devices: { total: 2, online: 2, offline: 0, pending: 0, unknown: 0 },
  wireless_clients: 1,
  wireless_clients_complete: true,
  known_devices: 3,
  active_devices: 3,
  upstream_devices: 0,
  unscoped_devices: 0,
  gateway_uplinks: [{ device_id: 1, name: 'Gateway', state: 'up' }],
  focused_devices: 0,
  quiesced_devices: 0,
  series_count: 24,
  access_points: [{
    device_id: 2, name: 'Access point', status: 'online',
    clients: { kind: 'ap_clients', unit: 'stations', meaning: 'Stations on this access point.', status: 'fresh', value: 1,
      as_of: dashboardObservedAt, points: dashboardTimes.slice(-12).map((ts, index) => ({ ts, value: index % 3 })) },
    airtime_pct: { kind: 'ap_airtime_pct', unit: '%', meaning: 'the radio driver does not report airtime', status: 'unavailable',
      value: null, as_of: null, points: [] },
  }],
  recent_events: [],
  recent_alert_events: [{
    ID: 4,
    TS: 1_788_000_000,
    Severity: 'warning',
    Event: 'fixture.warning',
  }],
  wan: {
    target: '1.1.1.1',
    probe: 'icmp',
    freshness: 'fresh',
    as_of: dashboardObservedAt,
    gateway: { device_id: 1, name: 'Gateway', route_interface: 'wan', series_key: 'wan' },
    resolution: '5m',
    bucket_ms: 300_000,
    from: dashboardTimes[0],
    to: dashboardTimes.at(-1),
    metrics: {
      download_bps: wanMetric('site_wan_download_bps', 'B/s', 13_125,
        dashboardTimes.map((_, index) => index % 17 === 0
          ? null
          : index % 23 === 0 ? 0 : 12_000 + (index % 9) * 450)),
      upload_bps: wanMetric('site_wan_upload_bps', 'B/s', 66.75,
        dashboardTimes.map((_, index) => index % 19 === 7
          ? null
          : index % 29 === 0 ? 0 : 62 + (index % 8) * 1.25)),
      latency_ms: wanMetric('site_wan_latency_ms', 'ms', 22,
        dashboardTimes.map((_, index) => index % 31 === 4 ? null : 21 + (index % 8) * .2)),
      loss_pct: wanMetric('site_wan_loss_pct', 'percent', 0,
        dashboardTimes.map((_, index) => index % 31 === 5 ? null : index === 20 ? 1.2 : 0)),
      reachable: wanMetric('site_wan_reachable', 'boolean', 1, []),
    },
  },
}

const topology = {
  at: 1_788_000_000_000,
  complete: true,
  truncated: false,
  gaps: [],
  nodes: [
    { id: 'synthetic:internet', kind: 'synthetic', name: 'Internet', synthetic: true },
    { id: 'device:1', kind: 'device', name: 'Gateway', device_id: 1, synthetic: false },
    { id: 'device:2', kind: 'device', name: 'Access point', device_id: 2, synthetic: false },
    { id: 'client:1', kind: 'client', name: 'Client', synthetic: false },
  ],
  edges: [{
    id: 1,
    child_id: 'device:2',
    parent_id: 'device:1',
    parent_port: 'lan2',
    medium: 'wired',
    confidence: 'measured',
    valid_from: 1_788_000_000_000,
    last_seen: 1_788_000_000_000,
    evidence: [],
    ambiguities: [],
  }],
  last_known_edges: [],
}

const speedTests = {
  jobs: [
    {
      id: '11111111111111111111111111111111', plan_id: `sha256:${'a'.repeat(64)}`,
      state: 'completed', phase: 'complete', progress_percent: 100,
      provider: 'Cloudflare', method: 'single stream', provenance: 'controller-host', endpoint: 'speed.cloudflare.com',
      estimated_bytes: 15_000_000, created_at: Date.now() - 86_430_000, finished_at: Date.now() - 86_400_000,
      download_mbps: 125.3, upload_mbps: 107.4, idle_latency_ms: 18.2, idle_jitter_ms: 2.4,
      loaded_latency_ms: null, loaded_jitter_ms: null, bytes_downloaded: 12_000_000, bytes_uploaded: 3_000_000,
    },
    {
      id: '22222222222222222222222222222222', plan_id: `sha256:${'a'.repeat(64)}`,
      state: 'completed', phase: 'complete', progress_percent: 100,
      provider: 'Cloudflare', method: 'single stream', provenance: 'controller-host', endpoint: 'speed.cloudflare.com',
      estimated_bytes: 15_000_000, created_at: Date.now() - 172_830_000, finished_at: Date.now() - 172_800_000,
      download_mbps: 216.3, upload_mbps: 412.4, idle_latency_ms: 12.1, idle_jitter_ms: 1.8,
      loaded_latency_ms: null, loaded_jitter_ms: null, bytes_downloaded: 12_000_000, bytes_uploaded: 3_000_000,
    },
    {
      id: '33333333333333333333333333333333', plan_id: `sha256:${'a'.repeat(64)}`,
      state: 'completed', phase: 'complete', progress_percent: 100,
      provider: 'Cloudflare', method: 'single stream', provenance: 'controller-host', endpoint: 'speed.cloudflare.com',
      estimated_bytes: 15_000_000, created_at: Date.now() - 259_230_000, finished_at: Date.now() - 259_200_000,
      download_mbps: 117.8, upload_mbps: 105.5, idle_latency_ms: 15.4, idle_jitter_ms: 2.1,
      loaded_latency_ms: null, loaded_jitter_ms: null, bytes_downloaded: 12_000_000, bytes_uploaded: 3_000_000,
    },
  ],
  active: null,
  test: {
    plan_id: `sha256:${'a'.repeat(64)}`,
    provider: 'Cloudflare',
    method: 'controller-host HTTPS transfer',
    provenance: 'controller-host',
    endpoint: 'speed.cloudflare.com',
    download_endpoint: 'https://speed.cloudflare.com/__down',
    upload_endpoint: 'https://speed.cloudflare.com/__up',
    estimated_bytes: 15_000_000,
    max_duration_seconds: 30,
  },
  limits: { max_history: 3 },
  disclosure: {
    vantage_point: 'controller-host',
    router_management_calls: false,
    router_changes: false,
    saturation_warning: 'The test may saturate the WAN while it runs.',
    privacy: 'The provider observes the controller public address and transfer metadata.',
  },
}

const clientPage = {
  clients: [{
    mac: '02:00:00:00:00:01',
    name: 'Fixture phone',
    ipv4: '192.168.1.20',
    first_seen: 1_787_999_000,
    last_seen: 1_788_000_000,
    blocked: false,
    connection: 'wireless',
    online: true,
    signal: -55,
    device_id: 1,
    scope: 'local',
  }],
  total: 1,
  limit: 500,
  offset: 0,
  facets: {
    presence: [{ value: 'online', count: 1 }],
    connection: [{ value: 'wireless', count: 1 }],
    scope: [{ value: 'local', count: 1 }],
  },
  note: 'Current fixture evidence is available',
  scope_note: '',
}

const site = {
  name: 'Fixture site',
  uuid: 'f8a258d7-3bf1-4099-a534-ce1f0a6cdd7c',
  wlans: [],
  meshes: [],
  uplinks: [],
  groups: [],
  networks: [{ id: 1, name: 'lan', vlan: 1, cidr: '192.168.1.1/24', zone: 'lan', enabled: true }],
  zones: [{ name: 'lan', forward_to: ['wan'], explicit: true }],
  policies: [],
  policy_sets: [{ id: 4, name: 'Trusted devices', members: ['02:00:00:00:00:01'] }],
  policy_capabilities: [
    { kind: 'firewall', available: true },
    { kind: 'route', available: true },
    { kind: 'fixed_ip', available: true },
    { kind: 'policy_set', available: true },
  ],
  problems: [],
  overrides: [],
  overridable: [],
  override_note: '',
}

const radios = {
  generated_at: 1_788_000_000_000,
  gaps: [],
  devices: [{
    device_id: 7,
    name: 'Fixture AP',
    status: { last_poll_ok: true, consecutive_failures: 0, stale: false },
    radios: [{
      radio_key: 'radio0',
      up: true,
      band: '5g',
      configured_channel: 'auto',
      htmode: 'VHT80',
      current_mhz: 5180,
      current_channel: 36,
      inventory_observed_at: 1_788_000_000_000,
      channels_observed_at: 1_788_000_000_000,
      stale: false,
      interfaces: [{ name: 'phy0-ap0', mode: 'ap' }],
      channels_known: true,
      channels: [
        { band: '5g', channel: 36, mhz: 5180, state: 'in-use', availability: 'enabled', in_use: true, restricted: false, dfs: null, excluded: null, flags: [] },
        { band: '5g', channel: 44, mhz: 5220, state: 'enabled', availability: 'enabled', in_use: false, restricted: false, dfs: null, excluded: null, flags: [] },
        { band: '5g', channel: 52, mhz: 5260, state: 'restricted', availability: 'restricted', in_use: false, restricted: true, dfs: null, excluded: null, flags: ['NO-IR'] },
        { band: '5g', channel: 60, mhz: 5300, state: 'unknown', availability: 'unknown', in_use: false, restricted: false, dfs: null, excluded: null, flags: [] },
      ],
      scan_capability: 'absent',
      latest_observations: [],
    }],
  }],
}

const accounts = {
  accounts: [{
    id: 1,
    username: 'operator',
    role: 'owner',
    role_label: 'Owner',
    enabled: true,
    created_at: 1_787_000_000,
    last_login_at: 1_788_000_000,
    active_session_count: 1,
  }],
  roles: [
    { value: 'owner', label: 'Owner', description: 'Full controller and account administration.' },
    { value: 'admin', label: 'Administrator', description: 'Full network administration.' },
    { value: 'operator', label: 'Operator', description: 'Operate the network.' },
    { value: 'viewer', label: 'Read only', description: 'View controller state.' },
  ],
}

interface ControllerFixtureOptions {
  statistics?: boolean
  accountRole?: 'owner' | 'admin' | 'operator' | 'viewer'
  updateStatus?: unknown
  dashboardGate?: Promise<void>
  updateGate?: Promise<void>
}

const alertFixture = () => ({
  rules: [], incidents: [], counts: { open_incidents: 0 }, evaluated_at: Math.floor(Date.now() / 1000),
  delivery: { configured: false, enabled: false, host: '', last_attempt_at: null, last_success_at: null, last_error: '' },
})

const firmwareFixture = {
  devices: [{ device_id: 1, name: 'Gateway', status: 'online', management_mode: 'managed',
    identity: { board_name: 'fixture,router', target: 'ramips/mt7621', rootfs_type: 'squashfs', release: 'OpenWrt 24.10.1' },
    identity_source: 'stored_capability_probe' }],
  checking: { source_url: 'https://downloads.openwrt.org/', scope: 'same-branch', note: 'Only checks the official catalogue when requested.' },
  agent: { available: true, installed_state: 'unknown', package_path: 'deploy/openwrt-agent', note: 'No helper is installed automatically.' },
  installation: { enabled: false, required_checks: ['Validate the exact image on the device.', 'Keep a recoverable configuration backup.'] },
}

const controllerUpdateFixture = {
  state: 'available',
  install_kind: 'unknown',
  current_version: 'v0.1.8',
  latest_version: '0.1.9',
  latest_tag: 'v0.1.9',
  release_url: 'https://github.com/aiden0rchad/oonfeeWRT/releases/tag/v0.1.9',
  update_available: true,
  checked_at: '2026-09-18T12:00:00Z',
  next_check_at: '2026-09-19T00:00:00Z',
  message: 'A newer published stable oonfeeWRT controller release is available.',
}

for (const width of [320, 1280]) {
  test(`${width}px device cards support search and a persistent list view`, async ({ page }) => {
    await page.setViewportSize({ width, height: 800 })
    const unexpected = await installControllerFixture(page, topology, { statistics: true })
    await page.goto('/devices')
    const views = page.getByRole('group', { name: 'Device presentation' })
    await expect(views.getByRole('button', { name: 'Cards' })).toHaveAttribute('aria-pressed', 'true')
    await expect(page.getByRole('button', { name: 'Open device Gateway' })).toBeVisible()
    await page.getByLabel('Search devices').fill('does-not-exist')
    await expect(page.getByRole('button', { name: 'Open device Gateway' })).toHaveCount(0)
    await page.getByRole('button', { name: 'Clear filters' }).click()
    await expect(page.getByRole('button', { name: 'Open device Gateway' })).toBeVisible()
    await views.getByRole('button', { name: 'List' }).click()
    await expect(page.getByRole('table', { name: 'Managed devices' })).toBeVisible()
    await page.reload()
    await expect(views.getByRole('button', { name: 'List' })).toHaveAttribute('aria-pressed', 'true')
    const overflow = await readOverflow(page)
    expect(overflow.document).toBeLessThanOrEqual(1)
    expect(overflow.main).toBeLessThanOrEqual(1)
    expect(unexpected).toEqual([])
  })

  test(`${width}px reports expose coverage and export an actual CSV`, async ({ page }) => {
    await page.setViewportSize({ width, height: 800 })
    const unexpected = await installControllerFixture(page, topology, { statistics: true })
    await page.goto('/reports')
    await expect(page.getByRole('heading', { level: 1, name: 'Insights' })).toBeVisible()
    await expect(page.getByRole('tab', { name: 'Reports', exact: true })).toHaveAttribute('aria-selected', 'true')
    await expect(page.locator('.report-metric')).toHaveCount(5)
    await expect(page.getByText('Unknown is not downtime', { exact: true })).toBeVisible()
    for (const metric of await page.locator('.report-metric').all()) {
      await expectWithinMain(page, metric)
      await expect(metric.locator('.report-coverage')).toContainText(/^\d{1,3}(,\d{3})* \/ \d{1,3}(,\d{3})* intervals observed$/)
      await expect(metric.locator('.report-value')).not.toHaveText('—')
    }
    await page.getByRole('button', { name: '30 days', exact: true }).click()
    await expect(page.locator('.report-coverage')).toHaveText(Array(5).fill('719 / 720 intervals observed'))
    const exportButton = page.getByRole('button', { name: 'Export CSV' })
    await expect(exportButton).toBeEnabled()
    const downloadPromise = page.waitForEvent('download')
    await exportButton.click()
    const download = await downloadPromise
    expect(download.suggestedFilename()).toMatch(/^oonfeewrt-report-\d{4}-\d{2}-\d{2}\.csv$/)
    expect(await download.failure()).toBeNull()
    const overflow = await readOverflow(page)
    expect(overflow.document).toBeLessThanOrEqual(1)
    expect(overflow.main).toBeLessThanOrEqual(1)
    expect(unexpected).toEqual([])
  })
}

test('owner creates a disabled alert rule without enabling or contacting a webhook', async ({ page }) => {
  const unexpected = await installControllerFixture(page, topology, { statistics: true })
  const submitted: unknown[] = []
  await page.route('**/api/v1/alerts/rules', async (route) => {
    expect(route.request().method()).toBe('POST')
    const body = route.request().postDataJSON()
    submitted.push(body)
    await route.fulfill({ status: 201, json: { id: 1, ...body, state: 'disabled', since: null, value: null, observed_at: null, reason: 'Rule is disabled' } })
  })
  await page.goto('/alerts')
  await page.getByRole('button', { name: 'Create rule' }).click()
  await page.getByLabel('Rule name', { exact: true }).fill('Gateway offline')
  await expect(page.getByLabel('Enable this rule')).not.toBeChecked()
  await page.getByRole('button', { name: 'Save rule', exact: true }).click()
  await expect(page.getByText('Alert rule saved.', { exact: true })).toBeVisible()
  expect(submitted).toEqual([{ name: 'Gateway offline', condition: 'device_offline', device_id: 1, threshold: 0, hold_seconds: 300, cooldown_seconds: 3600, enabled: false }])
  expect(unexpected).toEqual([])
})

test('viewer alerts preserve open incidents when current evidence is unknown and stale', async ({ page }) => {
  const unexpected = await installControllerFixture(page, topology, { statistics: true, accountRole: 'viewer' })
  await page.route('**/api/v1/alerts', (route) => route.fulfill({ json: {
    ...alertFixture(), evaluated_at: Math.floor(Date.now() / 1000) - 600, counts: { open_incidents: 101 },
    rules: [{ id: 1, name: 'Gateway offline', condition: 'device_offline', device_id: 1, threshold: 0,
      hold_seconds: 300, cooldown_seconds: 3600, enabled: true, state: 'unknown', since: null, value: null, observed_at: null, reason: 'Waiting for fresh evidence' }],
  } }))
  await page.goto('/alerts')
  await expect(page.getByText('Awaiting evidence', { exact: true })).toBeVisible()
  await expect(page.locator('.alerts-summary').getByText('101', { exact: true })).toBeVisible()
  await expect(page.getByText(/Rule evaluation is not recent/)).toBeVisible()
  await expect(page.getByRole('button', { name: 'Create rule' })).toHaveCount(0)
  await expect(page.getByRole('button', { name: 'Save delivery settings' })).toHaveCount(0)
  expect(unexpected).toEqual([])
})

test('firmware catalogue checks are explicit and a failed retry removes stale success', async ({ page }) => {
  const unexpected = await installControllerFixture(page, topology, { statistics: true })
  let checks = 0
  await page.route('**/api/v1/devices/1/firmware/check', async (route) => {
    expect(route.request().method()).toBe('POST')
    checks++
    await route.fulfill(checks === 1 ? { json: { device_id: 1, result: { state: 'current', checked_at: new Date().toISOString(), message: 'No newer maintenance release in this branch.', latest_version: '24.10.1' } } }
      : { status: 503, json: { error: 'Catalogue unavailable' } })
  })
  await page.goto('/firmware')
  // Old: h1 "Settings". New: "Settings / Firmware", Firmware being the h1.
  await expect(page.getByRole('heading', { level: 1 })).toHaveText('Firmware')
  await expect(page.getByRole('tab', { name: 'Firmware', exact: true })).toHaveAttribute('aria-selected', 'true')
  const check = page.getByRole('button', { name: 'Check OpenWrt catalogue' })
  await expect(check).toBeVisible()
  expect(checks).toBe(0)
  await expect(page.getByText('No automatic upgrades', { exact: true })).toBeVisible()
  await check.click()
  await expect(page.getByText('Current in this branch', { exact: true })).toBeVisible()
  await check.click()
  await expect(page.getByText(/Check failed: Catalogue unavailable/)).toBeVisible()
  await expect(page.getByText('Current in this branch', { exact: true })).toHaveCount(0)
  expect(checks).toBe(2)
  expect(unexpected).toEqual([])
})

test('mobile navigation traps focus, supports Escape, and reaches the new workspaces', async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 568 })
  const unexpected = await installControllerFixture(page, topology, { statistics: true })
  await page.goto('/')
  const open = page.getByRole('button', { name: 'Open navigation', exact: true })
  const nav = page.getByRole('navigation', { name: 'Main navigation' })
  await open.click()
  const close = nav.getByRole('button', { name: 'Close navigation', exact: true })
  // The drawer opens on the current destination; the rail is one tab stop, so
  // the close button and that destination are the whole focus loop.
  const current = nav.getByRole('button', { name: 'Dashboard', exact: true })
  await expect(current).toBeFocused()
  await expect(page.getByRole('main', { includeHidden: true })).toHaveAttribute('inert', '')
  await page.keyboard.press('Shift+Tab')
  await expect(close).toBeFocused()
  await page.keyboard.press('Shift+Tab')
  await expect(current).toBeFocused()
  await page.keyboard.press('Tab')
  await expect(close).toBeFocused()
  await page.keyboard.press('Escape')
  await expect(open).toBeFocused()
  await expect(page.getByRole('main')).not.toHaveAttribute('inert')
  for (const name of ['Devices', 'Clients', 'Insights', 'Settings']) {
    await open.click()
    await nav.getByRole('button', { name, exact: true }).click()
    await expect(open).toHaveAttribute('aria-expanded', 'false')
    await expect(page.getByRole('heading', { name, exact: true, level: 1 })).toBeVisible()
    expect((await readOverflow(page)).document).toBeLessThanOrEqual(1)
  }
  // Reports, Alerts and Logs are Insights tabs, each its own URL.
  await open.click()
  await nav.getByRole('button', { name: 'Insights', exact: true }).click()
  for (const name of ['Reports', 'Alerts', 'Logs']) {
    await page.getByRole('tab', { name, exact: true }).click()
    await expect(page).toHaveURL(new RegExp(`/${name.toLowerCase()}$`))
    await expect(page.getByRole('heading', { name: 'Insights', exact: true, level: 1 })).toBeVisible()
    expect((await readOverflow(page)).document).toBeLessThanOrEqual(1)
  }
  await open.click()
  await expect(nav.getByRole('button', { name: 'Firmware', exact: true })).toHaveCount(0)
  await expect(nav.getByRole('button', { name: 'Integrations', exact: true })).toHaveCount(0)
  await expect(nav.getByRole('button', { name: 'Accounts', exact: true })).toHaveCount(0)
  await page.keyboard.press('Escape')
  await expect(open).toBeFocused()
  for (const theme of ['dark', 'light'] as const) {
    await chooseTheme(page, theme)
    await open.click()
    for (const control of [nav.getByRole('button', { name: 'Settings', exact: true }), nav.getByRole('button', { name: 'Insights', exact: true }), close]) {
      const box = await control.boundingBox()
      expect(box!.height).toBeGreaterThanOrEqual(40)
      expect(box!.width).toBeGreaterThanOrEqual(40)
    }
    await page.keyboard.press('Escape')
    await expect(open).toBeFocused()
  }
  await openAccounts(page)
  await expect(page).toHaveURL(/\/accounts$/)
  await expect(page.getByRole('heading', { name: 'Accounts', exact: true, level: 1 })).toBeVisible()
  expect(unexpected).toEqual([])
})

test('controller update modal traps focus, survives delayed dashboard data, snoozes on Escape, and deep-links in both themes', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 720 })
  // System preference: the shell follows it until a person chooses.
  await page.emulateMedia({ colorScheme: 'dark' })
  let releaseDashboard!: () => void
  const dashboardGate = new Promise<void>((resolve) => { releaseDashboard = resolve })
  const unexpected = await installControllerFixture(page, topology, {
    statistics: true,
    updateStatus: controllerUpdateFixture,
    dashboardGate,
  })
  await page.goto('/')

  const dialog = page.getByRole('dialog', { name: 'A newer oonfeeWRT version is available' })
  const close = dialog.getByRole('button', { name: 'Close update notice' })
  const instructions = dialog.getByRole('button', { name: 'How to update' })
  await expect(dialog).toBeVisible()
  await expect(close).toBeFocused()
  await page.keyboard.press('Shift+Tab')
  await expect(instructions).toBeFocused()
  await page.keyboard.press('Tab')
  await expect(close).toBeFocused()
  await expect(page.locator('html')).toHaveAttribute('data-theme', 'dark')
  let box = await dialog.boundingBox()
  expect(box).not.toBeNull()
  expect(box!.x).toBeGreaterThanOrEqual(0)
  expect(box!.y).toBeGreaterThanOrEqual(0)
  expect(box!.x + box!.width).toBeLessThanOrEqual(1280)
  expect(box!.y + box!.height).toBeLessThanOrEqual(720)

  releaseDashboard()
  await expect(page.getByRole('heading', { level: 1, name: 'Recent warnings need review.' })).toBeVisible()
  await expect(close).toBeFocused()
  await page.keyboard.press('Escape')
  await expect(dialog).toBeHidden()
  const snooze = await page.evaluate(() => {
    const key = Object.keys(localStorage).find((key) => key.endsWith(':snoozed-until'))!
    return { remaining: Number(localStorage.getItem(key)) - Date.now(), skipped: localStorage.getItem(key.replace(':snoozed-until', '')) }
  })
  expect(snooze.remaining).toBeGreaterThan(6 * 24 * 60 * 60_000)
  expect(snooze.skipped).toBeNull()
  const settings = page.getByRole('button', { name: 'Settings', exact: true })
  await expect(settings).toHaveAttribute('aria-describedby', 'controller-update-navigation-status')
  const dot = settings.locator('.controller-update-nav-dot')
  // A 6 px dot with no digit: the spoken text is the description above.
  await expect(dot).toBeVisible()
  await expect(dot).toHaveText('')
  await page.getByRole('button', { name: 'Expand navigation' }).click()
  await expect(settings).toContainText('Settings')
  await expect(dot).toBeVisible()

  await page.reload()
  await expect(dialog).toBeHidden()
  await expect(settings).toHaveAttribute('aria-describedby', 'controller-update-navigation-status')
  await chooseTheme(page, 'light')
  await page.evaluate(() => {
    for (let index = localStorage.length - 1; index >= 0; index--) {
      const key = localStorage.key(index)
      if (key?.endsWith(':snoozed-until')) localStorage.setItem(key, String(Date.now() - 1))
    }
  })
  await page.reload()
  await expect(page.locator('html')).toHaveAttribute('data-theme', 'light')
  await expect(dialog).toBeVisible()
  await expect(close).toBeFocused()
  box = await dialog.boundingBox()
  expect(box).not.toBeNull()
  expect(box!.x + box!.width).toBeLessThanOrEqual(1280)
  expect(box!.y + box!.height).toBeLessThanOrEqual(720)

  await instructions.click()
  await expect(dialog).toBeHidden()
  await expect(page).toHaveURL(/\/settings\?section=updates$/)
  // Old: h1 "Settings". New: "Settings / Updates", Updates being the h1.
  await expect(page.getByRole('heading', { level: 1, name: 'Updates', exact: true })).toBeFocused()
  await expect(page.getByRole('tab', { name: 'Updates', exact: true })).toHaveAttribute('aria-selected', 'true')
  await expect(page.getByText('OONFEE_VERSION=v0.1.9', { exact: true })).toBeVisible()
  await expect(page.getByText(/docker compose pull oonfeewrt/)).toBeVisible()
  expect(unexpected).toEqual([])
})

for (const kind of ['container', 'binary', 'unknown'] as const) {
  test(`controller update guidance matches ${kind} installs and Check now uses POST`, async ({ page }) => {
    const unexpected = await installControllerFixture(page, topology, {
      updateStatus: { ...controllerUpdateFixture, install_kind: kind },
    })
    let checks = 0
    await page.route('**/api/v1/updates/check', async (route) => {
      expect(route.request().method()).toBe('POST')
      checks++
      await route.fulfill({ json: { ...controllerUpdateFixture, install_kind: kind } })
    })
    await page.goto('/')
    const dialog = page.getByRole('dialog', { name: 'A newer oonfeeWRT version is available' })
    await expect(dialog).toBeVisible()
    await expect(dialog.getByText(/For Docker Compose/)).toHaveCount(kind === 'container' ? 1 : 0)
    await dialog.getByRole('button', { name: 'How to update' }).click()
    await expect(page.getByRole('heading', { name: 'Docker Compose', exact: true })).toHaveCount(kind !== 'binary' ? 1 : 0)
    await expect(page.getByRole('heading', { name: 'Standalone binary', exact: true })).toHaveCount(kind !== 'container' ? 1 : 0)
    await page.getByRole('button', { name: 'Check now' }).click()
    await expect(page.getByText('Checked a moment ago — try again in a minute.')).toBeVisible()
    expect(checks).toBe(1)
    expect(unexpected).toEqual([])
  })
}

test('viewers see update navigation and instructions without a first-load dialog or Check now', async ({ page }) => {
  const unexpected = await installControllerFixture(page, topology, {
    accountRole: 'viewer', updateStatus: controllerUpdateFixture,
  })
  await page.goto('/settings?section=updates')
  await expect(page.getByText('Update available — v0.1.9', { exact: true })).toBeVisible()
  await expect(page.getByRole('dialog')).toHaveCount(0)
  await expect(page.getByRole('button', { name: 'Settings', exact: true })).toHaveAttribute('aria-describedby', 'controller-update-navigation-status')
  await expect(page.getByText(/Ask the deployment owner/)).toBeVisible()
  await expect(page.getByRole('button', { name: 'Check now' })).toHaveCount(0)
  expect(unexpected).toEqual([])
})

test('an arriving controller update closes the mobile drawer before opening its modal', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 })
  let releaseUpdate!: () => void
  const updateGate = new Promise<void>((resolve) => { releaseUpdate = resolve })
  const unexpected = await installControllerFixture(page, topology, {
    updateStatus: controllerUpdateFixture,
    updateGate,
  })
  await page.goto('/')

  const open = page.getByRole('button', { name: 'Open navigation', exact: true, includeHidden: true })
  const navigation = page.getByRole('navigation', { name: 'Main navigation', includeHidden: true })
  await open.click()
  await expect(navigation).toHaveAttribute('data-mobile-open', 'true')
  await expect(navigation.getByRole('button', { name: 'Dashboard', exact: true })).toBeFocused()
  releaseUpdate()

  const dialog = page.getByRole('dialog', { name: 'A newer oonfeeWRT version is available' })
  await expect(dialog).toBeVisible()
  await expect(dialog.getByRole('button', { name: 'Close update notice' })).toBeFocused()
  await expect(navigation).toHaveAttribute('data-mobile-open', 'false')
  await expect(open).toHaveAttribute('aria-expanded', 'false')
  const box = await dialog.boundingBox()
  expect(box).not.toBeNull()
  expect(box!.x).toBeGreaterThanOrEqual(0)
  expect(box!.x + box!.width).toBeLessThanOrEqual(390)
  expect(box!.y + box!.height).toBeLessThanOrEqual(844)

  await page.keyboard.press('Escape')
  await expect(dialog).toBeHidden()
  await expect(navigation).toHaveAttribute('data-mobile-open', 'false')
  await expect(page.getByRole('main')).not.toHaveAttribute('inert')
  await open.click()
  await expect(page.getByRole('button', { name: 'Settings', exact: true }).locator('.controller-update-nav-dot')).toBeVisible()
  expect(unexpected).toEqual([])
})

test('an arriving controller update waits for an existing editor and Escape closes one dialog at a time', async ({ page }) => {
  let releaseUpdate!: () => void
  let releaseDetail!: () => void
  const updateGate = new Promise<void>((resolve) => { releaseUpdate = resolve })
  const detailGate = new Promise<void>((resolve) => { releaseDetail = resolve })
  const unexpected = await installControllerFixture(page, topology, {
    statistics: true,
    updateStatus: controllerUpdateFixture,
    updateGate,
  })
  await page.route('**/api/v1/devices/1', async (route) => {
    await detailGate
    await route.abort('blockedbyclient')
  })
  await page.goto('/devices')

  const device = page.getByRole('button', { name: 'Open device Gateway' })
  await device.click()
  const editor = page.getByRole('dialog', { name: 'Device' })
  const closeEditor = editor.getByRole('button', { name: 'Close', exact: true })
  await expect(editor).toBeVisible()
  await expect(closeEditor).toBeFocused()
  releaseUpdate()

  const update = page.getByRole('dialog', { name: 'A newer oonfeeWRT version is available' })
  await expect(page.locator('.controller-update-dialog')).toBeHidden()
  await expect(editor).toBeVisible()
  await expect(closeEditor).toBeFocused()
  const settings = page.getByRole('button', { name: 'Settings', exact: true })
  await expect(settings).toHaveAttribute('aria-describedby', 'controller-update-navigation-status')
  await expect(settings.locator('.controller-update-nav-dot')).toBeVisible()

  await page.keyboard.press('Escape')
  await expect(editor).toBeHidden()
  await expect(update).toBeVisible()
  await expect(update.getByRole('button', { name: 'Close update notice' })).toBeFocused()
  releaseDetail()
  await page.keyboard.press('Escape')
  await expect(update).toBeHidden()
  await expect(editor).toBeHidden()
  await expect(device).toBeFocused()
  expect(unexpected).toEqual([])
})

test('dismissing a delayed controller update restores the previously focused form control', async ({ page }) => {
  let releaseUpdate!: () => void
  const updateGate = new Promise<void>((resolve) => { releaseUpdate = resolve })
  const unexpected = await installControllerFixture(page, topology, {
    updateStatus: controllerUpdateFixture,
    updateGate,
  })
  await page.goto('/accounts')

  const password = page.getByLabel('Current password', { exact: true })
  await password.focus()
  await expect(password).toBeFocused()
  releaseUpdate()
  const update = page.getByRole('dialog', { name: 'A newer oonfeeWRT version is available' })
  await expect(update).toBeVisible()
  await update.getByRole('button', { name: 'Remind me later', exact: true }).click()
  await expect(update).toBeHidden()
  await expect(password).toBeFocused()
  expect(unexpected).toEqual([])
})

test('Settings preserves firmware and integration deep links, history, and explicit checks', async ({ page }) => {
  const unexpected = await installControllerFixture(page, topology, { statistics: true })
  const serviceRequests: string[] = []
  page.on('request', (request) => {
    const path = new URL(request.url()).pathname
    if (path.includes('/firmware/check') || path.includes('/integrations/') && request.method() !== 'GET') {
      serviceRequests.push(`${request.method()} ${path}`)
    }
  })
  const navigation = page.getByRole('navigation', { name: 'Main navigation' })
  for (const [path, label] of [
    ['/firmware', 'Firmware'], ['/integrations', 'Integrations'],
    ['/settings?section=firmware', 'Firmware'], ['/settings?section=integrations', 'Integrations'],
  ]) {
    await page.goto(path)
    // Old: h1 "Settings". New: "Settings / <label>", the label being the h1.
    await expect(page.getByRole('heading', { level: 1 })).toHaveText(label)
    await expect(page.getByRole('tab', { name: label, exact: true })).toHaveAttribute('aria-selected', 'true')
    await expect(page).toHaveTitle(`${label} · Settings — oonfeeWRT`)
    await expect(navigation.getByRole('button', { name: 'Settings', exact: true })).toHaveAttribute('aria-current', 'page')
    await expect(navigation.getByRole('button', { name: label, exact: true })).toHaveCount(0)
    if (label === 'Firmware') await expect(page.getByRole('button', { name: 'Check OpenWrt catalogue' })).toBeVisible()
    else await expect(page.getByText('https://dns.example', { exact: true })).toBeVisible()
  }

  await page.getByRole('tab', { name: 'Firmware', exact: true }).click()
  await expect(page).toHaveURL(/\/settings\?section=firmware$/)
  await page.getByRole('tab', { name: 'Network', exact: true }).click()
  await expect(page).toHaveURL(/\/settings$/)
  await page.goBack()
  await expect(page.getByRole('tab', { name: 'Firmware', exact: true })).toHaveAttribute('aria-selected', 'true')
  await page.goBack()
  await expect(page.getByRole('tab', { name: 'Integrations', exact: true })).toHaveAttribute('aria-selected', 'true')
  await page.goForward()
  await expect(page.getByRole('tab', { name: 'Firmware', exact: true })).toHaveAttribute('aria-selected', 'true')
  await page.reload()
  await expect(page.getByRole('tab', { name: 'Firmware', exact: true })).toHaveAttribute('aria-selected', 'true')
  await page.getByRole('tab', { name: 'Firmware', exact: true }).focus()
  await page.getByRole('tab', { name: 'Firmware', exact: true }).press('ArrowRight')
  await expect(page).toHaveURL(/\/settings\?section=integrations$/)
  await expect(page.getByText('https://dns.example', { exact: true })).toBeVisible()
  await page.evaluate(() => new Promise<void>((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve()))))
  await expect(page.getByRole('tab', { name: 'Integrations', exact: true })).toBeFocused()
  expect(serviceRequests).toEqual([])
  expect(unexpected).toEqual([])
})

test('viewer Settings links retain read-only firmware and integration controls', async ({ page }) => {
  const unexpected = await installControllerFixture(page, topology, { statistics: true, accountRole: 'viewer' })
  await page.goto('/settings?section=firmware')
  await expect(page.getByRole('heading', { name: 'Gateway', exact: true })).toBeVisible()
  await expect(page.getByRole('button', { name: 'Check OpenWrt catalogue' })).toHaveCount(0)
  await page.getByRole('tab', { name: 'Integrations', exact: true }).click()
  await expect(page.getByText('https://dns.example', { exact: true })).toBeVisible()
  for (const name of ['Edit connection', 'Check AdGuard', 'Check WireGuard']) {
    await expect(page.getByRole('button', { name, exact: true })).toHaveCount(0)
  }
  for (const name of ['Diagnostics', 'Backup & Restore']) {
    await expect(page.getByRole('tab', { name, exact: true })).toHaveCount(0)
  }
  await expect(page.getByRole('tab', { name: 'Updates', exact: true })).toBeVisible()
  expect(unexpected).toEqual([])
})

test('denied Settings links replace history so Back does not trap viewers', async ({ page }) => {
  const unexpected = await installControllerFixture(page, topology, { accountRole: 'viewer' })
  await page.goto('/topology')
  await expect(page.getByRole('heading', { level: 1, name: 'Topology' })).toBeVisible()
  const previousHistoryLength = await page.evaluate(() => history.length)
  await page.goto('/settings?section=backups')
  await expect(page).toHaveURL(/\/settings$/)
  await expect(page.getByRole('tab', { name: 'Network', exact: true })).toHaveAttribute('aria-selected', 'true')
  await expect(page.getByRole('tab', { name: 'Backup & Restore', exact: true })).toHaveCount(0)
  expect(await page.evaluate(() => history.length)).toBe(previousHistoryLength + 1)

  await page.goBack()
  await expect(page).toHaveURL(/\/topology$/)
  await expect(page.getByRole('heading', { level: 1, name: 'Topology' })).toBeVisible()
  await page.goForward()
  await expect(page).toHaveURL(/\/settings$/)
  await expect(page.getByRole('tab', { name: 'Network', exact: true })).toHaveAttribute('aria-selected', 'true')
  await page.goBack()
  await expect(page).toHaveURL(/\/topology$/)
  expect(unexpected).toEqual([])
})

for (const theme of ['dark', 'light'] as const) {
  test(`${theme} rail keeps eight destinations in order, the brand mark, and a persistent collapse`, async ({ page }) => {
    await page.setViewportSize({ width: 1280, height: 720 })
    const unexpected = await installControllerFixture(page)
    await page.goto('/topology')
    await chooseTheme(page, theme)
    const navigation = page.getByRole('navigation', { name: 'Main navigation' })
    const avatar = page.getByRole('button', { name: 'Account menu: operator, Owner', exact: true })
    const mark = navigation.locator('.app-brand-link > svg')
    await expect(mark).toBeVisible()
    await expect(mark).toHaveAttribute('viewBox', '0 0 24 24')
    await expect(mark).toHaveAttribute('aria-hidden', 'true')
    await expect(mark.locator('circle')).toHaveCount(3)
    await expect(navigation).toHaveAttribute('data-expanded', 'false')
    expect((await navigation.boundingBox())!.width).toBe(56)
    const destinations = navigation.locator('.app-nav-item:not(.app-nav-toggle)')
    await expect(destinations).toHaveCount(8)
    await expect(destinations.getByText(/./)).toHaveCount(0)
    expect(await destinations.evaluateAll((items) => items.map((item) => item.getAttribute('aria-label'))))
      .toEqual(['Dashboard', 'Devices', 'Clients', 'Topology', 'Radios', 'Policy', 'Insights', 'Settings'])
    await expect(navigation.getByRole('button', { name: 'Topology', exact: true })).toHaveAttribute('aria-current', 'page')

    await navigation.getByRole('button', { name: 'Expand navigation' }).click()
    await expect(navigation).toHaveAttribute('data-expanded', 'true')
    expect((await navigation.boundingBox())!.width).toBe(184)
    await expect(navigation.locator('.app-brand-name')).toHaveText('oonfeeWRT')
    expect(await destinations.allTextContents()).toEqual(['Dashboard', 'Devices', 'Clients', 'Topology', 'Radios', 'Policy', 'Insights', 'Settings'])
    expect((await navigation.getByRole('button', { name: 'Topology', exact: true }).boundingBox())!.height).toBe(40)
    await page.reload()
    await expect(navigation).toHaveAttribute('data-expanded', 'true')
    await navigation.getByRole('button', { name: 'Collapse navigation' }).click()
    await page.reload()
    await expect(navigation).toHaveAttribute('data-expanded', 'false')
    await expect(avatar).toHaveAccessibleName('Account menu: operator, Owner')
    await avatar.click()
    const menu = page.getByRole('dialog', { name: 'Account', exact: true })
    await expect(menu.getByText('operator', { exact: true })).toBeVisible()
    await expect(menu.getByText('Owner', { exact: true })).toBeVisible()
    await menu.getByRole('link', { name: 'Account', exact: true }).click()
    await expect(page.getByRole('heading', { name: 'Accounts', exact: true, level: 1 })).toBeVisible()
    expect((await readOverflow(page)).document).toBeLessThanOrEqual(1)
    expect(unexpected).toEqual([])
  })
}

test.describe('coarse-pointer shell', () => {
  test.use({ hasTouch: true, viewport: { width: 1280, height: 720 } })

  test('collapsed navigation and profile retain 44px touch targets', async ({ page }) => {
    const unexpected = await installControllerFixture(page)
    await page.goto('/topology')
    expect(await page.evaluate(() => matchMedia('(pointer: coarse)').matches)).toBe(true)
    const navigation = page.getByRole('navigation', { name: 'Main navigation' })
    await expect(navigation).toHaveAttribute('data-expanded', 'false')
    for (const control of [
      navigation.getByRole('button', { name: 'Expand navigation', exact: true }),
      navigation.getByRole('button', { name: 'Settings', exact: true }),
      page.getByRole('button', { name: 'Account menu: operator, Owner', exact: true }),
    ]) {
      const box = await control.boundingBox()
      expect(box!.height).toBeGreaterThanOrEqual(44)
      expect(box!.width).toBeGreaterThanOrEqual(44)
    }
    expect(unexpected).toEqual([])
  })

  test('controller update close stays touch-sized inside a narrow modal', async ({ page }) => {
    const viewport = { width: 320, height: 568 }
    await page.setViewportSize(viewport)
    const unexpected = await installControllerFixture(page, topology, { updateStatus: controllerUpdateFixture })
    await page.goto('/')
    expect(await page.evaluate(() => matchMedia('(pointer: coarse)').matches)).toBe(true)

    const dialog = page.getByRole('dialog', { name: 'A newer oonfeeWRT version is available' })
    const close = dialog.getByRole('button', { name: 'Close update notice' })
    await expect(dialog).toBeVisible()
    const closeBox = await close.boundingBox()
    expect(closeBox!.width).toBeGreaterThanOrEqual(44)
    expect(closeBox!.height).toBeGreaterThanOrEqual(44)
    const dialogBox = await dialog.boundingBox()
    expect(dialogBox!.x).toBeGreaterThanOrEqual(0)
    expect(dialogBox!.y).toBeGreaterThanOrEqual(0)
    expect(dialogBox!.x + dialogBox!.width).toBeLessThanOrEqual(viewport.width)
    expect(dialogBox!.y + dialogBox!.height).toBeLessThanOrEqual(viewport.height)

    await close.click()
    await expect(dialog).toBeHidden()
    expect(unexpected).toEqual([])
  })
})

test('installed app shows a static offline page without caching controller data', async ({ page, context }) => {
  const unexpected = await installControllerFixture(page)
  await page.goto('/')
  await expect(page.getByRole('heading', { level: 1, name: 'Dashboard' })).toBeVisible()
  // Vite development intentionally does not register the production worker.
  // Register that same static worker explicitly on this isolated fixture origin.
  await page.evaluate(async () => {
    await navigator.serviceWorker.register('/sw.js')
    await navigator.serviceWorker.ready
    if (!navigator.serviceWorker.controller) await new Promise<void>((resolve) => {
      navigator.serviceWorker.addEventListener('controllerchange', () => resolve(), { once: true })
    })
  })
  await context.setOffline(true)
  try {
    const response = await page.goto('/devices')
    expect(response?.status()).toBe(503)
    expect(response?.headers()['cache-control']).toBe('no-store')
    await expect(page.getByRole('heading', { name: 'Your controller is unreachable' })).toBeVisible()
    await expect(page.getByText(/Nothing has been changed or queued while offline/)).toBeVisible()
    expect(await page.evaluate(() => caches.keys())).toEqual([])
    expect(unexpected).toEqual([])
  } finally { await context.setOffline(false) }
})

const statisticsDevices = {
  devices: [{
    id: 1,
    mac: '02:00:00:00:01:01',
    name: 'Gateway',
    host: '192.168.1.1',
    role: 'gateway',
    functions: ['gateway'],
    management_mode: 'managed',
    adopted: true,
    adopted_at: 1_787_000_000,
    class: 'router',
    firmware: 'OpenWrt 24.10.2',
    last_seen: 1_788_000_000,
    poll_state: 'healthy',
    status: 'online',
  }],
}

const statisticsCatalog = {
  series: {
    sys_load1: [''],
    sys_mem_pct: [''],
    iface_rx_bps: ['wan'],
    iface_tx_bps: ['wan'],
    radio_utilization_pct: ['radio0'],
  },
}

function statisticsSeries(url: URL) {
  const kind = url.pathname.split('/').at(-1) ?? ''
  const key = url.searchParams.get('key') ?? ''
  const deviceID = Number(url.searchParams.get('device_id'))
  const from = Number(url.searchParams.get('from'))
  const to = Number(url.searchParams.get('to'))
  const hourly = to - from > 7 * 24 * 60 * 60
  const resolution = hourly ? '1h' : '5m'
  const bucketSeconds = hourly ? 60 * 60 : 5 * 60
  const first = Math.ceil(from / bucketSeconds) * bucketSeconds
  const points = []
  let index = 0

  for (let ts = first; ts + bucketSeconds <= to; ts += bucketSeconds, index++) {
    // One deliberate hole proves the page distinguishes missing evidence from zero.
    if (index === 2) continue
    const avg = kind === 'iface_rx_bps' ? 1_250_000 + (index % 12) * 22_000
      : kind === 'iface_tx_bps' ? 340_000 + (index % 9) * 11_000
        : kind === 'site_wan_latency_ms' ? 18 + (index % 7) * 0.4
          : kind === 'site_wan_loss_pct' ? (index % 97 === 0 ? 1.5 : 0)
            : kind === 'site_wan_up' ? (index === 5 ? 0 : 1)
              : kind === 'sys_load1' ? 0.24 + (index % 8) * 0.03
                : kind === 'sys_mem_pct' ? 61 + (index % 5) * 0.25
                  : kind === 'radio_utilization_pct' ? 32 + (index % 11)
                    : 0
    const spread = kind === 'site_wan_up' ? 0 : Math.max(Math.abs(avg) * 0.04, 0.05)
    points.push({ ts, avg, min: Math.max(0, avg - spread), max: avg + spread, cnt: hourly ? 12 : 1 })
  }

  return { device_id: deviceID, kind, key, resolution, points }
}

async function installControllerFixture(
  page: Page,
  topologyResponse: unknown = topology,
  options: ControllerFixtureOptions = {},
) {
  const unexpectedRequests: string[] = []
  const accountRole = options.accountRole ?? 'owner'
  const accountRoleLabel = accounts.roles.find((role) => role.value === accountRole)!.label
  await page.addInitScript(() => {
    class FixtureWebSocket {
      static readonly OPEN = 1
      readyState = 0
      onopen: ((event: Event) => void) | null = null
      onmessage: ((event: MessageEvent) => void) | null = null
      onclose: ((event: Event) => void) | null = null
      onerror: ((event: Event) => void) | null = null

      constructor() {
        queueMicrotask(() => {
          this.readyState = FixtureWebSocket.OPEN
          this.onopen?.(new Event('open'))
        })
      }

      send() {}

      close() {
        this.readyState = 3
        this.onclose?.(new Event('close'))
      }
    }
    Object.defineProperty(window, 'WebSocket', { value: FixtureWebSocket })
  })

  await page.route('**/*', async (route) => {
    const url = new URL(route.request().url())
    if (url.origin !== 'http://127.0.0.1:4173') {
      unexpectedRequests.push(`${route.request().method()} ${url.href}`)
      await route.abort('blockedbyclient')
      return
    }
    if (!url.pathname.startsWith('/api/')) {
      await route.continue()
      return
    }
    const path = url.pathname
    if (path === '/api/v1/dashboard' && options.dashboardGate) await options.dashboardGate
    if (path === '/api/v1/updates' && options.updateGate) await options.updateGate
    const responses: Record<string, unknown> = {
      '/api/v1/setup': { needs_setup: false },
      '/api/v1/session': {
        admin_id: 1,
        username: 'operator',
        role: accountRole,
        role_label: accountRoleLabel,
        csrf: 'fixture',
        reauthenticated_until: null,
      },
      '/api/v1/dashboard': dashboard,
      '/api/v1/updates': options.updateStatus ?? {
        state: 'unknown', current_version: 'dev', update_available: false,
        message: 'Synthetic development build; no public release request was made.',
      },
      '/api/v1/alerts': alertFixture(),
      '/api/v1/firmware': firmwareFixture,
      '/api/v1/integrations/adguard': {
        configured: true, url: 'https://dns.example', username: 'service',
        has_password: true, tls_fingerprint: '',
      },
      '/api/v1/devices': options.statistics ? statisticsDevices : { devices: [] },
      ...(options.statistics ? { '/api/v1/devices/1/series': statisticsCatalog } : {}),
      '/api/v1/clients': clientPage,
      '/api/v1/events': {
        events: [{
          ID: 1,
          TS: 1_788_000_000,
          DeviceID: 1,
          Category: 'system',
          Severity: 'warning',
          Event: 'openwrt.ipv6_ra_no_default_route',
          Detail: {
            message: 'odhcpd[81]: No default route present, setting ra_lifetime to 0!',
            priority: 28,
            occurrences: 37,
          },
          Source: 'openwrt-logd',
          SourceID: '81',
          SourceBoot: 'fixture',
          IngestedAt: 1_788_000_000_000,
          ClientMAC: '',
          Action: '',
          Direction: '',
          InIface: '',
          OutIface: '',
          SrcIP: '',
          DstIP: '',
          SrcPort: null,
          DstPort: null,
          ZoneIn: '',
          ZoneOut: '',
          PolicyID: null,
        }],
        total: 1,
        limit: 100,
        scope: 'general',
        next_before: null,
        facets: { category: [], severity: [] },
        conditions: [{
          event_id: 1,
          device_id: 1,
          state: 'recent',
          occurrences: 37,
          last_observed_at: 1_788_000_000_000,
        }],
        coverage: { complete: true, expected_devices: 0, observed_devices: 0, gaps: [] },
      },
      '/api/v1/speedtests': speedTests,
      '/api/v1/topology': topologyResponse,
      '/api/v1/site': site,
      '/api/v1/account': { account: { ...accounts.accounts[0], role: accountRole, role_label: accountRoleLabel } },
      '/api/v1/account/sessions': { sessions: [] },
      '/api/v1/accounts': accounts,
      '/api/v1/radios': radios,
      '/api/v1/discovery': { networks: [], skipped: [], hosts: 0 },
      '/api/v1/roaming/neighbours': { ran: false },
      '/api/v1/site/mesh-health': { links: [], note: 'No configured mesh links.' },
    }
    const body = path.startsWith('/api/v1/stats/')
      ? options.statistics
        ? statisticsSeries(url)
        : { device_id: 7, kind: path.split('/').at(-1), key: 'radio0', resolution: '5m', points: [] }
      : responses[path]
    if (route.request().method() !== 'GET' || body === undefined) {
      unexpectedRequests.push(`${route.request().method()} ${path}`)
      await route.fulfill({ status: 500, json: { error: `unmocked fixture route: ${path}` } })
      return
    }
    await route.fulfill({
      status: 200,
      json: body,
      headers: { 'X-OonfeeWRT-Instance': 'desktop-layout-fixture' },
    })
  })
  return unexpectedRequests
}

/**
 * Type sizes are px tokens, so a 200% root size would change nothing. Doubling every
 * element's computed size is what a browser's text-only zoom does to them.
 */
async function doubleTextSizes(page: Page) {
  await page.evaluate(() => {
    const elements = [...document.querySelectorAll<HTMLElement>('body, body *')]
    const sizes = elements.map((element) => parseFloat(getComputedStyle(element).fontSize))
    elements.forEach((element, index) => { element.style.fontSize = `${sizes[index] * 2}px` })
  })
}

async function readOverflow(page: Page) {
  return page.evaluate(() => {
    const main = document.querySelector<HTMLElement>('#main-content')
    return {
      document: document.documentElement.scrollWidth - document.documentElement.clientWidth,
      main: main ? main.scrollWidth - main.clientWidth : Number.POSITIVE_INFINITY,
    }
  })
}

/** Switches the theme through the real avatar menu, as a person does. */
async function chooseTheme(page: Page, theme: 'light' | 'dark') {
  await page.getByRole('button', { name: /^Account menu:/ }).click()
  const menu = page.getByRole('dialog', { name: 'Account', exact: true })
  await menu.getByRole('radio', { name: theme === 'light' ? 'Light' : 'Dark', exact: true }).check()
  await page.keyboard.press('Escape')
  await expect(menu).toHaveCount(0)
  await expect(page.locator('html')).toHaveAttribute('data-theme', theme)
}

/** Opens Accounts from the avatar menu: it has no rail destination. */
async function openAccounts(page: Page) {
  await page.getByRole('button', { name: /^Account menu:/ }).click()
  await page.getByRole('dialog', { name: 'Account', exact: true }).getByRole('link', { name: 'Account', exact: true }).click()
}

async function expectWithinMain(page: Page, locator: Locator) {
  await locator.scrollIntoViewIfNeeded()
  const [main, element] = await Promise.all([
    page.locator('#main-content').boundingBox(),
    locator.boundingBox(),
  ])
  expect(main).not.toBeNull()
  expect(element).not.toBeNull()
  expect(element!.x).toBeGreaterThanOrEqual(main!.x - 1)
  expect(element!.x + element!.width).toBeLessThanOrEqual(main!.x + main!.width + 1)
}

async function contrastRatio(locator: Locator) {
  return locator.evaluate((element) => {
    const rgb = (value: string) => (value.match(/[\d.]+/g) ?? []).slice(0, 3).map(Number)
    const luminance = (value: string) => {
      const [red, green, blue] = rgb(value).map((channel) => {
        const normalized = channel / 255
        return normalized <= .04045 ? normalized / 12.92 : ((normalized + .055) / 1.055) ** 2.4
      })
      return .2126 * red + .7152 * green + .0722 * blue
    }
    const style = getComputedStyle(element)
    const foreground = luminance(style.color)
    const background = luminance(style.backgroundColor)
    return (Math.max(foreground, background) + .05) / (Math.min(foreground, background) + .05)
  })
}

for (const viewport of [{ width: 1280, height: 720 }, { width: 1440, height: 900 }]) {
  for (const theme of ['dark', 'light'] as const) {
    test(`${viewport.width}x${viewport.height} ${theme} Dashboard fits and discloses by keyboard`, async ({ page }) => {
      await page.setViewportSize(viewport)
      const unexpectedRequests = await installControllerFixture(page)
      await page.goto('/')

      const headline = page.getByRole('heading', { level: 1 })
      await expect(headline).toHaveText('Recent warnings need review.')
      await expect(page.locator('h1')).toHaveCount(1)
      await page.getByRole('button', { name: 'Expand navigation' }).click()
      await chooseTheme(page, theme)
      await expect(page.locator('html')).toHaveAttribute('data-theme', theme)

      // Twelve columns, each its own stack: Internet, Access points and Recent activity on the left,
      // Needs attention and Speed test on the right.
      const section = (name: string) => page.getByRole('region', { name, exact: true })
      const attention = section('Needs attention')
      await expect(attention.getByText('fixture.warning')).toBeVisible()
      const internet = section('Internet')
      const boxes = await Promise.all(['Internet', 'Needs attention', 'Access points', 'Speed test', 'Recent activity']
        .map(async (name) => (await section(name).boundingBox())!))
      expect(boxes[1].x).toBeGreaterThanOrEqual(boxes[0].x + boxes[0].width)
      expect(Math.abs(boxes[1].y - boxes[0].y)).toBeLessThanOrEqual(1)
      expect(boxes[2].y).toBeGreaterThanOrEqual(boxes[0].y + boxes[0].height)
      expect(boxes[3].x).toBeGreaterThanOrEqual(boxes[2].x + boxes[2].width)
      // No hole under the shorter Needs attention: Speed test follows it, not the bottom of Internet.
      expect(boxes[3].y - (boxes[1].y + boxes[1].height)).toBeLessThanOrEqual(17)
      expect(Math.abs(boxes[4].x - boxes[2].x)).toBeLessThanOrEqual(1)
      expect(boxes[4].y).toBeGreaterThanOrEqual(boxes[2].y + boxes[2].height)
      for (const name of ['Fleet summary', 'Internet', 'Needs attention', 'Access points', 'Speed test', 'Recent activity']) {
        await expectWithinMain(page, section(name))
      }

      // The reachability timeline and the traffic chart each carry a text alternative.
      await expect(internet.getByRole('img')).toHaveCount(2)
      expect((await internet.locator('.dash-chart-plot').boundingBox())!.height).toBe(200)
      const table = internet.locator('summary', { hasText: 'Show the figures as a table' })
      await table.focus()
      await table.press('Enter')
      const historyTable = internet.getByRole('region', { name: 'Internet history table' })
      await expect(historyTable.getByRole('row')).toHaveCount(73)
      await expectWithinMain(page, historyTable)
      await table.press('Enter')
      await expect(historyTable).toBeHidden()

      // An access point whose driver reports no airtime prints unknown with the reason, not a zero.
      const accessPoint = section('Access points').getByRole('row', { name: /Access point/ })
      await expect(accessPoint.getByRole('button', { name: 'Unknown: the radio driver does not report airtime' })).toBeVisible()

      const previous = section('Speed test').locator('summary', { hasText: 'Previous tests' })
      await previous.focus()
      await previous.press('Enter')
      await expect(page.getByLabel(/Throughput history for 3 completed tests/)).toBeVisible()
      await previous.press('Enter')

      const overflow = await readOverflow(page)
      expect(overflow.document).toBeLessThanOrEqual(1)
      expect(overflow.main).toBeLessThanOrEqual(1)

      const disclosure = internet.getByRole('button', { name: 'How is this measured?' })
      await expect(disclosure).toHaveAttribute('aria-expanded', 'false')
      await disclosure.focus()
      await disclosure.press('Enter')
      await expect(disclosure).toHaveAttribute('aria-expanded', 'true')
      const measured = page.getByRole('dialog', { name: 'How the internet figures are measured' })
      await expect(measured).toBeVisible()
      await expect(measured.getByText('ICMP ping to 1.1.1.1, sent from the gateway')).toBeVisible()
      await expectWithinMain(page, measured)
      const expandedOverflow = await readOverflow(page)
      expect(expandedOverflow.document).toBeLessThanOrEqual(1)
      expect(expandedOverflow.main).toBeLessThanOrEqual(1)
      await page.keyboard.press('Escape')
      await expect(measured).toBeHidden()
      await expect(disclosure).toBeFocused()
      expect(unexpectedRequests).toEqual([])
    })
  }
}

test('Dashboard keeps keyboard focus on a moved section when the width crosses 1024 px', async ({ page }) => {
  const unexpectedRequests = await installControllerFixture(page)
  const section = (name: string) => page.getByRole('region', { name, exact: true })
  const controls = [
    () => section('Needs attention').getByRole('button', { name: /fixture\.warning/ }),
    () => section('Recent activity').getByRole('link', { name: 'All events', exact: true }),
  ]
  for (const control of controls) {
    for (const [from, to] of [[1024, 1023], [1023, 1024]]) {
      await page.setViewportSize({ width: from, height: 800 })
      await page.goto('/')
      await control().focus()
      await expect(control()).toBeFocused()
      await page.setViewportSize({ width: to, height: 800 })
      // Two columns put Needs attention beside Internet; one column puts it above. The
      // sections remount after the resize event, so wait for the new placement.
      await expect.poll(async () => {
        const attention = await section('Needs attention').boundingBox()
        const internet = await section('Internet').boundingBox()
        if (!attention || !internet) return false
        return to >= 1024
          ? attention.x >= internet.x + internet.width
          : attention.y + attention.height <= internet.y
      }).toBe(true)
      await expect(control()).toBeFocused()
    }
  }
  expect(unexpectedRequests).toEqual([])
})

test('Internet chart time labels thin out instead of overflowing when text is doubled at 320 px', async ({ page }) => {
  const unexpectedRequests = await installControllerFixture(page)
  const readLabels = () => page.evaluate(() => {
    const row = document.querySelector<HTMLElement>('.dash-chart-times')!
    const plot = document.querySelector<HTMLElement>('.dash-chart-plot')!.getBoundingClientRect()
    const main = document.querySelector<HTMLElement>('#main-content')!
    const all = [...row.children]
    const shown = all.filter((label) => label.getClientRects().length > 0)
    // The text itself, not its box: a wrapped label's box is wider than its glyphs.
    const boxes = shown.map((label) => {
      const range = document.createRange()
      range.selectNodeContents(label)
      return range.getBoundingClientRect()
    })
    return {
      total: all.length,
      shown: shown.length,
      keepsEnds: shown[0] === all[0] && shown[shown.length - 1] === all[all.length - 1],
      insidePlot: boxes.every((box) => box.left >= plot.left - 0.5 && box.right <= plot.right + 0.5),
      overlapping: boxes.some((a, index) => boxes.slice(index + 1).some((b) =>
        a.left < b.right && b.left < a.right && a.top < b.bottom && b.top < a.bottom)),
      fontSize: parseFloat(getComputedStyle(row).fontSize),
      mainOverflow: main.scrollWidth - main.clientWidth,
    }
  })

  await page.setViewportSize({ width: 1440, height: 900 })
  await page.goto('/')
  await expect(page.locator('.dash-chart-times')).toBeVisible()
  const wide = await readLabels()
  expect(wide).toMatchObject({ total: 4, shown: 4, insidePlot: true, overlapping: false })
  expect(wide.mainOverflow).toBeLessThanOrEqual(0)

  await page.setViewportSize({ width: 320, height: 844 })
  await doubleTextSizes(page)
  const narrow = await readLabels()
  expect(narrow.fontSize).toBe(wide.fontSize * 2)
  expect(narrow.shown).toBeGreaterThanOrEqual(2)
  expect(narrow).toMatchObject({ keepsEnds: true, insidePlot: true, overlapping: false })
  expect(narrow.mainOverflow).toBeLessThanOrEqual(0)
  expect(unexpectedRequests).toEqual([])
})

test('Dashboard text keeps clear of itself when text is doubled at 320 px', async ({ page }) => {
  const unexpectedRequests = await installControllerFixture(page)
  // Rows long enough to wrap at this width, in both lists.
  const wrapping = 'fixture.warning that takes several lines to tell at this width'
  await page.route('**/api/v1/dashboard', (route) => route.fulfill({ json: {
    ...dashboard,
    recent_alert_events: [{ ...dashboard.recent_alert_events[0], Event: wrapping }],
    recent_events: [{ ID: 9, TS: Math.floor(dashboardObservedAt / 1000), DeviceID: 2, Category: 'system', Severity: 'info', Event: wrapping }],
  } }))
  const read = () => page.evaluate(() => {
    type Box = { left: number; right: number; top: number; bottom: number }
    // Text a sighted reader does not get: a closed disclosure's body, and anything clipped to a pixel.
    const unseen = (node: Node) => {
      let inSummary = false
      for (let element = node.parentElement; element; element = element.parentElement) {
        if (element.tagName === 'SUMMARY') inSummary = true
        if (element instanceof HTMLDetailsElement && !element.open && !inSummary) return true
        const box = element.getBoundingClientRect()
        if (box.width <= 1 && box.height <= 1) return true
      }
      return false
    }
    // One box per line of each text node: the glyphs' own extent, not the element's.
    const lineBoxes = (root: Element) => {
      const boxes: Box[] = []
      const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT)
      for (let node = walker.nextNode(); node; node = walker.nextNode()) {
        if (!node.textContent?.trim() || unseen(node)) continue
        const range = document.createRange()
        range.selectNodeContents(node)
        boxes.push(...[...range.getClientRects()].filter((box) => box.width > 0.5 && box.height > 0.5))
      }
      return boxes
    }
    const collisions = (root: Element | null | undefined) => {
      if (!root) return -1
      const boxes = lineBoxes(root)
      return boxes.reduce((count, a, index) => count + boxes.slice(index + 1).filter((b) =>
        a.left < b.right - 0.5 && b.left < a.right - 0.5 && a.top < b.bottom - 0.5 && b.top < a.bottom - 0.5).length, 0)
    }
    const section = (name: string) => [...document.querySelectorAll('main section')]
      .find((item) => item.querySelector('h2')?.textContent === name)
    const title = document.querySelector<HTMLElement>('.app-topbar .app-title-text')!
    const main = document.querySelector<HTMLElement>('#main-content')!
    // The names of the figure columns wherever they are printed: in the header row, or
    // beside each figure as the cell's generated label. A label has no box of its own to
    // read, so there the cell must hold everything it prints without overflowing.
    const table = section('Access points')!.querySelector('table')!
    const headers = [...table.querySelectorAll<HTMLElement>('thead th')]
      .filter((header) => !unseen(header.firstChild!))
      .map((header) => ({ text: header.textContent, cell: header }))
    const labels = [...table.querySelectorAll<HTMLElement>('tbody td')]
      .filter((cell) => !['none', 'normal'].includes(getComputedStyle(cell, '::before').content))
      .map((cell) => ({ text: cell.dataset.label, cell }))
    const names = [...headers, ...labels].map(({ text, cell }) => {
      const box = cell.getBoundingClientRect()
      const bounds = table.getBoundingClientRect()
      return {
        text,
        inside: cell.scrollWidth <= cell.clientWidth && box.left >= bounds.left - 0.5 && box.right <= bounds.right + 0.5
          && lineBoxes(cell).every((line) => line.left >= box.left - 0.5 && line.right <= box.right + 0.5),
      }
    })
    return {
      collisions: {
        headline: collisions(document.querySelector('main h1')),
        subline: collisions(document.querySelector('main h1 + p')),
        attention: collisions(section('Needs attention')),
        activity: collisions(section('Recent activity')),
        accessPoints: collisions(section('Access points')),
        title: collisions(title),
      },
      shownNames: [...new Set(names.map((name) => name.text))].sort(),
      namesOutside: names.filter((name) => !name.inside).map((name) => name.text),
      titleClipped: title.scrollHeight - title.clientHeight,
      titleFontSize: parseFloat(getComputedStyle(title).fontSize),
      mainOverflow: main.scrollWidth - main.clientWidth,
    }
  })
  const clear = { headline: 0, subline: 0, attention: 0, activity: 0, accessPoints: 0, title: 0 }
  const columnNames = ['Airtime, %', 'Avg clients', 'Client trend', 'Name']

  await page.setViewportSize({ width: 320, height: 844 })
  await page.goto('/')
  const accessPoints = page.getByRole('region', { name: 'Access points', exact: true })
  await expect(accessPoints.getByRole('button', { name: /^Access point/ })).toBeVisible()
  const plain = await read()
  expect(plain.collisions).toEqual(clear)
  expect(plain.shownNames).toEqual(columnNames)
  expect(plain.namesOutside).toEqual([])

  await doubleTextSizes(page)
  const doubled = await read()
  expect(doubled.titleFontSize).toBe(plain.titleFontSize * 2)
  expect(doubled.collisions).toEqual(clear)
  // Every figure column is still named on screen, and each name stays inside its own cell.
  expect(doubled.shownNames).toEqual(expect.arrayContaining(columnNames.filter((name) => name !== 'Name')))
  expect(doubled.namesOutside).toEqual([])
  expect(doubled.titleClipped).toBeLessThanOrEqual(0)
  expect(doubled.mainOverflow).toBeLessThanOrEqual(0)
  // The table is still a table to assistive technology, and the row still opens its device.
  await expect(accessPoints.getByRole('columnheader')).toHaveCount(4)
  expect(unexpectedRequests).toEqual([])
  await accessPoints.getByRole('button', { name: /^Access point/ }).click()
  await expect(page).toHaveURL(/\/devices/)
})

for (const width of [320, 768, 1280]) {
  test(`${width}px fleet summary is one strip of totals that keeps missing-evidence and exclusion details`, async ({ page }) => {
    await page.setViewportSize({ width, height: 800 })
    const unexpected = await installControllerFixture(page)
    await page.route('**/api/v1/dashboard', (route) => route.fulfill({ json: {
      ...dashboard, wireless_clients: 123456, wireless_clients_complete: false,
      upstream_devices: 123456, unscoped_devices: 789012,
    } }))
    await page.goto('/')

    const strip = page.getByRole('region', { name: 'Fleet summary' })
    const entries = strip.getByRole('listitem')
    await expect(entries).toHaveCount(3)
    // 4.9: one grouping convention ("1,240") for every count.
    const excluded = strip.getByText('123,456 upstream, 789,012 unplaced not counted', { exact: true })
    // The partial Wi-Fi count is withheld; the strip says it is unknown and why.
    const missing = strip.getByRole('button', { name: 'Unknown: one or more devices did not report their current station set' })
    for (const theme of ['dark', 'light'] as const) {
      await chooseTheme(page, theme)
      // No cards: an entry has no border or fill of its own.
      for (const entry of await entries.all()) {
        await expect(entry).toHaveCSS('border-top-width', '0px')
        await expect(entry).toHaveCSS('background-color', 'rgba(0, 0, 0, 0)')
      }
      await expect(page.locator('.dash')).not.toContainText('123,456 on Wi-Fi')
      for (const detail of [missing, excluded]) {
        await expect(detail).toBeVisible()
        await expectWithinMain(page, detail)
      }
      await missing.focus()
      await expect(page.getByRole('tooltip').filter({ hasText: 'one or more devices did not report their current station set' })).toBeVisible()
      await missing.press('Escape')
      await expectWithinMain(page, strip)
      expect((await readOverflow(page)).document).toBeLessThanOrEqual(1)
      expect((await readOverflow(page)).main).toBeLessThanOrEqual(1)
    }
    expect(unexpected).toEqual([])
  })
}

for (const viewport of [
  { width: 1280, height: 720 },
  { width: 390, height: 844 },
  { width: 320, height: 568 },
]) {
  test(`${viewport.width}px speed-test impact and routine help stay compact`, async ({ page }) => {
    await page.setViewportSize(viewport)
    const unexpectedRequests = await installControllerFixture(page)

    await page.goto('/')
    const speed = page.getByRole('group', { name: 'Controller speed test' })
    await expectWithinMain(page, speed)
    const run = speed.getByRole('button', { name: 'Run speed test' })
    const impact = speed.getByRole('button', { name: 'Impact & consent' })
    await expect(run).toBeVisible()
    await expect(run).toHaveAttribute('aria-describedby', /.+/)
    await expect(speed).toContainText(/15\sMB \+ overhead.*30 seconds.*no router calls or changes.*public IP/i)
    await expect(speed.getByRole('checkbox')).toHaveCount(0)
    await impact.click()
    const impactDialog = page.getByRole('dialog', { name: 'Speed test impact & consent' })
    await expect(impactDialog).toBeVisible()
    await expectWithinMain(page, impactDialog)
    await page.mouse.move(2, viewport.height - 2)
    await expect(impactDialog).toBeHidden()
    await impact.focus()
    await impact.press('Enter')
    await expect(impactDialog).toBeVisible()
    await page.keyboard.press('Escape')
    await expect(impactDialog).toBeHidden()
    await expect(impact).toBeFocused()
    if (viewport.width >= 1000) {
      const compact = await speed.evaluate((element) => {
        const summary = element.querySelector<HTMLElement>('.speedtest-launch-consequence')!
        const actions = element.querySelector<HTMLElement>('.speedtest-launch-actions')!
        const bounds = element.getBoundingClientRect()
        const summaryBounds = summary.getBoundingClientRect()
        const controls = [
          actions.querySelector<HTMLElement>('.speedtest-impact-trigger')!,
          actions.querySelector<HTMLElement>(':scope > .ui-button')!,
        ].map((control) => control.getBoundingClientRect())
        const [impactBounds, runBounds] = controls
        return {
          summaryClipped: summary.scrollHeight > summary.clientHeight + 1,
          contentContained: [summaryBounds, ...controls].every((box) =>
            box.width > 0 && box.height > 0 && box.left >= bounds.left - 1
            && box.right <= bounds.right + 1 && box.top >= bounds.top - 1 && box.bottom <= bounds.bottom + 1),
          // The consequence line sits above the actions, in the 4-column side of the grid.
          summaryOverlap: summaryBounds.bottom > actions.getBoundingClientRect().top + 1,
          controlsOverlap: !(impactBounds.right <= runBounds.left || runBounds.right <= impactBounds.left
            || impactBounds.bottom <= runBounds.top || runBounds.bottom <= impactBounds.top),
        }
      })
      expect(compact.summaryClipped).toBe(false)
      expect(compact.contentContained).toBe(true)
      expect(compact.summaryOverlap).toBe(false)
      expect(compact.controlsOverlap).toBe(false)
    }

    await page.goto('/logs')
    const sources = page.getByRole('group', { name: 'Information: General event sources' })
    const ipv6 = page.getByRole('group', { name: 'Warning: IPv6 router advertisements' })
    for (const notice of [sources, ipv6]) {
      await expect(notice).toHaveAttribute('data-compact', 'true')
      await expectWithinMain(page, notice)
    }
    await expect(ipv6.getByText('Warning', { exact: true })).toBeVisible()
    await expect(ipv6.getByText(
      /LAN IPv6 advertisements have no usable upstream route.*IPv4 is unaffected/,
    )).toBeVisible()
    const sourceDisclosure = sources.getByRole('button', {
      name: 'More information about event sources',
    })
    await sourceDisclosure.focus()
    await sourceDisclosure.press('Enter')
    const sourceDialog = page.getByRole('dialog', { name: 'Information: General event sources' })
    await expect(sourceDialog).toBeVisible()
    await expectWithinMain(page, sourceDialog)
    await expect(sourceDialog).toContainText(/Packet-flow\/NFLOG/)
    await page.keyboard.press('Escape')
    await expect(sourceDialog).toBeHidden()
    await expect(sourceDisclosure).toBeFocused()
    await expect(ipv6.locator('details')).toHaveCount(0)
    await expect(ipv6.locator('.details-popover')).toHaveCount(1)
    const ipv6Disclosure = ipv6.getByRole('button', {
      name: 'More information about this IPv6 warning',
    })
    await expect(ipv6Disclosure).toHaveAttribute('aria-expanded', 'false')
    await ipv6Disclosure.focus()
    await ipv6Disclosure.press('Enter')
    const ipv6Dialog = page.getByRole('dialog', { name: 'Warning: IPv6 router advertisements' })
    await expect(ipv6Dialog).toBeVisible()
    await expectWithinMain(page, ipv6Dialog)
    await expect(ipv6Dialog).toContainText(/37 reported occurrences.*1 current condition record/)
    await expect(ipv6Dialog.getByText('Keep IPv6')).toBeVisible()
    await expect(ipv6Dialog.getByText('Do not use IPv6 on this LAN')).toBeVisible()
    await page.keyboard.press('Escape')
    await expect(ipv6Dialog).toBeHidden()
    await expect(ipv6Disclosure).toBeFocused()
    if (viewport.width >= 1000) {
      expect((await sources.boundingBox())!.height).toBeLessThanOrEqual(64)
      expect((await ipv6.boundingBox())!.height).toBeLessThanOrEqual(72)
      const borders = await sources.evaluate((element) => {
        const style = getComputedStyle(element)
        return { perimeter: style.borderTopColor, rail: style.borderLeftColor }
      })
      expect(borders.perimeter).not.toBe(borders.rail)
    }

    await page.goto('/settings')
    const uplinks = page.getByRole('group', { name: 'Information: Wireless uplinks' })
    const neighbours = page.getByRole('group', { name: 'Information: 802.11k neighbour reports' })
    for (const notice of [uplinks, neighbours]) {
      await expect(notice).toHaveAttribute('data-compact', 'true')
      await expectWithinMain(page, notice)
    }
    const uplinkDisclosure = uplinks.getByRole('button', {
      name: 'More information about wireless uplinks',
    })
    await uplinkDisclosure.focus()
    await uplinkDisclosure.press('Enter')
    const uplinkDialog = page.getByRole('dialog', { name: 'Information: Wireless uplinks' })
    await expect(uplinkDialog).toBeVisible()
    await expectWithinMain(page, uplinkDialog)
    await page.keyboard.press('Escape')
    await expect(uplinkDisclosure).toBeFocused()

    const overflow = await readOverflow(page)
    expect(overflow.document).toBeLessThanOrEqual(1)
    expect(overflow.main).toBeLessThanOrEqual(1)
    expect(unexpectedRequests).toEqual([])
  })
}

test('Topology keeps review actions visible while technical detail is collapsed', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 720 })
  const partialTopology = {
    ...topology,
    complete: false,
    gaps: ['device:1/ip-4-neigh: source call failure: access/permission denied'],
  }
  const unexpectedRequests = await installControllerFixture(page, partialTopology)
  await page.goto('/topology')

  await expect(page.getByRole('heading', { level: 1, name: 'Topology' })).toBeVisible()
  await page.getByRole('button', { name: 'Expand navigation' }).click()
  const notice = page.getByRole('group', { name: 'Information: Bridge and neighbor sources' })
  const disclosure = notice.locator('summary')
  const detail = notice.getByText(/Optional controller access may restore bridge and neighbor evidence/)
  const action = notice.getByRole('button', { name: 'Review optional capability' })
  await expect(disclosure).toHaveAttribute('aria-expanded', 'false')
  await expect(detail).toBeHidden()
  await expect(action).toBeVisible()
  expect(await action.evaluate((element) => element.closest('.notice-disclosure') == null)).toBe(true)
  await action.focus()
  await expect(action).toBeFocused()
  await disclosure.focus()
  await disclosure.press('Enter')
  await expect(disclosure).toHaveAttribute('aria-expanded', 'true')
  await expect(detail).toBeVisible()
  const overflow = await readOverflow(page)
  expect(overflow.document).toBeLessThanOrEqual(1)
  expect(overflow.main).toBeLessThanOrEqual(1)
  expect(unexpectedRequests).toEqual([])
})

test('Settings sits at the rail foot and stays reachable when the rail scrolls', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 720 })
  const unexpectedRequests = await installControllerFixture(page)
  await page.goto('/')
  await page.getByRole('button', { name: 'Expand navigation' }).click()

  const navigation = page.getByRole('navigation', { name: 'Main navigation' })
  const settings = navigation.getByRole('button', { name: 'Settings', exact: true })
  const insights = navigation.getByRole('button', { name: 'Insights', exact: true })
  const toggle = navigation.getByRole('button', { name: 'Collapse navigation', exact: true })
  await expect(settings).toBeVisible()
  await expect(insights).toBeVisible()
  // Settings starts the bottom group; the expand control closes it.
  expect(await settings.evaluate((element) => element.parentElement?.classList.contains('app-rail-end'))).toBe(true)
  expect(await insights.evaluate((element) => element.closest('.app-rail-list') !== null)).toBe(true)
  expect(await settings.evaluate((element) => element.nextElementSibling === document.querySelector('.app-nav-toggle'))).toBe(true)
  await expect(navigation.getByRole('button', { name: 'Accounts', exact: true })).toHaveCount(0)
  await expect(navigation.getByRole('button', { name: 'Adopt a device', exact: true })).toHaveCount(0)

  const [navigationBox, insightsBox, settingsBox, toggleBox] = await Promise.all([
    navigation.boundingBox(),
    insights.boundingBox(),
    settings.boundingBox(),
    toggle.boundingBox(),
  ])
  expect(navigationBox).not.toBeNull()
  expect(insightsBox).not.toBeNull()
  expect(settingsBox).not.toBeNull()
  expect(toggleBox).not.toBeNull()
  expect(settingsBox!.y).toBeGreaterThanOrEqual(insightsBox!.y + insightsBox!.height)
  expect(navigationBox!.y + navigationBox!.height - toggleBox!.y - toggleBox!.height).toBeLessThanOrEqual(16)

  await page.setViewportSize({ width: 1280, height: 420 })
  expect(await navigation.evaluate((element) => element.scrollHeight > element.clientHeight)).toBe(true)
  await settings.scrollIntoViewIfNeeded()
  await expect(settings).toBeVisible()
  await settings.click()
  await expect(page.getByRole('heading', { level: 1, name: 'Settings' })).toBeVisible()
  expect(unexpectedRequests).toEqual([])
})

for (const viewport of [{ width: 1280, height: 800 }, { width: 320, height: 568 }]) {
  test(`${viewport.width}px account role fields stay aligned and describe every option in both themes`, async ({ page }) => {
    await page.setViewportSize(viewport)
    const unexpectedRequests = await installControllerFixture(page, topology)
    await page.goto('/accounts')
    await page.getByRole('tab', { name: 'Manage accounts', exact: true }).click()
    const form = page.locator('.account-create-form')
    const role = form.getByRole('combobox', { name: 'Role', exact: true })

    for (const theme of ['dark', 'light'] as const) {
      await chooseTheme(page, theme)
      await expect(page.locator('html')).toHaveAttribute('data-theme', theme)
      await role.scrollIntoViewIfNeeded()
      await role.focus()
      await expect(role).toBeFocused()
      await expect(role).toBeInViewport()
      for (const option of accounts.roles) {
        await role.selectOption(option.value)
        await expect(role).toHaveValue(option.value)
        await expect(role).toHaveAccessibleName('Role')
        await expect(role).toHaveAccessibleDescription(option.description)
        const layout = await form.evaluate((element) => {
          const main = document.querySelector<HTMLElement>('#main-content')!
          const select = element.querySelector<HTMLSelectElement>('select')!
          const description = document.getElementById(select.getAttribute('aria-describedby')!)!
          const measure = (node: HTMLElement) => {
            const { x, y, width, height } = node.getBoundingClientRect()
            const style = getComputedStyle(node)
            return { x, y, width, height, visible: style.visibility === 'visible' && style.display !== 'none' }
          }
          return {
            main: measure(main),
            role: measure(select),
            description: { ...measure(description), text: description.textContent },
            fields: Array.from(element.querySelectorAll<HTMLInputElement>('input'), (input) => ({
              ...measure(input), label: input.labels?.[0]?.textContent?.trim(),
            })),
            overflow: {
              document: document.documentElement.scrollWidth - document.documentElement.clientWidth,
              main: main.scrollWidth - main.clientWidth,
            },
          }
        })
        expect(layout.description.text).toBe(option.description)
        expect(layout.fields.map((field) => field.label)).toEqual(['Username', 'Password', 'Repeat password'])
        for (const box of [layout.role, layout.description, ...layout.fields]) {
          expect(box.visible).toBe(true)
          expect(box.width).toBeGreaterThan(0)
          expect(box.height).toBeGreaterThan(0)
          expect(box.x).toBeGreaterThanOrEqual(layout.main.x - 1)
          expect(box.x + box.width).toBeLessThanOrEqual(layout.main.x + layout.main.width + 1)
        }
        for (const field of layout.fields) {
          expect(Math.abs(field.height - layout.role.height)).toBeLessThanOrEqual(1)
          if (viewport.width >= 1280) {
            expect(Math.abs(field.y - layout.role.y)).toBeLessThanOrEqual(1)
          }
        }
        expect(layout.overflow.document).toBeLessThanOrEqual(1)
        expect(layout.overflow.main).toBeLessThanOrEqual(1)
      }
    }
    expect(unexpectedRequests).toEqual([])
  })

  for (const accountRole of ['owner', 'viewer'] as const) {
    test(`${viewport.width}px Accounts workspace preserves ${accountRole} access and navigation`, async ({ page }) => {
      await page.setViewportSize(viewport)
      const unexpectedRequests = await installControllerFixture(page, topology, { accountRole })
      const managementRequests: string[] = []
      page.on('request', (request) => {
        if (new URL(request.url()).pathname === '/api/v1/accounts') managementRequests.push(request.method())
      })
      await page.goto('/accounts')

      const heading = page.getByRole('heading', { level: 1, name: 'Accounts' })
      await expect(heading).toBeVisible()
      await expect(heading).toBeFocused()
      await expect(page).toHaveTitle('Accounts — oonfeeWRT')
      const navigation = page.getByRole('navigation', { name: 'Main navigation' })
      // Accounts is reached from the avatar menu, so no rail destination is current.
      await expect(navigation.locator('[aria-current="page"]')).toHaveCount(0)
      const accountTab = page.getByRole('tab', { name: 'My account', exact: true })
      await expect(accountTab).toHaveAttribute('aria-selected', 'true')
      for (const label of ['Current password', 'New password', 'Repeat new password']) {
        await expectWithinMain(page, page.getByLabel(label, { exact: true }))
      }
      await expectWithinMain(page, page.getByRole('tablist', { name: 'Account sections' }))

      const manageTab = page.getByRole('tab', { name: 'Manage accounts', exact: true })
      if (accountRole === 'owner') {
        await accountTab.focus()
        await accountTab.press('ArrowRight')
        await expect(manageTab).toBeFocused()
        await expect(manageTab).toHaveAttribute('aria-selected', 'true')
        for (const label of ['Username', 'Password', 'Repeat password']) {
          await expectWithinMain(page, page.getByLabel(label, { exact: true }).first())
        }
        await expectWithinMain(page, page.getByRole('combobox', { name: /^Role/ }))
        await manageTab.focus()
        await manageTab.press('Home')
        await expect(accountTab).toBeFocused()
        await expect(accountTab).toHaveAttribute('aria-selected', 'true')
        expect(managementRequests.length).toBeGreaterThan(0)
        expect(managementRequests.every((method) => method === 'GET')).toBe(true)
      } else {
        await expect(manageTab).toHaveCount(0)
        expect(managementRequests).toEqual([])
      }

      await chooseTheme(page, 'light')
      await expect(page.locator('html')).toHaveAttribute('data-theme', 'light')
      await expectWithinMain(page, page.getByLabel('Current password', { exact: true }))
      const overflow = await readOverflow(page)
      expect(overflow.document).toBeLessThanOrEqual(1)
      expect(overflow.main).toBeLessThanOrEqual(1)

      if (viewport.width <= 720) await page.getByRole('button', { name: 'Open navigation', exact: true }).click()
      await navigation.getByRole('button', { name: 'Settings', exact: true }).click()
      await expect(page.getByRole('heading', { level: 1, name: 'Settings' })).toBeVisible()
      await expect(page.getByRole('tab', { name: 'My account', exact: true })).toHaveCount(0)
      await expect(page.getByRole('tab', { name: 'Manage accounts', exact: true })).toHaveCount(0)
      await page.goBack()
      await expect(page).toHaveURL(/\/accounts$/)
      await expect(heading).toBeFocused()
      await expect(accountTab).toHaveAttribute('aria-selected', 'true')
      expect(unexpectedRequests).toEqual([])
    })
  }
}

test('Statistics renders gap-aware stored history in dark and light themes and switches 30 days to hourly', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 })
  const unexpectedRequests = await installControllerFixture(page, topology, { statistics: true })
  const statisticRequests: URL[] = []
  page.on('request', (request) => {
    const url = new URL(request.url())
    if (url.pathname.startsWith('/api/v1/stats/')) statisticRequests.push(url)
  })

  await page.goto('/statistics')

  await expect(page.getByRole('heading', { level: 1, name: 'Insights' })).toBeVisible()
  await expect(page.getByRole('tab', { name: 'Statistics', exact: true })).toHaveAttribute('aria-selected', 'true')
  await expect(page.getByRole('group', { name: 'Statistics time range' })).toBeVisible()
  await expect(page.getByLabel('Device detail')).toHaveValue('1')
  await expect(page.getByLabel('Network interface')).toHaveValue('wan')
  await expect(page.getByLabel('Stable radio')).toHaveValue('radio0')
  await expect(page.locator('.statistics-chart-card')).toHaveCount(9)
  await expect(page.getByText('History gaps', { exact: true }).first()).toBeVisible()
  await expect(page.getByRole('button', { name: '6 hours', exact: true })).toHaveAttribute('aria-pressed', 'true')
  const coverageDetail = page.getByLabel('Download traffic history coverage')
  await coverageDetail.click()
  await expect(coverageDetail.locator('..')).toContainText('intervals are unobserved')
  await expectWithinMain(page, coverageDetail.locator('..'))
  await coverageDetail.click()
  await expect(page.getByRole('img', {
    name: /ICMP reachability: \d+ all-reply buckets, 0 mixed-reply buckets, 1 no-reply bucket, and 1 missing bucket/,
  })).toBeVisible()
  await expect(page.getByText(/^All replied · \d+$/)).toBeVisible()
  await expect(page.getByText('No replies · 1', { exact: true })).toBeVisible()
  await expect(page.getByText('Missing · 1', { exact: true })).toBeVisible()
  expect(statisticRequests.some((url) =>
    url.pathname.endsWith('/iface_rx_bps') &&
    url.searchParams.get('device_id') === '1' &&
    url.searchParams.get('key') === 'wan')).toBe(true)

  await chooseTheme(page, 'dark')
  let overflow = await readOverflow(page)
  expect(overflow.document).toBeLessThanOrEqual(1)
  expect(overflow.main).toBeLessThanOrEqual(1)
  await chooseTheme(page, 'light')
  await expect(page.locator('html')).toHaveAttribute('data-theme', 'light')
  overflow = await readOverflow(page)
  expect(overflow.document).toBeLessThanOrEqual(1)
  expect(overflow.main).toBeLessThanOrEqual(1)

  const thirtyDayRequest = page.waitForRequest((request) => {
    const url = new URL(request.url())
    return url.pathname.startsWith('/api/v1/stats/') &&
      Number(url.searchParams.get('to')) - Number(url.searchParams.get('from')) === 30 * 24 * 60 * 60
  })
  await page.getByRole('button', { name: '30 days' }).click()
  const request = new URL((await thirtyDayRequest).url())
  expect(Number(request.searchParams.get('to')) - Number(request.searchParams.get('from')))
    .toBe(30 * 24 * 60 * 60)
  await expect(page.getByRole('button', { name: '30 days' })).toHaveAttribute('aria-pressed', 'true')
  await expect(page.getByText(/hourly rollup/).first()).toBeVisible()
  await expect(page.getByText('History gaps', { exact: true }).first()).toBeVisible()
  expect(unexpectedRequests).toEqual([])
})

test('sparse Statistics keeps recent trends readable in both themes', async ({ page }, testInfo) => {
  await page.setViewportSize({ width: 1280, height: 900 })
  const unexpectedRequests = await installControllerFixture(page, topology, { statistics: true })
  await page.route('**/api/v1/stats/**', async (route) => {
    const series = statisticsSeries(new URL(route.request().url()))
    await route.fulfill({ json: { ...series, points: series.points.slice(-17) } })
  })
  await page.goto('/statistics')
  await expect(page.getByRole('button', { name: '6 hours', exact: true })).toHaveAttribute('aria-pressed', 'true')
  await expect(page.getByRole('img', { name: /^Download traffic: 17 observed rollup buckets/ })).toBeVisible()
  const grid = page.locator('.statistics-chart-grid').first()
  for (const theme of ['dark', 'light'] as const) {
    await chooseTheme(page, theme)
    await expect(page.locator('html')).toHaveAttribute('data-theme', theme)
    await expectWithinMain(page, grid)
    await grid.screenshot({ path: testInfo.outputPath(`recent-history-${theme}.png`) })
  }
  expect(unexpectedRequests).toEqual([])
})

test('320px Statistics controls and charts stay within the content viewport', async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 568 })
  const unexpectedRequests = await installControllerFixture(page, topology, { statistics: true })

  await page.goto('/statistics')
  await expect(page.getByRole('heading', { level: 1, name: 'Insights' })).toBeVisible()
  await expect(page.getByText('History gaps', { exact: true }).first()).toBeVisible()
  const coverageDetail = page.getByLabel('Download traffic history coverage')
  await coverageDetail.click()
  await expectWithinMain(page, coverageDetail.locator('..'))
  await page.getByText('About history and missing samples', { exact: true }).click()
  await expectWithinMain(page, page.locator('.statistics-history-help'))
  await expectWithinMain(page, page.getByRole('group', { name: 'Statistics time range' }))
  await expectWithinMain(page, page.getByLabel('Device detail'))
  await expectWithinMain(page, page.locator('.statistics-chart-card').first())
  expect(await page.locator('.statistics-chart-grid').first().evaluate((element) =>
    getComputedStyle(element).gridTemplateColumns.split(/\s+/).length)).toBe(1)

  const overflow = await readOverflow(page)
  expect(overflow.document).toBeLessThanOrEqual(1)
  expect(overflow.main).toBeLessThanOrEqual(1)
  expect(unexpectedRequests).toEqual([])
})

test.describe('Statistics axis-label gutters', () => {
  test.use({ deviceScaleFactor: 2 })
  for (const width of [320, 1280]) {
    test(`${width}px high-DPI charts keep every Y-axis glyph inside the canvas`, async ({ page }, testInfo) => {
      await page.setViewportSize({ width, height: 850 })
      const unexpected = await installControllerFixture(page, topology, { statistics: true })
      await page.addInitScript(() => {
        const original = CanvasRenderingContext2D.prototype.fillText
        CanvasRenderingContext2D.prototype.fillText = function (text, x, y, maxWidth) {
          if (this.textAlign === 'right' && this.canvas.closest('.statistics-chart-card')) {
            const left = x - this.measureText(text).actualBoundingBoxLeft
            const previous = this.canvas.dataset.axisLabelMinLeft
            this.canvas.dataset.axisLabelMinLeft = String(Math.min(previous == null ? Infinity : Number(previous), left))
          }
          if (maxWidth == null) original.call(this, text, x, y)
          else original.call(this, text, x, y, maxWidth)
        }
      })
      await page.route('**/api/v1/stats/**', async (route) => {
        const series = statisticsSeries(new URL(route.request().url()))
        if (series.kind.startsWith('iface_')) {
          series.points = series.points.map((point) => ({ ...point, min: 180_000, avg: 200_000, max: 220_000 }))
        }
        await route.fulfill({ json: series })
      })
      await page.goto('/statistics')
      await expect(page.getByRole('img', { name: /^Download traffic:/ })).toBeVisible()
      for (const theme of ['dark', 'light'] as const) {
        await chooseTheme(page, theme)
        const canvases = page.locator('.statistics-chart-card canvas')
        await expect.poll(() => canvases.evaluateAll((elements) => elements.filter((element) => (element as HTMLCanvasElement).dataset.axisLabelMinLeft != null).length)).toBeGreaterThan(0)
        const leftEdges = await canvases.evaluateAll((elements) => elements.map((element) => Number((element as HTMLCanvasElement).dataset.axisLabelMinLeft)))
        for (const left of leftEdges) expect(left).toBeGreaterThanOrEqual(0)
        const overflow = await readOverflow(page)
        expect(overflow.document).toBeLessThanOrEqual(1)
        expect(overflow.main).toBeLessThanOrEqual(1)
        await page.locator('.statistics-chart-card').first().screenshot({ path: testInfo.outputPath(`axis-gutter-${theme}.png`) })
      }
      expect(unexpected).toEqual([])
    })
  }
})

for (const viewport of [{ width: 1280, height: 720 }, { width: 1440, height: 900 }]) {
  for (const theme of ['dark', 'light'] as const) {
    test(`${viewport.width}x${viewport.height} ${theme} route page headers keep controls in view`, async ({ page }) => {
      await page.setViewportSize(viewport)
      const unexpectedRequests = await installControllerFixture(page)
      await page.goto('/devices')
      await page.getByRole('button', { name: 'Expand navigation' }).click()
      await chooseTheme(page, theme)
      await expect(page.locator('html')).toHaveAttribute('data-theme', theme)

      await expect(page.getByRole('heading', { level: 1, name: 'Devices' })).toHaveCount(1)
      await expect(page.locator('#main-content').getByRole('button', { name: 'Adopt a device' })).toBeVisible()
      let overflow = await readOverflow(page)
      expect(overflow.document).toBeLessThanOrEqual(1)
      expect(overflow.main).toBeLessThanOrEqual(1)

      await page.getByRole('button', { name: 'Clients', exact: true }).click()
      await expect(page.getByRole('heading', { level: 1, name: 'Clients' })).toHaveCount(1)
      await expect(page.getByRole('region', { name: 'Client filters' })).toBeVisible()
      overflow = await readOverflow(page)
      expect(overflow.document).toBeLessThanOrEqual(1)
      expect(overflow.main).toBeLessThanOrEqual(1)

      await page.getByRole('button', { name: 'Insights', exact: true }).click()
      await page.getByRole('tab', { name: 'Logs', exact: true }).click()
      await expect(page.getByRole('heading', { level: 1, name: 'Insights' })).toHaveCount(1)
      const eventView = page.getByRole('group', { name: 'Event view' })
      await expect(eventView).toBeVisible()
      await expect(eventView.getByRole('button', { name: 'General' })).toHaveAttribute('aria-pressed', 'true')
      overflow = await readOverflow(page)
      expect(overflow.document).toBeLessThanOrEqual(1)
      expect(overflow.main).toBeLessThanOrEqual(1)

      for (const route of [
        { name: 'Dashboard', control: 'Internet', heading: 'Recent warnings need review.' },
        { name: 'Insights', control: '24h' },
        { name: 'Topology', control: 'Current' },
        { name: 'Radios', control: 'Refresh' },
        { name: 'Policy', control: 'Zone Matrix' },
        { name: 'Settings', control: 'Network' },
      ]) {
        await page.getByRole('button', { name: route.name, exact: true }).click()
        // The dashboard's h1 is its headline sentence, in the page; everywhere else it is the top-bar title.
        const heading = page.getByRole('heading', { level: 1, name: route.heading ?? route.name, exact: true })
        await expect(heading).toHaveCount(1)
        await expect(page.locator('h1')).toHaveCount(1)
        if (!route.heading) await expect(heading.locator('xpath=ancestor::header')).toHaveClass(/app-topbar/)
        await expect(page.locator('#main-content').getByText(route.control, { exact: true }).first()).toBeVisible()
        overflow = await readOverflow(page)
        expect(overflow.document).toBeLessThanOrEqual(1)
        expect(overflow.main).toBeLessThanOrEqual(1)
      }
      // Accounts (avatar menu) and Adopt (button on Devices) have no rail item.
      await openAccounts(page)
      await expect(page.getByRole('heading', { level: 1, name: 'Accounts', exact: true })).toHaveCount(1)
      await expect(page.locator('#main-content').getByText('My account', { exact: true }).first()).toBeVisible()
      await page.getByRole('button', { name: 'Devices', exact: true }).click()
      await page.locator('#main-content').getByRole('button', { name: 'Adopt a device' }).click()
      await expect(page.getByRole('heading', { level: 1, name: 'Adopt a device', exact: true })).toHaveCount(1)
      await expect(page.locator('#main-content').getByText('Inspect capabilities', { exact: true }).first()).toBeVisible()
      overflow = await readOverflow(page)
      expect(overflow.document).toBeLessThanOrEqual(1)
      expect(overflow.main).toBeLessThanOrEqual(1)
      expect(unexpectedRequests).toEqual([])
    })
  }
}

test('390x844 responsive routes keep controls and state in view', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 })
  const unexpectedRequests = await installControllerFixture(page)

  await page.goto('/logs')
  await expect(page.getByRole('heading', { level: 1, name: 'Insights' })).toBeVisible()
  await expect(page.getByRole('tab', { name: 'Logs', exact: true })).toHaveAttribute('aria-selected', 'true')
  expect(await page.locator('.logs-page').evaluate((element) =>
    getComputedStyle(element).gridTemplateColumns.split(/\s+/).length)).toBe(1)
  await expectWithinMain(page, page.getByRole('group', { name: 'Event view' }))
  await expectWithinMain(page, page.locator('.logs-page .pager').getByRole('button', { name: 'Next' }))

  await page.goto('/accounts')
  await expect(page.getByRole('heading', { level: 1, name: 'Accounts' })).toBeVisible()
  await page.getByRole('tab', { name: 'Manage accounts' }).click()
  for (const field of ['Username', 'Password', 'Repeat password']) {
    await expectWithinMain(page, page.getByLabel(field, { exact: true }).first())
  }
  await expectWithinMain(page, page.getByRole('combobox', { name: /^Role/ }))

  await page.goto('/radios')
  await expect(page.getByRole('heading', { level: 1, name: 'Radios' })).toBeVisible()
  expect(await page.locator('.radio-stat-grid').evaluate((element) =>
    getComputedStyle(element).gridTemplateColumns.split(/\s+/).length)).toBe(1)
  expect(await page.locator('.radio-plan-row').evaluate((element) =>
    getComputedStyle(element).gridTemplateColumns.split(/\s+/).length)).toBe(1)
  await expectWithinMain(page, page.getByLabel('Filter by access point'))
  await expectWithinMain(page, page.getByLabel('Filter by band'))
  await expectWithinMain(page, page.getByLabel('Channel Plan legend'))

  await page.goto('/topology')
  await expect(page.getByRole('heading', { level: 1, name: 'Topology' })).toBeVisible()
  expect(await page.locator('.topology-stat-grid').evaluate((element) =>
    getComputedStyle(element).gridTemplateColumns.split(/\s+/).length)).toBe(1)
  await expectWithinMain(page, page.getByText('Evidence coverage').locator('..'))
  await expectWithinMain(page, page.getByLabel('Topology confidence legend'))

  await page.goto('/policy')
  const policyTabs = page.getByRole('tablist', { name: 'Policy Engine views' })
  await expect(policyTabs).toBeVisible()
  await expectWithinMain(page, policyTabs)
  await page.getByRole('tab', { name: 'Objects' }).click()
  const namedSet = page.getByRole('region', { name: 'Named client set Trusted devices' })
  await expect(namedSet).toBeVisible()
  await expectWithinMain(page, namedSet)
  expect(await page.locator('.policy-object-picker').evaluate((element) =>
    getComputedStyle(element).gridTemplateColumns.split(/\s+/).length)).toBe(1)
  await page.getByLabel('Object type').selectOption('policy_set')
  const policyObject = page.getByRole('combobox', { name: 'Object', exact: true })
  await expect(policyObject).toHaveValue('4')
  await expectWithinMain(page, policyObject)
  await page.getByRole('button', { name: 'Create named set' }).click()
  const setDialog = page.getByRole('dialog', { name: 'Create named client set' })
  await expect(setDialog.getByRole('checkbox', { name: /Fixture phone.*online/i })).toBeVisible()
  await expect(setDialog.getByLabel('Set name')).toBeVisible()
  const setDialogBox = await setDialog.boundingBox()
  expect(setDialogBox?.x ?? -1).toBeGreaterThanOrEqual(0)
  expect((setDialogBox?.x ?? 0) + (setDialogBox?.width ?? 391)).toBeLessThanOrEqual(390)
  await setDialog.getByRole('button', { name: 'Cancel' }).click()
  await page.getByRole('checkbox', { name: /^Route\b/ }).check()
  expect(await page.locator('.policy-route-fields').evaluate((element) =>
    getComputedStyle(element).gridTemplateColumns.split(/\s+/).length)).toBe(1)

  await page.goto('/clients')
  await expect(page.getByRole('heading', { level: 1, name: 'Clients' })).toBeVisible()
  await expectWithinMain(page, page.locator('.pager').getByRole('button', { name: 'Next' }))

  const overflow = await readOverflow(page)
  expect(overflow.document).toBeLessThanOrEqual(1)
  expect(overflow.main).toBeLessThanOrEqual(1)
  expect(unexpectedRequests).toEqual([])
})

test('320px narrow dashboard, Logs pager, and Channel Plan do not clip', async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 568 })
  const unexpectedRequests = await installControllerFixture(page)

  await page.goto('/')
  await expect(page.getByRole('heading', { level: 1, name: 'Recent warnings need review.' })).toBeVisible()
  const internet = page.getByRole('region', { name: 'Internet', exact: true })
  await expect(internet.getByRole('img')).toHaveCount(2)
  await expectWithinMain(page, internet)
  expect((await internet.locator('.dash-chart-plot').boundingBox())!.height).toBe(160)
  await internet.locator('summary', { hasText: 'Show the figures as a table' }).click()
  await expectWithinMain(page, internet.getByRole('region', { name: 'Internet history table' }))
  await internet.locator('summary', { hasText: 'Show the figures as a table' }).click()
  await expectWithinMain(page, page.getByRole('region', { name: 'Access points', exact: true }))
  await page.getByRole('region', { name: 'Speed test', exact: true }).locator('summary', { hasText: 'Previous tests' }).click()
  const speedChart = page.getByLabel(/Throughput history for 3 completed tests/)
  await expect(speedChart).toBeVisible()
  await expectWithinMain(page, speedChart)
  const downloadBar = page.getByRole('meter', { name: 'Download throughput' }).first()
  await downloadBar.focus()
  await expect(page.getByRole('tooltip').filter({ hasText: /Download 125\sMbps/ })).toBeVisible()
  const [trackBox, scaleBox] = await Promise.all([
    downloadBar.boundingBox(),
    page.locator('.speedtest-chart-scale').boundingBox(),
  ])
  expect(Math.abs(trackBox!.x - scaleBox!.x)).toBeLessThanOrEqual(1)
  expect(Math.abs(trackBox!.x + trackBox!.width - scaleBox!.x - scaleBox!.width)).toBeLessThanOrEqual(1)
  const lastUpload = page.getByRole('meter', { name: 'Upload throughput' }).last()
  await lastUpload.focus()
  const lastTooltip = page.getByRole('tooltip').filter({ hasText: /Upload 106\sMbps/ })
  await expect(lastTooltip).toBeVisible()
  await expectWithinMain(page, lastTooltip)
  const speedView = page.getByRole('group', { name: 'Speed test history view' })
  await speedView.getByRole('button', { name: 'Table' }).click()
  await expectWithinMain(page, page.getByRole('region', { name: 'Speed test result table' }))
  await speedView.getByRole('button', { name: 'Chart' }).click()
  let overflow = await readOverflow(page)
  expect(overflow.document).toBeLessThanOrEqual(1)
  expect(overflow.main).toBeLessThanOrEqual(1)

  await page.goto('/logs')
  const logsPager = page.locator('.logs-page .pager')
  await expect(logsPager).toBeVisible()
  await expectWithinMain(page, logsPager.getByRole('button', { name: 'Previous' }))
  await expectWithinMain(page, logsPager.getByRole('button', { name: 'Next' }))

  await page.goto('/radios')
  const channel = page.locator('.radio-channel[data-state="in-use"]')
  await expect(channel).toBeVisible()
  await expectWithinMain(page, channel)
  const classification = page.getByRole('group', { name: 'Information: Channel classification' })
  const classificationDetails = classification.locator('details')
  const classificationToggle = classificationDetails.locator('summary')
  await expectWithinMain(page, classification)
  await expectWithinMain(page, classification.locator('.notice-context'))
  await expectWithinMain(page, classificationToggle)
  await classificationToggle.click()
  await expect(classificationDetails).toHaveAttribute('open', '')
  await expectWithinMain(page, classificationDetails)
  const expandedOverflow = await readOverflow(page)
  expect(expandedOverflow.document).toBeLessThanOrEqual(1)
  expect(expandedOverflow.main).toBeLessThanOrEqual(1)
  await classificationToggle.click()
  await expect(classificationDetails).not.toHaveAttribute('open')
  expect(await page.locator('.radio-plan-row').evaluate((element) =>
    getComputedStyle(element).gridTemplateColumns.split(/\s+/).length)).toBe(1)
  overflow = await readOverflow(page)
  expect(overflow.document).toBeLessThanOrEqual(1)
  expect(overflow.main).toBeLessThanOrEqual(1)
  expect(unexpectedRequests).toEqual([])
})

for (const theme of ['dark', 'light'] as const) {
  test(`${theme} selected controls and channel numerals meet text contrast`, async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 })
    const unexpectedRequests = await installControllerFixture(page)

    await page.goto('/logs')
    await chooseTheme(page, theme)
    await expect(page.locator('html')).toHaveAttribute('data-theme', theme)
    expect(await contrastRatio(page.getByRole('button', { name: 'General' }))).toBeGreaterThanOrEqual(4.5)

    await page.goto('/policy')
    await expect(page.locator('html')).toHaveAttribute('data-theme', theme)
    const objects = page.getByRole('tab', { name: 'Objects' })
    await objects.click()
    expect(await contrastRatio(objects)).toBeGreaterThanOrEqual(4.5)

    await page.goto('/radios')
    await expect(page.locator('.radio-channel')).toHaveCount(4)
    for (const state of ['in-use', 'enabled', 'restricted', 'unknown']) {
      expect(await contrastRatio(page.locator(`.radio-channel[data-state="${state}"]`))).toBeGreaterThanOrEqual(4.5)
    }

    await page.goto('/')
    const internet = page.getByRole('region', { name: 'Internet', exact: true })
    await expect(internet.getByRole('img')).toHaveCount(2)
    await expectWithinMain(page, internet)
    const overflow = await readOverflow(page)
    expect(overflow.document).toBeLessThanOrEqual(1)
    expect(overflow.main).toBeLessThanOrEqual(1)
    expect(unexpectedRequests).toEqual([])
  })
}

for (const viewport of [
  { width: 1280, height: 800 },
  { width: 390, height: 844 },
  { width: 320, height: 568 },
]) {
  for (const theme of ['dark', 'light'] as const) {
    test(`${viewport.width}px ${theme} adoption keeps connection fields and consent within the page`, async ({ page }) => {
      await page.setViewportSize(viewport)
      const unexpectedRequests = await installControllerFixture(page)
      await page.goto('/adopt')
      await expect(page.getByRole('heading', { level: 1, name: 'Adopt a device' })).toBeVisible()
      await chooseTheme(page, theme)
      for (const label of ['Address', 'Name (optional)', 'Management port (optional)', 'Device username', 'Device password (for ubus)']) {
        await expectWithinMain(page, page.getByLabel(label, { exact: true }))
      }
      const consent = page.getByRole('checkbox', { name: /^Install the oonfeeWRT controller access payload/ })
      const access = page.getByRole('group', { name: 'Controller access' })
      const details = access.locator('details')
      const summary = details.locator('summary')
      const adopt = page.getByRole('button', { name: 'Adopt', exact: true })
      await expect(access.getByRole('checkbox')).toHaveCount(1)
      await expect(consent).toHaveAccessibleDescription('Adds a dedicated login and permissions file—no packages or firmware. Network changes still require Preview and Apply.')
      await expect(consent).not.toBeChecked()
      await expect(adopt).toBeDisabled()
      await expect(details).not.toHaveAttribute('open')
      await expect(summary).toHaveText('View access details')
      await expectWithinMain(page, access)
      await summary.focus()
      await page.keyboard.press('Enter')
      await expect(details).toHaveAttribute('open', '')
      await expect(details.getByText('/usr/share/rpcd/acl.d/oonfeewrt.json')).toBeVisible()
      await expect(details.getByText(/Rollback asks for the device administrator login again/)).toBeVisible()
      await expectWithinMain(page, details)
      await expect(consent).not.toBeChecked()
      await expect(adopt).toBeDisabled()
      await summary.focus()
      await page.keyboard.press('Enter')
      await expect(details).not.toHaveAttribute('open')
      await expect(consent).not.toBeChecked()
      await expect(adopt).toBeDisabled()
      const overflow = await readOverflow(page)
      expect(overflow.document).toBeLessThanOrEqual(1)
      expect(overflow.main).toBeLessThanOrEqual(1)
      expect(unexpectedRequests).toEqual([])
    })
  }
}

async function routeClientObservability(page: Page) {
  await page.route('**/api/v1/clients/*/observability?*', async (route) => {
    const to = Date.now()
    await route.fulfill({ json: {
      client_mac: clientPage.clients[0].mac, from: to - 600_000, to,
      resolution: '5m', bucket_ms: 300_000, timestamps: [to - 600_000, to - 300_000],
      ap_device_at: [null, null], events: [], paths: [], gaps: [],
      metrics: [{
        id: 'client-signal', scope: 'client', kind: 'signal_dbm', label: 'Signal',
        unit: 'dBm', values: [-55, -53],
        availability: { state: 'available', source: 'rollup_5m', observed_points: 2, expected_points: 2, gaps: [] },
      }],
      experience_formula: {
        name: 'wifi-v1', weights: { rssi: 0.45, retry_delta: 0.35, tx_fail_delta: 0.2 },
        missing_policy: 'Missing inputs remain unavailable',
      },
      data_contract: {
        metric_source: 'rollup_5m', raw_samples_persisted: false,
        event_time_resolution_ms: 1000, events_truncated: false,
        topology_source: 'persisted validity intervals',
      },
    } })
  })
}

for (const width of [320, 1280, 1440, 1920]) {
  test(`${width}px client investigation keeps its list and analysis usable`, async ({ page }) => {
    await page.setViewportSize({ width, height: 900 })
    const unexpectedRequests = await installControllerFixture(page)
    await routeClientObservability(page)
    await page.goto('/clients')
    if (width >= 1280) await page.getByRole('button', { name: 'Expand navigation' }).click()
    await page.getByRole('button', { name: 'Open observability for Fixture phone' }).click()
    const list = page.getByRole('region', { name: 'Client list' })
    const analysis = page.getByRole('region', { name: 'Client analysis' })
    await expect(analysis.getByRole('region', { name: 'Signal metric' })).toBeVisible()
    await expectWithinMain(page, list)
    await expectWithinMain(page, analysis)
    await expectWithinMain(page, analysis.getByRole('region', { name: 'Signal metric' }))
    const columns = await page.locator('.client-observability-workspace').evaluate((element) =>
      getComputedStyle(element).gridTemplateColumns.split(/\s+/).length)
    expect(columns).toBe(width === 320 ? 1 : width < 1800 ? 2 : 4)
    if (width >= 1280) {
      expect((await list.boundingBox())?.width ?? 0).toBeGreaterThanOrEqual(width < 1800 ? 700 : 460)
    }
    const overflow = await readOverflow(page)
    expect(overflow.document).toBeLessThanOrEqual(1)
    expect(overflow.main).toBeLessThanOrEqual(1)
    expect(unexpectedRequests).toEqual([])
  })
}

test('command palette jumps to a screen and opens a client from the keyboard', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 })
  const unexpectedRequests = await installControllerFixture(page)
  await routeClientObservability(page)
  await page.goto('/')
  await expect(page.getByRole('heading', { level: 1 })).toBeFocused()
  const palette = page.locator('dialog.command-palette')
  const field = page.getByRole('combobox', { name: 'Search screens, devices and clients' })
  const trigger = page.getByRole('button', { name: 'Search', exact: true })
  await expect(trigger.locator('.app-palette-control-hint')).toBeVisible()

  await page.keyboard.press('ControlOrMeta+k')
  await expect(field).toBeFocused()
  // Fourteen screens (the eight destinations, the four Insights tabs, Adopt and
  // Accounts) and the six Settings tabs an owner may open.
  await expect(page.getByRole('option')).toHaveCount(20)
  await field.fill('fixture')
  await expect(page.getByRole('option', { name: /Fixture phone/ })).toHaveAttribute('aria-selected', 'true')
  await page.keyboard.press('Enter')
  await expect(page).toHaveURL(/\/clients$/)
  await expect(page.locator('.client-observability-workspace.is-open')).toBeVisible()
  const closePanel = page.getByRole('button', { name: 'Close client observability' })
  await expect(closePanel).toBeFocused()
  // The shell focuses a new screen's heading on a timer; the opened panel keeps the focus.
  await page.waitForTimeout(250)
  await expect(closePanel).toBeFocused()

  // Escape closes the palette alone, not the panel behind it, and focus returns.
  await page.keyboard.press('ControlOrMeta+k')
  await expect(palette).toHaveAttribute('open', '')
  await page.keyboard.press('Escape')
  await expect(palette).not.toHaveAttribute('open')
  await expect(closePanel).toBeFocused()

  await page.keyboard.press('ControlOrMeta+k')
  await field.fill('logs')
  await page.keyboard.press('Enter')
  await expect(page).toHaveURL(/\/logs$/)
  await expect(page.getByRole('heading', { level: 1 })).toBeFocused()
  expect(unexpectedRequests).toEqual([])
})

test.describe('touch command palette', () => {
  test.use({ hasTouch: true, viewport: { width: 390, height: 844 } })

  test('opens from the top bar as a sheet and opens a client', async ({ page }) => {
    const unexpectedRequests = await installControllerFixture(page)
    await routeClientObservability(page)
    await page.goto('/')
    const trigger = page.getByRole('button', { name: 'Search', exact: true })
    await expect(trigger.locator('.app-palette-control-hint')).toBeHidden()
    const target = (await trigger.boundingBox())!
    expect(target.width).toBeGreaterThanOrEqual(44)
    expect(target.height).toBeGreaterThanOrEqual(44)
    await trigger.tap()
    const field = page.getByRole('combobox', { name: 'Search screens, devices and clients' })
    await expect(field).toBeFocused()
    const sheet = (await page.locator('dialog.command-palette').boundingBox())!
    expect(sheet.x).toBe(0)
    expect(sheet.y).toBe(0)
    expect(Math.round(sheet.width)).toBe(390)
    expect(sheet.height).toBeLessThanOrEqual(844)
    await field.fill('fixture')
    await page.getByRole('option', { name: /Fixture phone/ }).tap()
    await expect(page.getByText('Client observability · Fixture phone')).toBeVisible()
    await expect(page.getByRole('button', { name: 'Close client observability' })).toBeFocused()
    expect((await readOverflow(page)).document).toBeLessThanOrEqual(1)
    expect(unexpectedRequests).toEqual([])
  })
})
