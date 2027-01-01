import { expect, test, type Browser, type Locator, type Page } from '@playwright/test'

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
  devices: { total: 2, online: 2, offline: 0, pending: 0, paused: 0, unknown: 0 },
  wireless_clients: 1,
  wireless_clients_complete: true,
  known_devices: 3,
  active_devices: 3,
  upstream_devices: 0,
  unscoped_devices: 0,
  scoped_counts_known: true,
  gateway_uplinks: [{ device_id: 1, name: 'Gateway', state: 'up' }],
  focused_devices: 0,
  quiesced_devices: 0,
  series_count: 24,
  access_points: [{
    device_id: 2, name: 'Access point', status: 'online',
    clients: { kind: 'device_clients', unit: 'stations', meaning: 'Stations on this access point.', status: 'fresh', value: 1,
      as_of: dashboardObservedAt, points: dashboardTimes.slice(-12).map((ts, index) => ({ ts, value: index % 3 })) },
    airtime_pct: { kind: 'ap_airtime_pct', unit: '%', meaning: 'the radio driver does not report airtime', status: 'unavailable',
      value: null, as_of: null, points: [] },
  }],
  recent_events: [],
  recent_alert_events: [{
    ID: 4,
    // Recent on the real clock: a warning older than 24 hours no longer counts toward the headline.
    TS: Math.floor(Date.now() / 1000) - 60,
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
      provider: 'Cloudflare', method: 'single stream', provenance: 'controller-host', endpoint: 'https://speed.cloudflare.com',
      estimated_bytes: 15_000_000, created_at: Date.now() - 86_430_000, finished_at: Date.now() - 86_400_000,
      download_mbps: 125.3, upload_mbps: 107.4, idle_latency_ms: 18.2, idle_jitter_ms: 2.4,
      loaded_latency_ms: null, loaded_jitter_ms: null, bytes_downloaded: 12_000_000, bytes_uploaded: 3_000_000,
    },
    {
      id: '22222222222222222222222222222222', plan_id: `sha256:${'a'.repeat(64)}`,
      state: 'completed', phase: 'complete', progress_percent: 100,
      provider: 'Cloudflare', method: 'single stream', provenance: 'controller-host', endpoint: 'https://speed.cloudflare.com',
      estimated_bytes: 15_000_000, created_at: Date.now() - 172_830_000, finished_at: Date.now() - 172_800_000,
      download_mbps: 216.3, upload_mbps: 412.4, idle_latency_ms: 12.1, idle_jitter_ms: 1.8,
      loaded_latency_ms: null, loaded_jitter_ms: null, bytes_downloaded: 12_000_000, bytes_uploaded: 3_000_000,
    },
    {
      id: '33333333333333333333333333333333', plan_id: `sha256:${'a'.repeat(64)}`,
      state: 'completed', phase: 'complete', progress_percent: 100,
      provider: 'Cloudflare', method: 'single stream', provenance: 'controller-host', endpoint: 'https://speed.cloudflare.com',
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
    endpoint: 'https://speed.cloudflare.com',
    download_endpoint: 'https://speed.cloudflare.com/__down',
    upload_endpoint: 'https://speed.cloudflare.com/__up',
    estimated_bytes: 15_000_000,
    max_duration_seconds: 30,
  },
  limits: { max_history: 500 },
  disclosure: {
    vantage_point: 'controller-host',
    router_management_calls: false,
    router_changes: false,
    saturation_warning: 'The test may saturate the WAN while it runs.',
    privacy: 'The provider observes the controller public address and transfer metadata.',
  },
  contracted_plan: { download_mbps: 250, upload_mbps: 100, updated_at: Date.now() - 300_000_000, updated_by: 'owner' },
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

const fixtureNowSeconds = Math.floor(Date.now() / 1000)
const apiTokens = {
  tokens: [
    { id: 3, name: 'Desk assistant', role: 'viewer', role_label: 'Read only', owner_admin_id: 1, owner_username: 'operator',
      created_at: fixtureNowSeconds - 86_400 * 2, expires_at: fixtureNowSeconds + 86_400 * 28, last_used_at: fixtureNowSeconds - 600, assistant: true },
    { id: 2, name: 'Grafana dashboard', role: 'viewer', role_label: 'Read only', owner_admin_id: 1, owner_username: 'operator',
      created_at: fixtureNowSeconds - 86_400 * 20, expires_at: fixtureNowSeconds + 86_400 * 70, last_used_at: fixtureNowSeconds - 120, assistant: false },
    { id: 1, name: 'Old backup script', role: 'admin', role_label: 'Administrator', owner_admin_id: 1, owner_username: 'operator',
      created_at: fixtureNowSeconds - 86_400 * 40, expires_at: fixtureNowSeconds - 86_400 * 3, last_used_at: null, assistant: false },
  ],
  max_per_account: 25, default_days: 90, max_days: 365,
}
const mcpAccess = {
  enabled: true, changed_at: fixtureNowSeconds - 86_400 * 2, changed_by: 'operator', endpoint: '/mcp',
  disclosure: 'Your assistant\u2019s provider receives whatever the assistant reads. An assistant token can read only the following, and cannot change anything, start a speed test or reach a router.',
  caveat: 'No tool returns the MAC, IP address or hostname of a router, access point or client, and clients appear only as counts; WAN health names the public address it measures toward, such as 1.1.1.1. Stored text is sent as stored: device names (yours, or a router\u2019s reported model name), alert rule names and the firmware description each router reports, so any of them that names a person or a place, or contains an address, still does.',
  tools: [
    { name: 'get_network_summary', title: 'Network summary', sees: 'how many routers and access points are online, offline, pending, paused or unknown; how many clients are connected, wireless, known and active; how many alert incidents are open. Counts only.' },
    { name: 'list_network_devices', title: 'Routers and access points', sees: 'each adopted router and access point\u2019s name, role and functions, status, firmware, management mode and last-seen time. A device whose stored name is its MAC or address is shown by number.' },
    { name: 'list_alerts', title: 'Alert rules and incidents', sees: 'each rule\u2019s name, condition, category, urgency, state and device number; each incident\u2019s rule name, device name, state, times and measured value. A rule that watches a client is shown by number, not by its name.' },
    { name: 'get_wan_status', title: 'WAN health', sees: 'the gateway\u2019s name, its WAN interface throughput, and its newest latency, loss and reachability toward 1.1.1.1, with their freshness.' },
    { name: 'list_speed_tests', title: 'Speed-test results', sees: 'recent tests from the controller host: provider, state, times, download, upload, latency and the contracted plan in force. A failed test\u2019s error text stays on the controller.' },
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
  channels: [], private_ntfy: { allowed: false, changed_at: null, changed_by: '' },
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
  test(`${width}px devices table is the only view, searches, and does not scroll sideways`, async ({ page }) => {
    await page.setViewportSize({ width, height: 800 })
    const unexpected = await installControllerFixture(page, topology, { statistics: true })
    await page.goto('/devices')
    await expect(page.getByRole('table', { name: 'Managed devices' })).toBeVisible()
    await expect(page.getByRole('group', { name: 'Device presentation' })).toHaveCount(0)
    const gateway = page.locator('tr[data-row]', { hasText: 'Gateway' })
    await expect(gateway).toBeVisible()
    await page.getByRole('searchbox', { name: 'Search devices' }).fill('does-not-exist')
    await expect(gateway).toHaveCount(0)
    await page.getByRole('button', { name: 'Clear filters' }).click()
    await expect(gateway).toBeVisible()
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
    await expect(page.getByRole('button', { name: '7 days', exact: true })).toHaveAttribute('aria-pressed', 'true')
    const metrics = ['Observed reachability', 'Average latency', 'Average packet loss', 'Average download', 'Average upload']
    const row = (name: string) => page.getByRole('row', { name: new RegExp(`^${name}`) })
    await expect(page.getByText('Completed intervals only', { exact: true })).toBeVisible()
    await expect(page.getByText('Unknown is not downtime', { exact: true })).toBeVisible()
    for (const name of metrics) {
      await expectWithinMain(page, row(name))
      await expect(row(name)).toContainText(/\d{1,3}(,\d{3})* \/ \d{1,3}(,\d{3})* intervals/)
      await expect(row(name).locator('.reports-value')).not.toHaveText('—')
    }
    await expect(row('Average download').locator('.reports-value')).toHaveText(/\u00a0(kbps|Mbps)$/)
    await page.getByRole('button', { name: '30 days', exact: true }).click()
    await expect(page).toHaveURL(/\/reports\?range=30d$/)
    for (const name of metrics) await expect(row(name)).toContainText('719 / 720 intervals')
    // Every router figure carries its own coverage; the polling gap lowers coverage, not availability. Availability
    // counts five-minute windows at either resolution; the other figures use the period's (1 h at 30 days).
    const routers = page.getByRole('region', { name: 'Routers' })
    await expect(routers.getByRole('row', { name: /^Availability\b/ })).toContainText('8,638 / 8,640 × 5\u00a0min')
    for (const name of ['Poll round trip', 'Memory in use', 'Receive on wan', 'Send on wan']) {
      await expect(routers.getByRole('row', { name: new RegExp(`^${name}\\b`) })).toContainText('718 / 720 × 1\u00a0h')
    }
    await expect(routers.getByRole('row', { name: /^Availability\b/ }).locator('.reports-value')).toHaveText('99.99%')
    await expect(routers).not.toContainText(/latency/i)
    // Availability per client: the Wi-Fi client is measured, the wired one reads Unknown and never 0 %.
    const clients = page.getByRole('region', { name: 'Clients' })
    await expect(clients).toContainText('90.00%')
    await expect(clients).toContainText('Wired clients read Unknown, never away.')
    await expectWithinMain(page, clients.getByRole('row', { name: /Desk PC/ }))
    await expect(clients.getByText('Unknown', { exact: true })).toBeVisible()
    const roaming = page.getByRole('region', { name: 'Roaming' })
    await expect(roaming).toContainText('Gateway → Hall AP')
    await expect(roaming).toContainText('3\u00a0roams')
    await expect(roaming).not.toContainText('Retention has removed')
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
  const stored: unknown[] = []
  await page.route('**/api/v1/alerts/rules', async (route) => {
    expect(route.request().method()).toBe('POST')
    const body = route.request().postDataJSON()
    submitted.push(body)
    const rule = { id: 1, ...body, category: 'device', state: 'disabled', since: null, value: null, observed_at: null, reason: 'Rule is disabled' }
    stored.push(rule)
    await route.fulfill({ status: 201, json: rule })
  })
  // The reload after the save lists what the controller now holds, as a real controller would.
  await page.route('**/api/v1/alerts', (route) => route.fulfill({ json: { ...alertFixture(), rules: stored } }))
  await page.goto('/alerts?tab=rules')
  await page.getByRole('button', { name: 'Create rule' }).click()
  await expect(page.getByRole('heading', { level: 2, name: 'New alert rule' })).toBeVisible()
  await page.getByLabel('Rule name', { exact: true }).fill('Gateway offline')
  await expect(page.getByLabel('Enable this rule')).not.toBeChecked()
  await page.getByRole('button', { name: 'Save rule', exact: true }).click()
  await expect(page.getByText('Alert rule saved.', { exact: true })).toBeVisible()
  expect(submitted).toEqual([{ name: 'Gateway offline', condition: 'device_offline', device_id: 1, threshold: 0, hold_seconds: 300, cooldown_seconds: 3600, urgency: 'critical', enabled: false }])
  expect(unexpected).toEqual([])
})

test('viewer alerts preserve open incidents when current evidence is unknown and stale', async ({ page }) => {
  const unexpected = await installControllerFixture(page, topology, { statistics: true, accountRole: 'viewer' })
  await page.route('**/api/v1/alerts', (route) => route.fulfill({ json: {
    ...alertFixture(), evaluated_at: Math.floor(Date.now() / 1000) - 600, counts: { open_incidents: 101 },
    rules: [{ id: 1, name: 'Gateway offline', condition: 'device_offline', category: 'device', urgency: 'critical', device_id: 1, threshold: 0,
      hold_seconds: 300, cooldown_seconds: 3600, enabled: true, state: 'unknown', since: null, value: null, observed_at: null, reason: 'Waiting for fresh evidence' }],
  } }))
  await page.goto('/alerts')
  // Incidents: the count stays although none of the 101 is listed and the evaluation is stale.
  await expect(page.getByText(/101 incidents are open/)).toBeVisible()
  await expect(page.getByText(/No open incidents/)).toHaveCount(0)
  await expect(page.getByText(/Rule evaluation is not recent/)).toBeVisible()
  await expect(page.getByRole('button', { name: 'Insights', exact: true }).locator('.app-nav-alert-dot')).toHaveCount(1)
  await page.getByRole('tab', { name: 'Rules', exact: true }).click()
  await expect(page.getByText('Awaiting evidence', { exact: true })).toBeVisible()
  await expect(page.getByRole('button', { name: 'Create rule' })).toHaveCount(0)
  // The cell's accessible name is the rule's; it also holds the category text that list rows draw.
  await page.getByRole('cell', { name: 'Gateway offline', exact: true }).click()
  const panel = page.locator('.property-panel')
  await expect(panel.getByRole('heading', { name: 'What to check' })).toBeVisible()
  await expect(panel.getByRole('button', { name: 'Save rule' })).toHaveCount(0)
  await expect(panel.getByRole('button', { name: 'Delete' })).toHaveCount(0)
  await page.getByRole('tab', { name: 'Delivery', exact: true }).click()
  await expect(page.getByRole('button', { name: 'Save webhook settings' })).toHaveCount(0)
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
  await expect(page.getByRole('link', { name: 'Firmware', exact: true })).toHaveAttribute('aria-current', 'page')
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

test('mobile navigation traps focus, supports Escape, and reaches the new workspaces', async ({ page, browserName }) => {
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
  // WebKit, as Safari by default, moves Tab only between text fields and links: buttons join the order only with
  // "Press Tab to highlight each item" on, which Playwright's WebKit does not set. The loop is checked in Chromium.
  if (browserName !== 'webkit') {
    await page.keyboard.press('Shift+Tab')
    await expect(close).toBeFocused()
    await page.keyboard.press('Shift+Tab')
    await expect(current).toBeFocused()
    await page.keyboard.press('Tab')
    await expect(close).toBeFocused()
  } else {
    await close.focus()
  }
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
  await expect(page.getByRole('heading', { name: 'My account', exact: true, level: 1 })).toBeVisible()
  expect(unexpected).toEqual([])
})

test('controller update modal traps focus, survives delayed dashboard data, snoozes on Escape, and deep-links in both themes', { tag: '@webkit' }, async ({ page }) => {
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
  await expect(page.getByRole('link', { name: 'Updates', exact: true })).toHaveAttribute('aria-current', 'page')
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
  // 1024 px: the device panel is a modal overlay there (from 1280 px it is docked and not modal).
  await page.setViewportSize({ width: 1024, height: 720 })
  await page.goto('/devices')

  const device = page.locator('tr[data-row]', { hasText: 'Gateway' })
  // The name: since Phase 26 a row can hold CPU reason triggers, and a click on one opens its note, not the panel.
  await device.locator('.device-face-name').click()
  const editor = page.getByRole('dialog', { name: 'Gateway' })
  const editorHeading = editor.getByRole('heading', { name: 'Gateway' })
  await expect(editor).toBeVisible()
  await expect(editorHeading).toBeFocused()
  releaseUpdate()

  const update = page.getByRole('dialog', { name: 'A newer oonfeeWRT version is available' })
  await expect(page.locator('.controller-update-dialog')).toBeHidden()
  await expect(editor).toBeVisible()
  await expect(editorHeading).toBeFocused()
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
    await expect(page.getByRole('link', { name: label, exact: true })).toHaveAttribute('aria-current', 'page')
    await expect(page).toHaveTitle(`${label} · Settings — oonfeeWRT`)
    await expect(navigation.getByRole('button', { name: 'Settings', exact: true })).toHaveAttribute('aria-current', 'page')
    await expect(navigation.getByRole('button', { name: label, exact: true })).toHaveCount(0)
    if (label === 'Firmware') await expect(page.getByRole('button', { name: 'Check OpenWrt catalogue' })).toBeVisible()
    else await expect(page.getByText('https://dns.example', { exact: true })).toBeVisible()
  }

  const current = (name: string) => expect(page.getByRole('link', { name, exact: true })).toHaveAttribute('aria-current', 'page')
  await page.getByRole('link', { name: 'Firmware', exact: true }).click()
  await expect(page).toHaveURL(/\/settings\?section=firmware$/)
  await page.getByRole('link', { name: 'Site', exact: true }).click()
  await expect(page).toHaveURL(/\/settings$/)
  await page.goBack()
  await current('Firmware')
  await page.goBack()
  await current('Integrations')
  await page.goForward()
  await current('Firmware')
  await page.reload()
  await current('Firmware')
  // Every section has its own URL, and the old ?section= values keep working.
  await page.goto('/settings?section=networks')
  await current('Networks')
  await page.goto('/settings?section=site')
  await current('Site')
  expect(serviceRequests).toEqual([])
  expect(unexpected).toEqual([])
})

test('viewer Settings links retain read-only firmware and integration controls', async ({ page }) => {
  const unexpected = await installControllerFixture(page, topology, { statistics: true, accountRole: 'viewer' })
  await page.goto('/settings?section=firmware')
  // Old: a card heading. New: the device is a row of the Installed firmware table.
  await expect(page.getByRole('table', { name: 'Installed firmware' }).getByText('Gateway', { exact: true })).toBeVisible()
  await expect(page.getByRole('button', { name: 'Check OpenWrt catalogue' })).toHaveCount(0)
  await page.getByRole('link', { name: 'Integrations', exact: true }).click()
  await expect(page.getByText('https://dns.example', { exact: true })).toBeVisible()
  for (const name of ['Edit connection', 'Check AdGuard', 'Check WireGuard']) {
    await expect(page.getByRole('button', { name, exact: true })).toHaveCount(0)
  }
  for (const name of ['Diagnostics', 'Backup and restore']) {
    await expect(page.getByRole('link', { name, exact: true })).toHaveCount(0)
  }
  await expect(page.getByRole('link', { name: 'Updates', exact: true })).toBeVisible()
  expect(unexpected).toEqual([])
})

test('denied Settings links replace history so Back does not trap viewers', async ({ page }) => {
  const unexpected = await installControllerFixture(page, topology, { accountRole: 'viewer' })
  await page.goto('/topology')
  await expect(page.getByRole('heading', { level: 1, name: 'Topology' })).toBeVisible()
  const previousHistoryLength = await page.evaluate(() => history.length)
  await page.goto('/settings?section=backups')
  await expect(page).toHaveURL(/\/settings$/)
  await expect(page.getByRole('link', { name: 'Site', exact: true })).toHaveAttribute('aria-current', 'page')
  await expect(page.getByRole('link', { name: 'Backup and restore', exact: true })).toHaveCount(0)
  expect(await page.evaluate(() => history.length)).toBe(previousHistoryLength + 1)

  await page.goBack()
  await expect(page).toHaveURL(/\/topology$/)
  await expect(page.getByRole('heading', { level: 1, name: 'Topology' })).toBeVisible()
  await page.goForward()
  await expect(page).toHaveURL(/\/settings$/)
  await expect(page.getByRole('link', { name: 'Site', exact: true })).toHaveAttribute('aria-current', 'page')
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
    await menu.getByRole('link', { name: 'My account', exact: true }).click()
    await expect(page.getByRole('heading', { name: 'My account', exact: true, level: 1 })).toBeVisible()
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

test('installed app shows a static offline page without caching controller data', async ({ page, context, browserName }) => {
  // Playwright's WebKit fails any navigation while the context is offline with "internal error" before a service
  // worker can answer it, so the offline page is checked in Chromium only.
  test.skip(browserName === 'webkit', 'Playwright WebKit cannot navigate offline through a service worker')
  const unexpected = await installControllerFixture(page)
  await page.goto('/')
  // The h1 says "Dashboard" until the data loads, then the headline sentence.
  await expect(page.getByRole('heading', { level: 1 })).toBeVisible()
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

/** GET /reports/routers: one router whose controller had a two-interval polling gap and one interval the router
 *  did not answer, so coverage and availability differ. */
function routerReportFixture(url: URL) {
  const from = Number(url.searchParams.get('from'))
  const to = Number(url.searchParams.get('to'))
  const step = to - from > 7 * 24 * 60 * 60 ? 3600 : 300
  const expected = Math.floor(to / step) - Math.ceil(from / step)
  const observed = expected - 2
  const figure = (average: number, peak: number) => ({ average, peak, observed, expected, samples: observed * 5, interval_seconds: step })
  const windows = Math.floor(to / 300) - Math.ceil(from / 300)
  return {
    from, to, resolution: step === 3600 ? '1h' : '5m', bucket_seconds: step, history_start: from - 86_400,
    routers: [{
      device_id: 1, name: 'Gateway', adopted_at: from - 86_400, paused_at: null,
      availability: { value: (windows - 3) / (windows - 2), observed: windows - 2, expected: windows, interval_seconds: 300,
        polls: (windows - 2) * 5, answered: (windows - 3) * 5, silent: step === 300 ? 1 : null },
      poll_round_trip_ms: figure(41.5, 230), memory_pct: figure(61.2, 64),
      interfaces: [{ key: 'wan', rx_bps: figure(1_250_000, 1_500_000), tx_bps: figure(340_000, 420_000) }],
    }],
  }
}

/** GET /reports/clients: one Wi-Fi client with a log gap (observed less than expected) and one wired client, unknown. */
function clientReportFixture(url: URL) {
  const from = Number(url.searchParams.get('from'))
  const to = Number(url.searchParams.get('to'))
  const expected = (to - from) * 1000
  const observed = expected - 3_600_000
  return {
    from, to, history_start_ms: (from - 86_400) * 1000, pruned_through_ms: null, truncated: false, clients_truncated: false,
    clients: [
      { mac: 'aa:bb:cc:dd:ee:01', name: 'Phone', state: 'measured', availability: { value: 0.9, present_ms: observed * 0.9, absent_ms: observed * 0.1, observed_ms: observed, expected_ms: expected },
        roams: 3, fast_roams: 1, disconnects: 2 },
      { mac: 'aa:bb:cc:dd:ee:02', name: 'Desk PC', state: 'unknown', reason: 'No Wi-Fi association line is retained for this client',
        availability: { value: null, present_ms: 0, absent_ms: 0, observed_ms: 0, expected_ms: expected }, roams: 0, fast_roams: 0, disconnects: 0 },
    ],
  }
}

/** GET /reports/roams: three roams of the one Wi-Fi client between two access points. */
function roamReportFixture(url: URL) {
  const from = Number(url.searchParams.get('from'))
  const to = Number(url.searchParams.get('to'))
  const roam = (ago: number, a: number, b: number, fast: boolean) => ({ at_ms: (to - ago) * 1000, client_mac: 'aa:bb:cc:dd:ee:01', client_name: 'Phone',
    from_device_id: a, from_name: a === 1 ? 'Gateway' : 'Hall AP', from_iface: 'phy1-ap0', to_device_id: b, to_name: b === 1 ? 'Gateway' : 'Hall AP', to_iface: 'phy1-ap0', fast_transition: fast })
  return {
    from, to, history_start_ms: (from - 86_400) * 1000, pruned_through_ms: null, truncated: false, total: 3, limit: 200,
    roams: [roam(600, 1, 2, true), roam(4_000, 2, 1, false), roam(9_000, 1, 2, false)],
    pairs: [{ from_device_id: 1, from_name: 'Gateway', to_device_id: 2, to_name: 'Hall AP', roams: 2, fast: 1 },
      { from_device_id: 2, from_name: 'Hall AP', to_device_id: 1, to_name: 'Gateway', roams: 1, fast: 0 }],
  }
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
        has_password: true, tls_fingerprint: '', revision: 1,
      },
      // History off (the default): the panel reads only the controller's own store.
      '/api/v1/integrations/adguard/history': {
        enabled: false, interval_s: 3600, revision: 1, changed_at: null, changed_by: '', last_attempt_at: null,
        last_success_at: null, last_outcome: '', bucket_s: 3600, retention_days: 90, range: '24h',
        from: 1_787_914_000_000, to: 1_788_000_400_000, points: [],
      },
      // No SNMP device is saved (the default): nothing is read.
      '/api/v1/integrations/snmp': { targets: [], max_targets: 16, interval_s: 60 },
      '/api/v1/integrations/mqtt': {
        configured: false, host: '', port: 0, tls: false, tls_fingerprint: '', username: '', has_password: false,
        topic_prefix: '', client_id: '', enabled: false, revision: 0, changed_at: null, changed_by: '',
        topics: { status: 'oonfeewrt/status', devices: 'oonfeewrt/devices/+/state', wan: 'oonfeewrt/wan/state', alerts: 'oonfeewrt/alerts', test: 'oonfeewrt/test' },
        status: { state: 'off', last_error: '', last_error_at: null, connected_at: null, last_publish_at: null, published: 0, queued_alerts: 0, dropped_alerts: 0 },
        disclosure: ['No client MAC address, client name or client address is ever sent.'], caveats: ['Nothing is published until you turn publishing on.'],
        default_topic_prefix: 'oonfeewrt',
        discovery: { enabled: false, prefix: 'homeassistant', default_prefix: 'homeassistant', topic: 'homeassistant/device/+/config', retained_prefix: '', disclosure: [], caveats: [] },
      },
      '/api/v1/devices': options.statistics ? statisticsDevices : { devices: [] },
      '/api/v1/devices/trends': { from: 0, to: 0, bucket_ms: 300_000, resolution: '5m', devices: [] },
      ...(options.statistics ? { '/api/v1/devices/1/series': statisticsCatalog } : {}),
      '/api/v1/clients': clientPage,
      // Sticky-client detection off and no access point: the Clients page reads it and shows no verdict.
      '/api/v1/clients/signal': {
        from: 1_787_913_600_000, to: 1_788_000_000_000, bucket_s: 300,
        setting: { rssi_dbm: null, dwell_min: 30, revision: 0, changed_at: null, changed_by: '' },
        access_points: [], clients: [], sources: [],
      },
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
      '/api/v1/tokens': apiTokens,
      '/api/v1/mcp': mcpAccess,
      '/api/v1/radios': radios,
      '/api/v1/discovery': { networks: [], skipped: [], hosts: 0 },
      '/api/v1/roaming/neighbours': { ran: false },
      '/api/v1/site/mesh-health': { links: [], note: 'No configured mesh links.' },
      '/api/v1/site/roaming-status': { ssids: [], skipped: [], note: 'No access point carries a WLAN yet.' },
      '/api/v1/site/steering-status': { devices: [], interval_s: 300, note: 'No adopted device is an access point, so there is no usteer status to show.' },
    }
    const body = path.startsWith('/api/v1/stats/')
      ? options.statistics
        ? statisticsSeries(url)
        : { device_id: 7, kind: path.split('/').at(-1), key: 'radio0', resolution: '5m', points: [] }
      : path === '/api/v1/reports/routers' ? routerReportFixture(url)
      : path === '/api/v1/reports/clients' ? clientReportFixture(url)
      : path === '/api/v1/reports/roams' ? roamReportFixture(url)
      // No shared layout saved yet for either mode.
      : path === '/api/v1/topology/layout' ? { mode: url.searchParams.get('mode') ?? 'current', revision: 0, positions: {}, updated_at: 0, updated_by: '' }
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
  await page.getByRole('dialog', { name: 'Account', exact: true }).getByRole('link', { name: 'My account', exact: true }).click()
}

/** The element lies inside the container (a sheet or a panel, which sit outside main) and inside the viewport. */
async function expectWithin(page: Page, container: Locator, locator: Locator) {
  await locator.scrollIntoViewIfNeeded()
  const [box, element] = await Promise.all([container.boundingBox(), locator.boundingBox()])
  const viewport = page.viewportSize()!
  expect(box).not.toBeNull()
  expect(element).not.toBeNull()
  expect(element!.x).toBeGreaterThanOrEqual(Math.max(box!.x, 0) - 1)
  expect(element!.x + element!.width).toBeLessThanOrEqual(Math.min(box!.x + box!.width, viewport.width) + 1)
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
    // A transparent control (a page tab) sits on the nearest ancestor that paints a background.
    let painted: Element | null = element
    while (painted && /rgba\(.*,\s*0\)|transparent/.test(getComputedStyle(painted).backgroundColor)) painted = painted.parentElement
    const background = luminance(getComputedStyle(painted ?? document.body).backgroundColor)
    return (Math.max(foreground, background) + .05) / (Math.min(foreground, background) + .05)
  })
}

for (const viewport of [{ width: 1280, height: 720 }, { width: 1440, height: 900 }]) {
  for (const theme of ['dark', 'light'] as const) {
    test(`${viewport.width}x${viewport.height} ${theme} Dashboard fits and discloses by keyboard`, { tag: '@webkit' }, async ({ page }) => {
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

// A details popover opens beside the control that opened it (under it, or over it when there is no room under it),
// inside the window, not at the window's top right corner, and on a phone too: no bottom sheet that covers its trigger.
for (const width of [1440, 390, 320]) {
  test(`${width}px a details popover opens beside its trigger`, { tag: '@webkit' }, async ({ page }) => {
    await page.setViewportSize({ width, height: width > 720 ? 900 : 700 })
    const unexpectedRequests = await installControllerFixture(page)
    const cases = [
      { path: '/', trigger: 'Impact & consent', panel: 'Speed test impact & consent' },
      { path: '/', trigger: 'How is this measured?', panel: 'How the internet figures are measured' },
      { path: '/', trigger: 'How are these counted?', panel: 'How the access point figures are counted' },
      { path: '/settings', trigger: 'Why? About the site identity', panel: 'Site identity' },
    ]
    for (const { path, trigger: name, panel: title } of cases) {
      await page.goto(path)
      const trigger = page.getByRole('button', { name, exact: true })
      await trigger.scrollIntoViewIfNeeded()
      await trigger.click()
      const panel = page.getByRole('dialog', { name: title })
      await expect(panel).toBeVisible()
      const [t, p] = [(await trigger.boundingBox())!, (await panel.boundingBox())!]
      const under = Math.abs(p.y - (t.y + t.height + 6)) <= 1
      const over = Math.abs(p.y + p.height - (t.y - 6)) <= 1
      expect(under || over, `${name}: panel ${JSON.stringify(p)} against trigger ${JSON.stringify(t)}`).toBe(true)
      expect(p.x).toBeGreaterThanOrEqual(7.5)
      expect(p.x + p.width).toBeLessThanOrEqual(width - 7.5)
      expect(p.y).toBeGreaterThanOrEqual(7.5)
      expect(p.y + p.height).toBeLessThanOrEqual(page.viewportSize()!.height - 7.5)
      await page.keyboard.press('Escape')
      await expect(panel).toBeHidden()
    }
    expect(unexpectedRequests).toEqual([])
  })
}

// The fixture pages are about a window tall, too short to carry a trigger to either edge. A window's worth of space
// before and after the page content gives room, in whatever box scrolls the trigger (the page itself when none does).
async function roomToScroll(page: Page, name: string) {
  await page.getByRole('button', { name, exact: true }).evaluate((button) => {
    let box: HTMLElement | null = button.parentElement
    while (box && box !== document.body && !/(auto|scroll)/.test(getComputedStyle(box).overflowY)) box = box.parentElement
    const scroller = !box || box === document.body ? document.body : box
    for (const where of ['afterbegin', 'beforeend'] as const) {
      const spacer = document.createElement('div')
      spacer.style.height = `${window.innerHeight * 1.5}px`
      spacer.setAttribute('aria-hidden', 'true')
      scroller.insertAdjacentElement(where, spacer)
    }
  })
}

// Scrolls whatever box scrolls the trigger.
async function scrollTriggerBy(page: Page, name: string, dy: number) {
  await page.getByRole('button', { name, exact: true }).evaluate((button, dy) => {
    let box: HTMLElement | null = button.parentElement
    while (box && box !== document.body && !/(auto|scroll)/.test(getComputedStyle(box).overflowY)) box = box.parentElement
    const scroller = !box || box === document.body ? document.scrollingElement! : box
    scroller.scrollTop += dy
  }, dy)
}

// While its trigger is in sight the panel follows it and stays inside the window, Close included; once the trigger
// scrolls out of sight the panel closes without scrolling the page back, and focus goes to a control in sight near
// the trigger, not to the unseen trigger.
for (const width of [1440, 390]) {
  test(`${width}px a details popover stays in the window while scrolled and closes when its trigger leaves`, { tag: '@webkit' }, async ({ page }) => {
    await page.setViewportSize({ width, height: 700 })
    const unexpectedRequests = await installControllerFixture(page)
    await page.goto('/')
    const name = 'How is this measured?'
    const title = 'How the internet figures are measured'
    const trigger = page.getByRole('button', { name, exact: true })
    await roomToScroll(page, name)
    await trigger.evaluate((button) => button.scrollIntoView({ block: 'end' }))
    await trigger.focus()
    await page.keyboard.press('Enter')
    const panel = page.getByRole('dialog', { name: title })
    const close = panel.getByRole('button', { name: `Close ${title}` })
    await expect(close).toBeFocused()
    const height = page.viewportSize()!.height
    // Where the trigger stops showing: the top of the box that scrolls it, or the foot of a bar drawn over that box
    // (the phone's fixed top bar), whichever is lower.
    const clipTop = await trigger.evaluate((button) => {
      let box: HTMLElement | null = button.parentElement
      while (box && box !== document.body && !/(auto|scroll)/.test(getComputedStyle(box).overflowY)) box = box.parentElement
      const scrollTop = !box || box === document.body ? 0 : Math.max(0, box.getBoundingClientRect().top)
      const bar = document.querySelector<HTMLElement>('.app-topbar')
      const barFoot = bar && /fixed|sticky/.test(getComputedStyle(bar).position) ? bar.getBoundingClientRect().bottom : 0
      return Math.max(scrollTop, barFoot)
    })
    let panelAbove = false
    let steps = 0
    while (steps++ < 80) {
      // Hidden, the dialog is out of the accessibility tree and the locator matches nothing: stop there.
      const p = await panel.boundingBox({ timeout: 500 }).catch(() => null)
      const c = p && await close.boundingBox({ timeout: 500 }).catch(() => null)
      if (!p || !c) break
      panelAbove ||= (await panel.getAttribute('data-placement', { timeout: 500 }).catch(() => null)) === 'above'
      expect(p.y, `step ${steps}: panel ${JSON.stringify(p)}`).toBeGreaterThanOrEqual(7.5)
      expect(p.y + p.height, `step ${steps}: panel ${JSON.stringify(p)}`).toBeLessThanOrEqual(height - 7.5)
      expect(c.y).toBeGreaterThanOrEqual(7.5)
      await scrollTriggerBy(page, name, 40)
    }
    // It started over the trigger, near the window's foot, and followed it up under it.
    expect(panelAbove).toBe(true)
    await expect(panel).toBeHidden()
    await expect(trigger).not.toBeFocused()
    // Focus is on a control the reader can see, and its ring shows.
    const focused = await page.evaluate(() => {
      const el = document.activeElement as HTMLElement | null
      if (!el || el === document.body) return null
      const r = el.getBoundingClientRect()
      const hit = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2)
      return { drawn: !!hit && el.contains(hit), top: r.top, bottom: r.bottom, ring: el.matches(':focus-visible') }
    })
    expect(focused, 'a focused control').not.toBeNull()
    expect(focused!.drawn && focused!.ring, JSON.stringify(focused)).toBe(true)
    expect(focused!.top).toBeGreaterThanOrEqual(clipTop - 0.5)
    expect(focused!.bottom).toBeLessThanOrEqual(height + 0.5)
    // It closed only once the trigger had gone, and closing did not scroll it back.
    const t = (await trigger.boundingBox())!
    expect(t.y + t.height, `trigger ${JSON.stringify(t)} against a clip at ${clipTop}`).toBeLessThanOrEqual(clipTop + 0.5)
    expect(t.y + t.height).toBeGreaterThan(clipTop - 41)
    expect(unexpectedRequests).toEqual([])
  })
}

// A sticky header (or any bar drawn on top) can cover a trigger whose box still lies inside its scroll box. Half
// covered, or all but a thin strip, the trigger still shows and the panel stays; wholly covered, the panel closes and
// focus goes back to the trigger, moved just clear of the bar so its focus ring can be seen.
test('1440px a details popover closes when something drawn on top covers its trigger', { tag: '@webkit' }, async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 })
  const unexpectedRequests = await installControllerFixture(page)
  await page.goto('/')
  const title = 'How the internet figures are measured'
  const trigger = page.getByRole('button', { name: 'How is this measured?', exact: true })
  // Room above the trigger, so the page can scroll it out from under the bar.
  await roomToScroll(page, 'How is this measured?')
  await trigger.evaluate((button) => button.scrollIntoView({ block: 'center' }))
  await trigger.focus()
  await page.keyboard.press('Enter')
  const panel = page.getByRole('dialog', { name: title })
  await expect(panel.getByRole('button', { name: `Close ${title}` })).toBeFocused()
  // A bar over part of the trigger from its top, or all of it, then a scroll event as a moving header would give.
  const cover = (fraction: number) => trigger.evaluate((button, f) => {
    const r = button.getBoundingClientRect()
    const bar = document.querySelector<HTMLDivElement>('#cover-bar') ?? document.body.appendChild(Object.assign(document.createElement('div'), { id: 'cover-bar' }))
    Object.assign(bar.style, { position: 'fixed', zIndex: '30', left: '0', right: '0', top: `${r.top - 4}px`, height: `${4 + r.height * f}px`, background: 'gray' })
    window.dispatchEvent(new Event('scroll'))
  }, fraction)
  for (const fraction of [0.5, 0.88]) {
    await cover(fraction)
    await page.waitForTimeout(100)
    await expect(panel, `trigger ${fraction * 100}% covered`).toBeVisible()
  }
  await cover(1.2)
  await expect(panel).toBeHidden()
  await expect(trigger).toBeFocused()
  expect(await trigger.evaluate((button) => {
    const r = button.getBoundingClientRect()
    const bar = document.querySelector('#cover-bar')!.getBoundingClientRect()
    const hit = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2)
    return { clear: r.top >= bar.bottom, drawn: !!hit && button.contains(hit), ring: button.matches(':focus-visible') }
  })).toEqual({ clear: true, drawn: true, ring: true })
  expect(unexpectedRequests).toEqual([])
})

// A mouse-opened panel waits for the pointer to cross the gap between trigger and panel, slowly, whichever side the
// panel opened on; leaving for good closes it.
test('1440px a mouse-opened popover survives a slow crossing to its panel', { tag: '@webkit' }, async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 })
  const unexpectedRequests = await installControllerFixture(page)
  for (const [path, name, title, edge] of [
    ['/', 'How is this measured?', 'How the internet figures are measured', 'top'],
    ['/', 'How is this measured?', 'How the internet figures are measured', 'bottom'],
    ['/settings', 'Why? About the site identity', 'Site identity', 'top'],
  ] as const) {
    await page.goto(path)
    const trigger = page.getByRole('button', { name, exact: true })
    await roomToScroll(page, name)
    // Near the window's top the panel opens under the trigger; near its bottom, over it.
    await trigger.evaluate((button, edge) => button.scrollIntoView({ block: edge === 'top' ? 'start' : 'end' }), edge)
    const t = (await trigger.boundingBox())!
    await page.mouse.move(t.x + t.width / 2, t.y + t.height / 2)
    await page.mouse.down()
    await page.mouse.up()
    const panel = page.getByRole('dialog', { name: title })
    await expect(panel).toBeVisible()
    const placement = await panel.getAttribute('data-placement')
    expect(placement, `${name} near the ${edge}`).toBe(edge === 'top' ? 'below' : 'above')
    const p = (await panel.boundingBox())!
    const into = placement === 'below' ? p.y + 12 : p.y + p.height - 12
    // 30 steps over the 6 px gap and the panel edge: each step lands about a frame apart.
    await page.mouse.move(t.x + t.width / 2, into, { steps: 30 })
    await page.waitForTimeout(500)
    await expect(panel, `${name} near the ${edge}`).toBeVisible()
    await page.mouse.move(4, 4)
    await expect(panel).toBeHidden()
  }
  expect(unexpectedRequests).toEqual([])
})

// A long panel scrolls inside itself while its title and Close stay put; Close, reached after that scroll, closes it
// and gives focus back to the trigger. Both anchored panels: the shared details popover and the speed-test one.
test('320px Close in a popover scrolled inside itself stays in place and closes it', { tag: '@webkit' }, async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 480 })
  const unexpectedRequests = await installControllerFixture(page)
  for (const [name, title, closeName] of [
    ['Impact & consent', 'Speed test impact & consent', 'Close speed test impact and consent'],
    ['How is this measured?', 'How the internet figures are measured', 'Close How the internet figures are measured'],
  ] as const) {
    await page.goto('/')
    const trigger = page.getByRole('button', { name, exact: true })
    await trigger.scrollIntoViewIfNeeded()
    await trigger.focus()
    await page.keyboard.press('Enter')
    const panel = page.getByRole('dialog', { name: title })
    const close = panel.getByRole('button', { name: closeName })
    await expect(close).toBeFocused()
    const before = (await close.boundingBox())!
    const scrolled = await panel.evaluate((el) => {
      el.scrollTop = el.scrollHeight
      return el.scrollTop
    })
    expect(scrolled, `${title} is long enough to scroll at 320 x 480`).toBeGreaterThan(40)
    const after = (await close.boundingBox())!
    expect(Math.abs(after.y - before.y), `${title}: Close moved from ${before.y} to ${after.y}`).toBeLessThanOrEqual(1)
    // A real pointer press: Close must be what is drawn at that point, not text scrolled over it.
    await close.click()
    await expect(panel).toBeHidden()
    await expect(trigger).toBeFocused()
  }
  expect(unexpectedRequests).toEqual([])
})

test.describe('details popover on a coarse pointer', { tag: '@webkit' }, () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true })

  // Both the control that opens the panel and its close button take a finger: a 44 px square around each one's
  // centre lands on it (the trigger's text line stays as it is).
  test('the trigger and the close button are 44 px targets', async ({ page }) => {
    await installControllerFixture(page)
    // What sits at each corner of the 44 px square (just inside its rounded corners, as the other target checks
    // probe): the button, or the element that covers it there.
    const whole44 = (button: import('@playwright/test').Locator) => button.evaluate((el) => {
      const rect = el.getBoundingClientRect()
      const x = rect.left + rect.width / 2, y = rect.top + rect.height / 2
      const hit = (dx: number, dy: number) => {
        const at = document.elementFromPoint(x + dx, y + dy)
        return at?.closest('button') === el || `${at?.tagName}.${at?.className}`
      }
      return [hit(-20, -20), hit(20, -20), hit(-20, 20), hit(20, 20)]
    })
    for (const [path, name, title] of [
      ['/', 'How is this measured?', 'How the internet figures are measured'],
      ['/settings', 'Why? About the site identity', 'Site identity'],
    ]) {
      await page.goto(path)
      expect(await page.evaluate(() => matchMedia('(pointer: coarse)').matches)).toBe(true)
      const trigger = page.getByRole('button', { name, exact: true })
      await trigger.scrollIntoViewIfNeeded()
      expect(await whole44(trigger), `${name} target`).toEqual([true, true, true, true])
      await trigger.tap()
      const close = page.getByRole('dialog', { name: title }).getByRole('button', { name: `Close ${title}` })
      const box = (await close.boundingBox())!
      expect(box.width).toBeGreaterThanOrEqual(44)
      expect(box.height).toBeGreaterThanOrEqual(44)
      expect(await whole44(close), `Close ${title} target`).toEqual([true, true, true, true])
    }
  })
})

// Line heights follow the text the browser draws: with every text size doubled (as text-only zoom does), no line of
// Settings text (group descriptions, row help, read-only notices) or of the speed-test card is set tighter than its
// own text, so lines never overlap. A close button's lone "×" is a glyph centred in a fixed box, not a line of text,
// and is left out.
for (const width of [1440, 390]) {
  test(`${width}px Settings text and the speed-test card keep their leading at doubled text`, async ({ page }) => {
    await page.setViewportSize({ width, height: 900 })
    await installControllerFixture(page)
    for (const [path, selector] of [['/settings', '.settings-group'], ['/', '.dash-speed']]) {
      await page.goto(path)
      await expect(page.locator(selector).first()).toBeVisible()
      await doubleTextSizes(page)
      const tight = await page.evaluate((selector) => [...document.querySelectorAll<HTMLElement>(selector)]
        .flatMap((root) => [root, ...root.querySelectorAll<HTMLElement>('*')])
        .filter((element) => !element.matches('button[aria-label^="Close"]')
          && [...element.childNodes].some((node) => node.nodeType === Node.TEXT_NODE && node.textContent!.trim()))
        .map((element) => {
          const style = getComputedStyle(element)
          return { text: element.textContent!.trim().slice(0, 40), size: parseFloat(style.fontSize), leading: style.lineHeight }
        })
        .filter(({ size, leading }) => leading !== 'normal' && parseFloat(leading) < size * 1.15), selector)
      expect(tight, `${path} ${selector}`).toEqual([])
    }
  })
}

test('Dashboard keeps keyboard focus on a moved section when the width crosses 1024 px', { tag: '@webkit' }, async ({ page }) => {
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
      // On load the app moves focus to the headline in a timer; let it land first so it cannot take focus back.
      await expect(page.locator('h1.dash-headline')).toBeFocused()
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

test('Dashboard text keeps clear of itself when text is doubled at 320 px', { tag: '@webkit' }, async ({ page }) => {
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
  // At 320 px the four figure columns leave no room for a name, so each access point is a block from the start.
  const columnNames = ['Airtime, %', 'Avg clients', 'Client trend', 'Wi-Fi quality, /100']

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
  expect(doubled.shownNames).toEqual(expect.arrayContaining(columnNames))
  expect(doubled.namesOutside).toEqual([])
  expect(doubled.titleClipped).toBeLessThanOrEqual(0)
  expect(doubled.mainOverflow).toBeLessThanOrEqual(0)
  // The table is still a table to assistive technology, and the row still opens its device.
  await expect(accessPoints.getByRole('columnheader')).toHaveCount(5)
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
    // The sources line is a caveat with its "What is not collected?" popover, not a notice box.
    const ipv6 = page.getByRole('group', { name: 'Warning: IPv6 router advertisements' })
    await expect(ipv6).toHaveAttribute('data-compact', 'true')
    await expectWithinMain(page, ipv6)
    await expect(ipv6.getByText('Warning', { exact: true })).toBeVisible()
    await expect(ipv6.getByText(
      /LAN IPv6 advertisements have no usable upstream route.*IPv4 is unaffected/,
    )).toBeVisible()
    const sourceDisclosure = page.getByRole('button', { name: 'What is not collected?' })
    await expectWithinMain(page, sourceDisclosure)
    await sourceDisclosure.focus()
    await sourceDisclosure.press('Enter')
    const sourceDialog = page.getByRole('dialog', { name: 'General event sources' })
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
      expect((await ipv6.boundingBox())!.height).toBeLessThanOrEqual(72)
      const borders = await ipv6.evaluate((element) => {
        const style = getComputedStyle(element)
        return { perimeter: style.borderTopColor, rail: style.borderLeftColor }
      })
      expect(borders.perimeter).not.toBe(borders.rail)
    }

    await page.goto('/settings?section=wireless')
    const uplinks = page.locator('[data-setting="uplinks"]')
    const neighbours = page.locator('[data-setting="neighbours"]')
    for (const group of [uplinks, neighbours]) {
      await expect(group).toBeVisible()
      await expectWithinMain(page, group)
    }
    // The one-line purpose stays; the mechanics are behind "Why?" in a nonmodal popover.
    await expect(uplinks).toContainText('Bridges an uncabled device over Wi-Fi; the target network must allow wireless bridges.')
    const uplinkDisclosure = uplinks.getByRole('button', { name: 'Why? About wireless uplinks' })
    await uplinkDisclosure.focus()
    await uplinkDisclosure.press('Enter')
    const uplinkDialog = page.getByRole('dialog', { name: 'Wireless uplinks' })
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

test('Topology opens a deep-linked link in the docked panel and stays usable after closing it', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 })
  const unexpectedRequests = await installControllerFixture(page)
  await page.goto('/topology?open=link:1')

  const panel = page.getByRole('complementary', { name: 'Details: Access point to Gateway' })
  await expect(panel).toBeVisible()
  await expect.poll(() => panel.evaluate((element) => element.contains(document.activeElement))).toBe(true)
  await expect(panel.getByRole('button', { name: 'Gateway' })).toBeVisible()
  await expect(panel.getByText('lan2', { exact: true })).toBeVisible()

  // The map starts 16 px under the top bar and fills the rest of the page.
  const [bar, toolbar, stage] = await Promise.all([
    page.locator('.app-topbar').boundingBox(),
    page.getByRole('group', { name: 'Topology controls' }).boundingBox(),
    page.locator('.topology-stage').boundingBox(),
  ])
  expect(Math.round(toolbar!.y - (bar!.y + bar!.height))).toBe(16)
  expect(toolbar!.height).toBe(40)
  expect(Math.round(stage!.y + stage!.height)).toBeGreaterThan(900 - 32)

  await panel.getByRole('button', { name: 'Close' }).click()
  await expect(panel).toHaveCount(0)
  await expect(page).toHaveURL(/\/topology$/)
  await expect(page.getByRole('treeitem', { name: /^Access point/ })).toBeFocused()
  await page.locator('.topology-link-label', { hasText: 'lan2' }).click()
  await expect(page.getByRole('complementary', { name: 'Details: Access point to Gateway' })).toBeVisible()
  const overflow = await readOverflow(page)
  expect(overflow.document).toBeLessThanOrEqual(1)
  expect(unexpectedRequests).toEqual([])
})

test('Topology overlay panel closes with Escape and leaves the map clickable', async ({ page }) => {
  await page.setViewportSize({ width: 1024, height: 768 })
  const unexpectedRequests = await installControllerFixture(page)
  await page.goto('/topology')
  const label = page.locator('.topology-link-label', { hasText: 'lan2' })
  await label.click()
  const dialog = page.getByRole('dialog', { name: 'Access point to Gateway' })
  await expect(dialog).toBeVisible()
  await expect(page.locator('#main-content')).toHaveAttribute('inert', '')
  await page.keyboard.press('Escape')
  await expect(dialog).toHaveCount(0)
  await expect(page.locator('#main-content')).not.toHaveAttribute('inert', '')
  await page.getByRole('button', { name: /Not currently placed/ }).click()
  await expect(page.getByRole('list', { name: 'Not currently placed' }).getByText('Internet')).toBeVisible()
  await label.click()
  await expect(dialog).toBeVisible()
  expect(unexpectedRequests).toEqual([])
})

// A group too big for the canvas: opening it keeps the group (and its focus ring) in view rather than scrolling to
// its first client, and each client reached by the arrow keys is drawn clear of the legend and zoom controls that
// lie over the canvas's foot.
test('1280px a Topology client group too big for the canvas stays in sight by keyboard', { tag: '@webkit' }, async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 720 })
  const clients = Array.from({ length: 24 }, (_, i) => ({ id: `client:${i + 1}`, kind: 'client', name: `Laptop ${i + 1}`, synthetic: false }))
  const crowded = {
    ...topology,
    nodes: [...topology.nodes.filter((node) => node.kind !== 'client'), ...clients],
    edges: [...topology.edges, ...clients.map((client, i) => ({
      ...topology.edges[0], id: 100 + i, child_id: client.id, parent_id: 'device:2', parent_port: 'phy0-ap0', medium: 'wireless',
    }))],
  }
  const unexpectedRequests = await installControllerFixture(page, crowded)
  await page.goto('/topology')
  const clear = () => page.evaluate(() => {
    const item = document.activeElement!
    const r = item.getBoundingClientRect()
    const canvas = document.querySelector('.topology-viewport')!.getBoundingClientRect()
    const foot = Math.min(...['.topology-legend', '.topology-zoom'].map((s) => document.querySelector(s)!.getBoundingClientRect().top))
    const name = item.getAttribute('aria-label')!.split(',')[0]
    return r.top >= canvas.top && r.left >= canvas.left && r.right <= canvas.right && r.bottom <= foot ? name : `${name} hidden`
  })
  const group = page.getByRole('treeitem', { name: /^24 clients/ })
  await group.focus()
  await page.keyboard.press('Enter')
  await expect(group).toHaveAttribute('aria-expanded', 'true')
  await expect.poll(clear).toBe('24 clients')
  await page.keyboard.press('ArrowRight')
  await expect.poll(clear).toBe('Laptop 1')
  for (let i = 2; i <= 24; i++) {
    await page.keyboard.press('ArrowDown')
    await expect.poll(clear).toBe(`Laptop ${i}`)
  }
  await page.keyboard.press('Home')
  await expect.poll(clear).toBe('Laptop 1')
  expect(unexpectedRequests).toEqual([])
})

// On a phone at the highest map zoom one node is wider than the canvas. Focus reached by the arrow keys lands on a node
// drawn only as wide as the canvas shows, wholly inside it (its focus ring too, painted), clear of the legend and zoom
// controls, its name cut with an ellipsis rather than by the canvas's edge, and a group's chevron in sight. So does
// focus that stays put through a keyboard zoom, or comes into the tree by Tab.
test('320px at 200% map zoom a focused Topology node wider than the canvas is fitted inside it, above the legend', { tag: '@webkit' }, async ({ page, browserName }) => {
  await page.setViewportSize({ width: 320, height: 720 })
  const clients = Array.from({ length: 6 }, (_, i) => ({ id: `client:${i + 1}`, kind: 'client', name: `Laptop ${i + 1}`, synthetic: false }))
  const crowded = {
    ...topology,
    nodes: [...topology.nodes.filter((node) => node.kind !== 'client'), ...clients],
    edges: [...topology.edges, ...clients.map((client, i) => ({
      ...topology.edges[0], id: 100 + i, child_id: client.id, parent_id: 'device:2', parent_port: 'phy0-ap0', medium: 'wireless',
    }))],
  }
  const unexpectedRequests = await installControllerFixture(page, crowded)
  await page.goto('/topology')
  // A phone opens the link list; the map is one press away.
  await page.getByRole('button', { name: 'View as map' }).click()
  const zoomIn = page.getByRole('button', { name: 'Zoom in' })
  while (await zoomIn.isEnabled()) await zoomIn.click()
  const shown = () => page.evaluate(() => {
    const item = document.activeElement as HTMLElement
    if (item?.getAttribute('role') !== 'treeitem') return `focus on ${item?.outerHTML.slice(0, 80) ?? 'nothing'}`
    const r = item.getBoundingClientRect()
    const canvas = document.querySelector('.topology-viewport')!.getBoundingClientRect()
    const foot = Math.min(...['.topology-legend', '.topology-zoom'].map((s) => document.querySelector(s)!.getBoundingClientRect().top))
    const name = item.getAttribute('aria-label')!.split(',')[0]
    const label = item.querySelector<HTMLElement>('.topology-node-name')!
    const chevron = item.querySelector('.topology-node-chevron')?.getBoundingClientRect()
    // The closed "Not currently placed" handle floats over the canvas's top, as the legend does over its foot.
    const handle = document.querySelector('.topology-unplaced:not([data-open="true"])')?.getBoundingClientRect()
    const head = Math.max(canvas.top, handle && handle.right > r.left && handle.left < r.right ? handle.bottom : canvas.top)
    const inside = r.left - 4 >= canvas.left && r.right + 4 <= canvas.right && r.top >= head && r.bottom <= foot
    const ellipsis = label.scrollWidth > label.clientWidth || label.textContent === name
    const chevronShown = !chevron || (chevron.left >= canvas.left && chevron.right <= canvas.right)
    const style = getComputedStyle(item)
    const ring = style.outlineStyle !== 'none' && parseFloat(style.outlineWidth) > 0
    return inside && ellipsis && chevronShown && ring ? name : `${name} hidden ${JSON.stringify({ inside, ellipsis, chevronShown, ring })}`
  })
  const group = page.getByRole('treeitem', { name: /^6 clients/ })
  await group.focus()
  await page.keyboard.press('Enter')
  await expect(group).toHaveAttribute('aria-expanded', 'true')
  await expect.poll(shown).toBe('6 clients')
  await page.keyboard.press('ArrowRight')
  await expect.poll(shown).toBe('Laptop 1')
  for (let i = 2; i <= 6; i++) {
    await page.keyboard.press('ArrowDown')
    await expect.poll(shown).toBe(`Laptop ${i}`)
  }
  await page.keyboard.press('ArrowLeft')
  await expect.poll(shown).toBe('6 clients')
  // Zoomed out a step and back in from the keyboard, the focused node is fitted again at each zoom.
  await page.keyboard.press('-')
  await expect.poll(shown).toBe('6 clients')
  await page.keyboard.press('+')
  await expect.poll(shown).toBe('6 clients')
  // Focus that comes in by Tab, with the node scrolled away, brings it back fitted. (WebKit, as Safari by default,
  // tabs only to fields and links, so this is Chromium's.)
  if (browserName !== 'webkit') {
    await page.keyboard.press('Shift+Tab')
    await page.locator('.topology-viewport').evaluate((viewport) => viewport.scrollTo(0, 0))
    await page.keyboard.press('Tab')
    await expect.poll(shown).toBe('6 clients')
  }
  // A key event the browser does not count as keyboard use (synthetic, after a pointer press elsewhere) still leaves a
  // ring on the node it focuses: the tree draws it itself while it is walked from the keyboard.
  await page.getByRole('heading', { name: 'Topology' }).click()
  await group.evaluate((item) => item.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowRight', bubbles: true })))
  await expect.poll(shown).toBe('Laptop 1')
  // The zoomed drawing makes the canvas tall; the wrapped toolbar above it keeps all its rows, none under the canvas.
  const covered = await page.evaluate(() => {
    const stage = document.querySelector('.topology-stage')!.getBoundingClientRect()
    return [...document.querySelectorAll('[aria-label="Topology controls"] button, [aria-label="Topology controls"] label')]
      .filter((control) => control.getBoundingClientRect().bottom > stage.top).map((control) => control.textContent)
  })
  expect(covered).toEqual([])
  // Opened on a phone, the "Not currently placed" list stands above the canvas instead of lying over the drawing.
  await page.getByRole('button', { name: /Not currently placed/ }).click()
  const overlap = await page.evaluate(() => document.querySelector('.topology-unplaced')!.getBoundingClientRect().bottom
    - document.querySelector('.topology-viewport')!.getBoundingClientRect().top)
  expect(overlap).toBeLessThanOrEqual(0)
  expect(unexpectedRequests).toEqual([])
})

// A classic scrollbar (one that takes room, as on a desktop with a mouse) appearing in the property panel's body must
// not narrow its content: WebKit then rewrapped a property value onto another line without growing its grid row, and
// the value ran over the next section. Headless Chromium hides scrollbars by default, so this test launches its own
// without that flag and styles the scrollbars, which makes them classic.
test.describe('property panel with classic scrollbars', () => {
  let browser: Browser | undefined
  test.afterEach(async () => { await browser?.close() })

  test('1440px the property panel content keeps its width when a classic scrollbar appears', async ({ playwright, browserName, baseURL }) => {
    // WebKit reserves a gutter only when the platform's scrollbars are classic, and Playwright's WebKit on macOS has
    // overlay ones: a styled scrollbar there takes room, but `scrollbar-gutter` reserves none, so this cannot be
    // shown headless in WebKit. It is shown in the in-app browser with classic scrollbars.
    test.skip(browserName === 'webkit', 'WebKit reserves no gutter under overlay platform scrollbars')
    browser = await playwright.chromium.launch({ ignoreDefaultArgs: ['--hide-scrollbars'] })
    const page = await (await browser.newContext({ baseURL })).newPage()
    await page.setViewportSize({ width: 1440, height: 2400 })
    const unexpectedRequests = await installControllerFixture(page)
    const now = Math.floor(Date.now() / 1000)
    const gateway = {
      id: 1, name: 'Gateway', mac: '02:00:00:00:10:01', host: '192.0.2.1', role: 'ap', functions: ['ap'],
      management_mode: 'managed', adopted: true, adopted_at: 1, class: null, firmware: 'OpenWrt 24.10.2',
      last_seen: now - 60, poll_state: 'baseline', status: 'online', paused_at: null,
      vitals: { as_of: now - 60, uptime_s: 3600, load1: 0.1, mem_pct: 40, clients: 1 },
    }
    await page.route('**/api/v1/wifi-quality**', (route) => route.fulfill({ status: 404, json: { error: 'not found' } }))
    await page.route('**/api/v1/devices**', async (route) => {
      const path = new URL(route.request().url()).pathname
      if (path === '/api/v1/devices') return route.fulfill({ json: { devices: [gateway] } })
      if (path === '/api/v1/devices/1') {
        return route.fulfill({ json: { ...gateway, capabilities: null, interfaces: [], radios: [], stations: [],
          broadcast_known: true, owned_sections: [], owned_sections_known: true } })
      }
      if (path === '/api/v1/devices/1/series') return route.fulfill({ json: { series: {} } })
      if (path === '/api/v1/devices/1/overhead') return route.fulfill({ status: 404, json: { error: 'this device is not being polled' } })
      if (path === '/api/v1/devices/1/capabilities/lldp') {
        return route.fulfill({ json: { device_id: 1, name: 'Gateway', state: 'not_installed', requested_packages: ['lldpd'], added_packages: [] } })
      }
      return route.fallback()
    })
    await page.goto('/devices')
    await page.addStyleTag({ content: `
      .property-panel-body, #scrollbar-probe { scrollbar-color: auto !important; scrollbar-width: auto !important; }
      .property-panel-body::-webkit-scrollbar, #scrollbar-probe::-webkit-scrollbar { width: 15px; background: #ddd; }
      .property-panel-body::-webkit-scrollbar-thumb, #scrollbar-probe::-webkit-scrollbar-thumb { background: #888; }` })
    // The scrollbars really take room in this browser, so the width check below means something.
    const bar = await page.evaluate(() => {
      const probe = document.body.appendChild(Object.assign(document.createElement('div'), { id: 'scrollbar-probe' }))
      Object.assign(probe.style, { position: 'absolute', width: '100px', height: '20px', overflowY: 'scroll' })
      probe.appendChild(document.createElement('div')).style.height = '200px'
      const width = probe.offsetWidth - probe.clientWidth
      probe.remove()
      return width
    })
    expect(bar).toBeGreaterThanOrEqual(10)
    await page.locator('tr[data-row]', { hasText: 'Gateway' }).click()
    const body = page.locator('.property-panel-body')
    await expect(body).toBeVisible()
    const measure = () => body.evaluate((el) => ({
      scrolls: el.scrollHeight > el.clientHeight,
      content: el.querySelector('.property-panel-content')!.getBoundingClientRect().width,
    }))
    const tall = await measure()
    expect(tall.scrolls, 'the body does not scroll in a tall window').toBe(false)
    await page.setViewportSize({ width: 1440, height: 300 })
    await expect.poll(async () => (await measure()).scrolls).toBe(true)
    expect((await measure()).content).toBe(tall.content)
    expect(unexpectedRequests).toEqual([])
  })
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
    await page.goto('/settings?section=accounts')
    await page.getByRole('button', { name: 'Add an account' }).click()
    const form = page.locator('#account-create-form')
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
          // The form is in the property panel, which sits outside main: that is its container.
          const main = document.querySelector<HTMLElement>('.property-panel')!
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
              main: document.querySelector<HTMLElement>('.property-panel-content')!.scrollWidth - document.querySelector<HTMLElement>('.property-panel-content')!.clientWidth,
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
          // One column: every field is as wide as the role selector.
          expect(Math.abs(field.width - layout.role.width)).toBeLessThanOrEqual(1)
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

      const heading = page.getByRole('heading', { level: 1, name: 'My account' })
      await expect(heading).toBeVisible()
      await expect(heading).toBeFocused()
      await expect(page).toHaveTitle('My account — oonfeeWRT')
      const navigation = page.getByRole('navigation', { name: 'Main navigation' })
      // Accounts is reached from the avatar menu, so no rail destination is current.
      await expect(navigation.locator('[aria-current="page"]')).toHaveCount(0)
      // One page, no tabs: the profile is a property list; owners are offered a link to Settings, Accounts.
      await expect(page.getByRole('tab')).toHaveCount(0)
      await expect(page.locator('#main-content').getByText('Profile', { exact: true })).toBeVisible()
      for (const label of ['Current password', 'New password', 'Repeat new password']) {
        await expectWithinMain(page, page.getByLabel(label, { exact: true }))
      }
      const manage = page.getByRole('link', { name: 'Manage accounts', exact: true })
      if (accountRole === 'owner') {
        await expect(manage).toHaveAttribute('href', '/settings?section=accounts')
        // The page itself asks the controller for nothing about other accounts.
        expect(managementRequests).toEqual([])
      } else {
        await expect(manage).toHaveCount(0)
        expect(managementRequests).toEqual([])
      }

      await chooseTheme(page, 'light')
      await expect(page.locator('html')).toHaveAttribute('data-theme', 'light')
      await expectWithinMain(page, page.getByLabel('Current password', { exact: true }))
      const overflow = await readOverflow(page)
      expect(overflow.document).toBeLessThanOrEqual(1)
      expect(overflow.main).toBeLessThanOrEqual(1)

      if (accountRole === 'owner') {
        await manage.click()
        await expect(page).toHaveURL(/\/settings\?section=accounts$/)
        await expect(page.getByRole('table', { name: 'Controller accounts' })).toBeVisible()
        expect(managementRequests.every((method) => method === 'GET')).toBe(true)
        await page.goBack()
        await expect(page).toHaveURL(/\/accounts$/)
      }
      if (viewport.width <= 720) await page.getByRole('button', { name: 'Open navigation', exact: true }).click()
      await navigation.getByRole('button', { name: 'Settings', exact: true }).click()
      await expect(page.getByRole('heading', { level: 1, name: 'Settings' })).toBeVisible()
      await page.goBack()
      await expect(page).toHaveURL(/\/accounts$/)
      await expect(heading).toBeFocused()
      expect(unexpectedRequests).toEqual([])
    })
  }
}

test('Statistics renders gap-aware stored history in dark and light themes and switches 30 days to hourly', async ({ page }, testInfo) => {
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
  await expect(page.getByLabel('Device', { exact: true })).toHaveValue('1')
  await expect(page.getByLabel('Interface', { exact: true })).toHaveValue('wan')
  await expect(page.getByLabel('Radio', { exact: true })).toHaveValue('radio0')
  // Stored telemetry only: the speed-test plots sit in their own section.
  await expect(page.locator('.statistics-section:not(#speed-test-history) .statistics-chart:not(.statistics-reachability)')).toHaveCount(9)
  await expect(page.getByText('History gaps', { exact: true }).first()).toBeVisible()
  await expect(page.getByRole('button', { name: '6 hours', exact: true })).toHaveAttribute('aria-pressed', 'true')
  // No KPI tiles: the latest reading and its age sit in the chart's own header, in bits per second.
  const download = page.locator('.statistics-chart').filter({ has: page.getByRole('heading', { name: 'Download traffic' }) })
  await expect(download.locator('.statistics-latest strong')).toHaveText(/^\d+(\.\d+)?\u00a0(kbps|Mbps)$/)
  await expect(download.locator('.statistics-latest time')).toHaveText(/ago$|^now$/)
  await download.getByRole('button', { name: 'What is this? Download traffic' }).click()
  await expect(page.getByRole('dialog', { name: 'Download traffic' })).toContainText(/\d+ of \d+ completed intervals have stored samples in this range\. 1 interval is unobserved/)
  await page.keyboard.press('Escape')
  // Rates and loss start at zero; this latency sits near 18 ms, so its axis starts above zero and says so.
  await expect(page.getByRole('img', { name: /^ICMP loss:/ })).not.toHaveAttribute('aria-label', /not zero/)
  await expect(page.getByRole('img', { name: /^ICMP latency:/ })).toHaveAttribute('aria-label', /The axis starts at \d+(\.\d)?\u00a0ms, not zero\./)
  await page.locator('.statistics-chart').filter({ has: page.getByRole('heading', { name: 'ICMP latency' }) })
    .screenshot({ path: testInfo.outputPath('latency-axis-break.png') })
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
  await page.getByRole('button', { name: 'What is this? Download traffic' }).click()
  await expect(page.getByRole('dialog', { name: 'Download traffic' })).toContainText('Hourly averages')
  await page.keyboard.press('Escape')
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
  await expect(page.getByText('Blank intervals are missing observations, not zero traffic or downtime.')).toBeVisible()
  for (const [trigger, dialog] of [['What is this? Download traffic', 'Download traffic'], ['Why? About these charts', 'About these charts']]) {
    await page.getByRole('button', { name: trigger }).click()
    const panel = page.getByRole('dialog', { name: dialog })
    await expect(panel).toBeVisible()
    const box = (await panel.boundingBox())!
    expect(box.x).toBeGreaterThanOrEqual(0)
    expect(box.x + box.width).toBeLessThanOrEqual(320)
    await page.keyboard.press('Escape')
    await expect(panel).toBeHidden()
  }
  await expectWithinMain(page, page.getByRole('group', { name: 'Statistics time range' }))
  await expectWithinMain(page, page.getByLabel('Device', { exact: true }))
  for (const chart of await page.locator('.statistics-chart').all()) await expectWithinMain(page, chart)
  for (const canvas of await page.locator('.statistics-chart canvas').all()) await expectWithinMain(page, canvas)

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
          if (this.textAlign === 'right' && this.canvas.closest('.statistics-chart')) {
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
        const canvases = page.locator('.statistics-chart canvas')
        await expect.poll(() => canvases.evaluateAll((elements) => elements.filter((element) => (element as HTMLCanvasElement).dataset.axisLabelMinLeft != null).length)).toBeGreaterThan(0)
        const leftEdges = await canvases.evaluateAll((elements) => elements.map((element) => Number((element as HTMLCanvasElement).dataset.axisLabelMinLeft)))
        for (const left of leftEdges) expect(left).toBeGreaterThanOrEqual(0)
        const overflow = await readOverflow(page)
        expect(overflow.document).toBeLessThanOrEqual(1)
        expect(overflow.main).toBeLessThanOrEqual(1)
        await page.locator('.statistics-chart').first().screenshot({ path: testInfo.outputPath(`axis-gutter-${theme}.png`) })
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

      // The rail's button: the Devices table also has a "Clients" column header button.
      await page.getByRole('navigation', { name: 'Main navigation' }).getByRole('button', { name: 'Clients', exact: true }).click()
      await expect(page.getByRole('heading', { level: 1, name: 'Clients' })).toHaveCount(1)
      await expect(page.getByRole('group', { name: 'Filters' })).toBeVisible()
      overflow = await readOverflow(page)
      expect(overflow.document).toBeLessThanOrEqual(1)
      expect(overflow.main).toBeLessThanOrEqual(1)

      await page.getByRole('button', { name: 'Insights', exact: true }).click()
      await page.getByRole('tab', { name: 'Logs', exact: true }).click()
      await expect(page.getByRole('heading', { level: 1, name: 'Insights' })).toHaveCount(1)
      const eventView = page.getByRole('tablist', { name: 'Event views' })
      await expect(eventView).toBeVisible()
      await expect(eventView.getByRole('tab', { name: 'General' })).toHaveAttribute('aria-selected', 'true')
      overflow = await readOverflow(page)
      expect(overflow.document).toBeLessThanOrEqual(1)
      expect(overflow.main).toBeLessThanOrEqual(1)

      for (const route of [
        { name: 'Dashboard', control: 'Internet', heading: 'Recent warnings need review.' },
        { name: 'Insights', control: '24 h' },
        { name: 'Topology', control: 'Current' },
        { name: 'Radios', control: 'Refresh' },
        { name: 'Policy', control: 'Zone matrix' },
        { name: 'Settings', control: 'Router changes' },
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
      await expect(page.getByRole('heading', { level: 1, name: 'My account', exact: true })).toHaveCount(1)
      await expect(page.locator('#main-content').getByText('Profile', { exact: true }).first()).toBeVisible()
      await page.getByRole('button', { name: 'Devices', exact: true }).click()
      await page.locator('#main-content').getByRole('button', { name: 'Adopt a device' }).click()
      // Adoption is a sheet over Devices: the page stays Devices, the sheet is the dialog.
      await expect(page.getByRole('heading', { level: 1, name: 'Devices', exact: true })).toHaveCount(1)
      await expect(page.getByRole('dialog', { name: 'Adopt a device' }).getByRole('button', { name: 'Inspect capabilities', exact: true })).toBeVisible()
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
  await expectWithinMain(page, page.getByRole('tablist', { name: 'Event views' }))
  await expectWithinMain(page, page.locator('.logs-page .dg-footer').getByRole('button', { name: 'Next' }))

  await page.goto('/settings?section=accounts')
  await expect(page.getByRole('heading', { level: 1, name: 'Accounts' })).toBeVisible()
  await page.getByRole('button', { name: 'Add an account' }).click()
  for (const field of ['Username', 'Password', 'Repeat password']) {
    await expectWithin(page, page.locator('.property-panel'), page.getByLabel(field, { exact: true }).first())
  }
  await expectWithinMain(page, page.getByRole('combobox', { name: /^Role/ }))

  await page.goto('/radios')
  await expect(page.getByRole('heading', { level: 1, name: 'Radios' })).toBeVisible()
  expect(await page.locator('.radio-band').first().evaluate((element) =>
    getComputedStyle(element).gridTemplateColumns.split(/\s+/).length)).toBe(1)
  await expectWithinMain(page, page.getByRole('combobox', { name: /^Access point/ }))
  await expectWithinMain(page, page.getByRole('combobox', { name: /^Band/ }))
  await expectWithinMain(page, page.getByLabel('Channel plan legend'))
  await expectWithinMain(page, page.getByRole('table', { name: 'Per-radio observability' }))

  await page.goto('/topology')
  await expect(page.getByRole('heading', { level: 1, name: 'Topology' })).toBeVisible()
  // Below 720 px the indented list is the default view; the map is one button away.
  await expectWithinMain(page, page.getByRole('button', { name: 'View as map' }))
  await expectWithinMain(page, page.getByText('Access point', { exact: true }).first())
  await page.getByRole('button', { name: 'View as map' }).click()
  await expectWithinMain(page, page.getByRole('treeitem', { name: /^Gateway/ }))
  await expectWithinMain(page, page.getByRole('group', { name: 'Link evidence' }))

  await page.goto('/policy')
  const policyTabs = page.getByRole('tablist', { name: 'Policy views' })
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
  // The sheet slides in from 24 px to the right; measure where it comes to rest.
  await setDialog.evaluate((node) => Promise.all(node.getAnimations({ subtree: true }).map((animation) => animation.finished)))
  const setDialogBox = await setDialog.boundingBox()
  expect(setDialogBox?.x ?? -1).toBeGreaterThanOrEqual(0)
  expect((setDialogBox?.x ?? 0) + (setDialogBox?.width ?? 391)).toBeLessThanOrEqual(390)
  await setDialog.getByRole('button', { name: 'Cancel' }).click()
  await page.getByRole('checkbox', { name: /^Route\b/ }).check()
  expect(await page.locator('.policy-route-fields').evaluate((element) =>
    getComputedStyle(element).gridTemplateColumns.split(/\s+/).length)).toBe(1)

  await page.goto('/clients')
  await expect(page.getByRole('heading', { level: 1, name: 'Clients' })).toBeVisible()
  await expectWithinMain(page, page.locator('.dg-footer').getByRole('button', { name: 'Next' }))

  const overflow = await readOverflow(page)
  expect(overflow.document).toBeLessThanOrEqual(1)
  expect(overflow.main).toBeLessThanOrEqual(1)
  expect(unexpectedRequests).toEqual([])
})

test('320px narrow dashboard, Logs pager, and Channel Plan do not clip', { tag: '@webkit' }, async ({ page }) => {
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
  const logsPager = page.locator('.logs-page .dg-footer')
  await expect(logsPager).toBeVisible()
  await expectWithinMain(page, logsPager.getByRole('button', { name: 'Previous' }))
  await expectWithinMain(page, logsPager.getByRole('button', { name: 'Next' }))

  await page.goto('/radios')
  const channel = page.locator('.radio-channel[data-state="in-use"]')
  await expect(channel).toBeVisible()
  await expectWithinMain(page, channel)
  const caveat = page.locator('.radios-caveat', { hasText: 'DFS state is not reported' })
  await expectWithinMain(page, caveat)
  const why = caveat.getByRole('button', { name: 'Why? About channel states' })
  await why.click()
  const whyPanel = page.getByRole('dialog', { name: 'Channel states' })
  await expect(whyPanel).toBeVisible()
  await expectWithinMain(page, whyPanel)
  const expandedOverflow = await readOverflow(page)
  expect(expandedOverflow.document).toBeLessThanOrEqual(1)
  expect(expandedOverflow.main).toBeLessThanOrEqual(1)
  await page.keyboard.press('Escape')
  await expect(whyPanel).toBeHidden()
  expect(await page.locator('.radio-band').first().evaluate((element) =>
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
    expect(await contrastRatio(page.getByRole('tab', { name: 'General' }))).toBeGreaterThanOrEqual(4.5)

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
      // /adopt is Devices with the adoption sheet open.
      await expect(page.getByRole('heading', { level: 1, name: 'Devices' })).toBeVisible()
      const sheet = page.getByRole('dialog', { name: 'Adopt a device' })
      await expect(sheet).toBeVisible()
      await chooseTheme(page, theme)
      await expect(sheet).toBeVisible()
      for (const label of ['Address', 'Name (optional)', 'Management port (optional)', 'Device username', 'Device password (for ubus)']) {
        await expectWithin(page, sheet, page.getByLabel(label, { exact: true }))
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
      await expectWithin(page, sheet, access)
      await summary.focus()
      await page.keyboard.press('Enter')
      await expect(details).toHaveAttribute('open', '')
      await expect(details.getByText('/usr/share/rpcd/acl.d/oonfeewrt.json')).toBeVisible()
      await expect(details.getByText(/Rollback asks for the device administrator login again/)).toBeVisible()
      await expectWithin(page, sheet, details)
      await expect(consent).not.toBeChecked()
      await expect(adopt).toBeDisabled()
      await summary.focus()
      await page.keyboard.press('Enter')
      await expect(details).not.toHaveAttribute('open')
      await expect(consent).not.toBeChecked()
      await expect(adopt).toBeDisabled()
      // The summary, the control and Adopt are one screenful apart at most: the consent is beside the control it governs.
      await consent.scrollIntoViewIfNeeded()
      const [consentBox, adoptBox] = await Promise.all([consent.boundingBox(), adopt.boundingBox()])
      expect(Math.abs(adoptBox!.y - consentBox!.y)).toBeLessThan(viewport.height)
      const overflow = await readOverflow(page)
      expect(overflow.document).toBeLessThanOrEqual(1)
      expect(overflow.main).toBeLessThanOrEqual(1)
      const sheetOverflow = await sheet.evaluate((element) => {
        const body = element.querySelector<HTMLElement>('.sheet-body')!
        return { sheet: element.scrollWidth - element.clientWidth, body: body.scrollWidth - body.clientWidth }
      })
      expect(sheetOverflow.sheet).toBeLessThanOrEqual(1)
      expect(sheetOverflow.body).toBeLessThanOrEqual(1)
      expect(unexpectedRequests).toEqual([])
    })
  }
}

test('a running adoption holds the sheet: Back and the top bar cannot leave it, and the result arrives with the focus on the title', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 })
  const unexpectedRequests = await installControllerFixture(page)
  // The adoption request is answered here, and only when the test says so. Nothing reaches a router.
  let answer!: () => void
  const answered = new Promise<void>((resolve) => { answer = resolve })
  let arrive!: () => void
  const arrived = new Promise<void>((resolve) => { arrive = resolve })
  await page.route('**/api/v1/devices/adopt', async (route) => {
    arrive()
    await answered
    await route.fulfill({ json: {
      device_id: 9, mac: '02:00:00:00:00:09', name: 'Held fixture router', model: 'Fixture model', class: 'router',
      firmware: 'OpenWrt 24.10.2', functions: ['ap'], management_mode: 'managed',
      features: [], unobservable: [], quirks: [], notes: [], warnings: ['fixture.warning reported after adoption'],
    } })
  })
  await page.goto('/devices')
  await page.locator('#main-content').getByRole('button', { name: 'Adopt a device' }).click()
  await expect(page).toHaveURL(/\/adopt$/)
  const sheet = page.getByRole('dialog', { name: 'Adopt a device' })
  await sheet.getByLabel('Address', { exact: true }).fill('192.0.2.9')
  await sheet.getByLabel('Device password (for ubus)', { exact: true }).fill('fixture-password')
  await sheet.getByRole('checkbox', { name: /^Install the oonfeeWRT controller access payload/ }).check()
  await sheet.getByRole('button', { name: 'Adopt', exact: true }).click()
  await arrived
  await expect(sheet.getByRole('button', { name: 'Probing and adopting…' })).toBeDisabled()

  // Back mid-request: the sheet stays and the address goes back to it.
  await page.goBack()
  await expect(page).toHaveURL(/\/adopt$/)
  await expect(sheet).toBeVisible()
  // The top bar (search, account menu) and the rail are out of reach, and so is the search shortcut.
  await expect(page.locator('.app-topbar')).toHaveAttribute('inert', '')
  await expect(page.locator('#app-navigation')).toHaveAttribute('inert', '')
  await page.keyboard.press('ControlOrMeta+K')
  await expect(page.locator('dialog.command-palette')).toBeHidden()
  await expect(sheet).toBeVisible()

  answer()
  await expect(sheet.locator('.adopt-result-line')).toContainText('Held fixture router is now managed.')
  await expect(sheet.getByText('fixture.warning reported after adoption')).toBeVisible()
  await expect(sheet.getByRole('heading', { level: 2, name: 'Adopt a device' })).toBeFocused()
  await expect(page.locator('.app-topbar')).not.toHaveAttribute('inert')
  await expect(page.locator('#app-navigation')).not.toHaveAttribute('inert')

  // The sheet's own history entry still closes it: Done goes back to the list.
  await sheet.getByRole('button', { name: 'Done' }).click()
  await expect(sheet).toHaveCount(0)
  await expect(page).toHaveURL(/\/devices$/)
  expect(unexpectedRequests).toEqual([])
})

// The four Policy editors are sheets that cannot close while they save. Their result (here a refusal) shows only in
// the sheet, so Back, the top bar (breadcrumb, search, account menu), the rail and the search shortcut must not
// take the page away until the controller answers.
const policyEditors: Array<{ name: string, url: RegExp, request: string, open: (page: Page) => Promise<void>, fill: (sheet: Locator) => Promise<void>, save: string }> = [
  {
    name: 'Traffic from lan', url: /\/policy$/, request: '**/api/v1/site/zones/*', save: 'Save source policy',
    open: async (page) => { await page.locator('button.policy-cell').first().click() },
    fill: async () => {},
  },
  {
    name: 'Create policy rule', url: /\/policy\?tab=master$/, request: '**/api/v1/site/policies', save: 'Save desired rule',
    open: async (page) => {
      await page.getByRole('tab', { name: 'Master table' }).click()
      await page.getByRole('button', { name: 'Create rule' }).first().click()
    },
    fill: async (sheet) => { await sheet.getByLabel('Name', { exact: true }).fill('Held rule') },
  },
  {
    name: 'Create named client set', url: /\/policy\?tab=objects$/, request: '**/api/v1/site/policy-sets', save: 'Save named set',
    open: async (page) => {
      await page.getByRole('tab', { name: 'Objects' }).click()
      await page.getByRole('button', { name: 'Create named set' }).click()
    },
    fill: async (sheet) => {
      await sheet.getByLabel('Set name').fill('Held set')
      await sheet.getByRole('checkbox', { name: /Fixture phone/ }).check()
    },
  },
  {
    name: 'Client policy', url: /\/policy\?tab=objects$/, request: '**/api/v1/clients/*/policy', save: 'Save client policy',
    open: async (page) => {
      await page.getByRole('tab', { name: 'Objects' }).click()
      await page.getByRole('combobox', { name: /^Client\b/ }).selectOption({ index: 0 })
      await page.getByRole('button', { name: 'Edit selected client' }).click()
    },
    // Save is enabled only once something changed: the form sends the fields that were edited, not all three.
    fill: async (sheet) => { await sheet.getByLabel('Client group (blank clears)').fill('fixture-group') },
  },
]

for (const editor of policyEditors) {
  test(`a saving Policy editor (${editor.name}) holds the page: Back and the top bar cannot leave it, and the answer lands in the sheet`, async ({ page }) => {
    await page.setViewportSize({ width: 1280, height: 800 })
    const unexpectedRequests = await installControllerFixture(page)
    let answer!: () => void
    const answered = new Promise<void>((resolve) => { answer = resolve })
    let arrive!: () => void
    const arrived = new Promise<void>((resolve) => { arrive = resolve })
    await page.route(editor.request, async (route) => {
      arrive()
      await answered
      await route.fulfill({ status: 422, json: { error: 'fixture refusal after the hold' } })
    })
    // Reach Policy from the Dashboard, so Back has somewhere to go.
    await page.goto('/')
    await page.getByRole('navigation', { name: 'Main navigation' }).getByRole('button', { name: 'Policy' }).click()
    await expect(page.getByRole('tablist', { name: 'Policy views' })).toBeVisible()
    await editor.open(page)
    const sheet = page.getByRole('dialog', { name: new RegExp(`^${editor.name}`) })
    await expect(sheet).toBeVisible()
    await editor.fill(sheet)
    await sheet.getByRole('button', { name: editor.save }).click()
    await arrived
    await expect(sheet.getByRole('button', { name: 'Saving…' })).toBeDisabled()

    await page.goBack()
    await expect(page).toHaveURL(editor.url)
    await expect(sheet).toBeVisible()
    await expect(page.locator('.app-topbar')).toHaveAttribute('inert', '')
    await expect(page.locator('#app-navigation')).toHaveAttribute('inert', '')
    await page.keyboard.press('ControlOrMeta+K')
    await expect(page.locator('dialog.command-palette')).toBeHidden()
    await expect(sheet).toBeVisible()

    answer()
    await expect(sheet.getByRole('alert')).toContainText('fixture refusal after the hold')
    await expect(page.locator('.app-topbar')).not.toHaveAttribute('inert')
    await expect(page.locator('#app-navigation')).not.toHaveAttribute('inert')
    expect(unexpectedRequests).toEqual([])
  })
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

// navigator.userAgentData.platform takes precedence over navigator.platform. The hint is read as the trigger's description and as what is drawn (its width and ink).
const shortcutCases = [
  { name: 'Apple', uaPlatform: 'macOS', platform: 'MacIntel', hint: '⌘K', keys: 'Meta+K' },
  { name: 'non-Apple', uaPlatform: 'Windows', platform: 'Win32', hint: 'Ctrl K', keys: 'Control+K' },
  { name: 'userAgentData Apple over a non-Apple navigator.platform', uaPlatform: 'macOS', platform: 'Linux x86_64', hint: '⌘K', keys: 'Meta+K' },
  { name: 'userAgentData non-Apple over an Apple navigator.platform', uaPlatform: 'Linux', platform: 'MacIntel', hint: 'Ctrl K', keys: 'Control+K' },
]
for (const platformCase of shortcutCases) {
  test(`command palette trigger shows the ${platformCase.name} shortcut`, async ({ page }) => {
    await page.addInitScript(({ uaPlatform, platform }) => {
      Object.defineProperty(navigator, 'userAgentData', { configurable: true, value: { platform: uaPlatform, mobile: false, brands: [] } })
      Object.defineProperty(navigator, 'platform', { configurable: true, get: () => platform })
    }, { uaPlatform: platformCase.uaPlatform, platform: platformCase.platform })
    await page.setViewportSize({ width: 1280, height: 800 })
    const unexpectedRequests = await installControllerFixture(page)
    await page.goto('/')
    const trigger = page.getByRole('button', { name: 'Search devices, clients and screens', exact: true })
    const hint = trigger.locator('.app-palette-control-hint')
    await expect(hint).toBeVisible()
    await expect(trigger).toHaveAccessibleDescription(platformCase.hint)
    await expect(trigger).toHaveAttribute('aria-keyshortcuts', platformCase.keys)
    // Displayed, not just described: the hint's box is as wide as that text set in the hint's own style, and ink is painted in it.
    const [box, expectedWidth] = await Promise.all([
      hint.boundingBox(),
      hint.evaluate((element, text) => {
        const probe = document.createElement('kbd')
        probe.className = element.className
        probe.textContent = text
        probe.style.cssText = 'position:absolute;visibility:hidden;left:0;top:0'
        element.parentElement!.append(probe)
        const width = probe.getBoundingClientRect().width
        probe.remove()
        return width
      }, platformCase.hint),
    ])
    expect(Math.abs(box!.width - expectedWidth), `hint box ${box!.width}px, "${platformCase.hint}" sets ${expectedWidth}px`).toBeLessThanOrEqual(1.5)
    await page.mouse.move(1, 799)
    const shot = await rasterAt(page, { x: Math.floor(box!.x), y: Math.floor(box!.y), width: Math.ceil(box!.width) + 1, height: Math.ceil(box!.height) + 1 })
    const background = [0, 1, 2].map((c) => shot.data[c])
    let ink = 0
    for (let y = 0; y < shot.height; y++) for (let x = 0; x < shot.width; x++) if (isInk(shot, x, y, background)) ink++
    expect(ink).toBeGreaterThan(8)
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

  await page.keyboard.press('ControlOrMeta+k')
  await expect(field).toBeFocused()
  // Fourteen screens (the eight destinations, the four Insights tabs, Adopt and
  // Accounts). The Settings sections and controls are their own group, found by typing.
  await expect(page.getByRole('option')).toHaveCount(14)
  await field.fill('fixture')
  await expect(page.getByRole('option', { name: /Fixture phone/ })).toHaveAttribute('aria-selected', 'true')
  await page.keyboard.press('Enter')
  await expect(page).toHaveURL(/\/clients\?/)
  expect(new URL(page.url()).searchParams.get('open')).toBe(clientPage.clients[0].mac)
  const panel = page.locator('.property-panel')
  await expect(panel.getByRole('heading', { name: 'Fixture phone' })).toBeVisible()
  const focusInPanel = () => page.evaluate(() => Boolean(document.activeElement?.closest('.property-panel')))
  await expect.poll(focusInPanel).toBe(true)
  // The shell focuses a new screen's heading on a timer; the opened panel keeps the focus.
  await page.waitForTimeout(250)
  expect(await focusInPanel()).toBe(true)

  // Escape closes the palette alone, not the panel behind it, and focus returns.
  await page.keyboard.press('ControlOrMeta+k')
  await expect(palette).toHaveAttribute('open', '')
  await page.keyboard.press('Escape')
  await expect(palette).not.toHaveAttribute('open')
  await expect(panel).toBeVisible()
  expect(await focusInPanel()).toBe(true)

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
    const trigger = page.getByRole('button', { name: 'Search devices, clients and screens', exact: true })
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
    const panel = page.locator('.property-panel')
    await expect(panel.getByRole('heading', { name: 'Fixture phone' })).toBeVisible()
    await expect.poll(() => page.evaluate(() => Boolean(document.activeElement?.closest('.property-panel')))).toBe(true)
    expect((await readOverflow(page)).document).toBeLessThanOrEqual(1)
    expect(unexpectedRequests).toEqual([])
  })
})

/** The shared table (design direction 4.2), proved on Clients with a set large enough to window. */
async function routeManyClients(page: Page, count: number) {
  const clients = Array.from({ length: count }, (_, index) => ({
    ...clientPage.clients[0],
    mac: `02:00:00:00:${(index >> 8).toString(16).padStart(2, '0')}:${(index & 255).toString(16).padStart(2, '0')}`,
    name: `Client ${index}`,
  }))
  await page.route('**/api/v1/clients?*', (route) => route.fulfill({ json: {
    ...clientPage, clients, total: count,
    facets: { ...clientPage.facets, scope: [{ value: 'local', count }, { value: 'upstream', count: 3 }] },
  } }))
}

test.describe('shared table', () => {
  test('header never wraps, stays in place, and rows are windowed at exactly 36 px', async ({ page }) => {
    await page.setViewportSize({ width: 1440, height: 900 })
    await installControllerFixture(page)
    await routeManyClients(page, 400)
    await page.goto('/clients')
    const table = page.getByRole('table', { name: 'Client devices' })
    await expect(table.locator('tr[data-row]').first()).toBeVisible()

    const head = await table.locator('thead th').evaluateAll((cells) => cells.map((cell) => {
      const label = cell.querySelector('.dg-th-label')!.getBoundingClientRect()
      const box = cell.getBoundingClientRect()
      return { height: box.height, room: box.width - label.width, labelHeight: label.height }
    }))
    expect(head.length).toBeGreaterThan(5)
    for (const cell of head) {
      expect(cell.height).toBe(32)
      expect(cell.labelHeight).toBeLessThanOrEqual(16)
      expect(cell.room).toBeGreaterThanOrEqual(24)
    }

    const drawn = await table.locator('tr[data-row]').count()
    expect(drawn).toBeLessThan(400)
    expect(await table.locator('tr[data-row]').evaluateAll((rows) => [...new Set(rows.map((row) => row.getBoundingClientRect().height))])).toEqual([36])

    // Far down the set, the row the arithmetic expects is the row under the header.
    const scroller = page.locator('.dg-scroll')
    await scroller.evaluate((element) => { element.scrollTop = 250 * 36 })
    await expect(table.locator('tr[data-index="250"]')).toBeVisible()
    const placed = await scroller.evaluate((element) => {
      const top = element.getBoundingClientRect().top
      return {
        header: element.querySelector('thead th')!.getBoundingClientRect().top - top,
        row: element.querySelector('tr[data-index="250"]')!.getBoundingClientRect().top - top,
      }
    })
    expect(Math.abs(placed.header)).toBeLessThanOrEqual(0.5)
    expect(Math.abs(placed.row - 32)).toBeLessThanOrEqual(0.5)
    expect(await table.getAttribute('aria-rowcount')).toBe('401')
    expect(await table.locator('tr[data-index="250"]').getAttribute('aria-rowindex')).toBe('252')
  })

  test('is one tab stop with a row cursor, and a wide table scrolls under its pinned first column', async ({ page }) => {
    await page.setViewportSize({ width: 1080, height: 800 })
    await installControllerFixture(page)
    await routeManyClients(page, 400)
    await page.goto('/clients')
    const table = page.getByRole('table', { name: 'Client devices' })
    await expect(table.locator('tr[data-row]').first()).toBeVisible()

    expect(await table.evaluate((element) => [...element.querySelectorAll<HTMLElement>('tr, th *, td *')]
      .filter((item) => item.tabIndex === 0).length)).toBe(1)
    await page.getByRole('button', { name: 'Columns' }).focus()
    await page.keyboard.press('Tab')
    await expect(table.locator('tr[data-index="0"]')).toBeFocused()
    await page.keyboard.press('ArrowDown')
    await expect(table.locator('tr[data-index="1"]')).toBeFocused()
    await page.keyboard.press('End')
    await expect(table.locator('tr[data-index="399"]')).toBeFocused()
    await expect(table.locator('tr[data-index="399"]')).toBeInViewport()
    // The ring is drawn inside the focused row in the accent colour, whatever draws it: sample a band just inside the
    // top and left edges (allowing a 1 px inset and fractional placement), poll until scrolling and paint have settled,
    // and keep a band just outside the row as the negative control.
    const accent = rgbOf(await resolveColour(page, 'var(--accent)'))
    const ring = async () => {
      const box = (await table.locator('tr[data-index="399"]').boundingBox())!
      const top = await rasterAt(page, { x: Math.round(box.x + box.width / 2) - 20, y: Math.round(box.y) - 4, width: 40, height: 10 })
      const left = await rasterAt(page, { x: Math.round(box.x) - 4, y: Math.round(box.y + box.height / 2) - 10, width: 10, height: 20 })
      // Share of the strip's length (columns for the top edge, rows for the left edge) that has accent in the given depth range.
      const topShare = (from: number, to: number) => {
        let covered = 0
        for (let x = 0; x < top.width; x++) if (Array.from({ length: to - from + 1 }, (_, i) => from + i).some((y) => isColour(top, x, y, accent))) covered++
        return covered / top.width
      }
      const leftShare = (from: number, to: number) => {
        let covered = 0
        for (let y = 0; y < left.height; y++) if (Array.from({ length: to - from + 1 }, (_, i) => from + i).some((x) => isColour(left, x, y, accent))) covered++
        return covered / left.height
      }
      return {
        insideTop: topShare(5, 8) >= 0.8,
        insideLeft: leftShare(5, 8) >= 0.8,
        outsideTop: topShare(0, 2) > 0,
        outsideLeft: leftShare(0, 2) > 0,
      }
    }
    await expect.poll(ring).toEqual({ insideTop: true, insideLeft: true, outsideTop: false, outsideLeft: false })
    await page.keyboard.press('Home')
    await expect(table.locator('tr[data-index="0"]')).toBeFocused()
    await page.keyboard.press('Tab')
    expect(await page.evaluate(() => document.activeElement?.closest('table'))).toBeNull()

    // Narrow the page (still a table, not list rows): the table is wider than its box and scrolls inside itself.
    await page.setViewportSize({ width: 760, height: 800 })
    const scroller = page.locator('.dg-scroll')
    expect(await scroller.evaluate((element) => element.scrollWidth - element.clientWidth)).toBeGreaterThan(40)
    await scroller.evaluate((element) => { element.scrollLeft = 120 })
    const pinned = await scroller.evaluate((element) => {
      const left = element.getBoundingClientRect().left
      return [...element.querySelectorAll('[data-pinned]')].slice(0, 3).map((cell) => cell.getBoundingClientRect().left - left)
    })
    for (const offset of pinned) expect(Math.abs(offset)).toBeLessThanOrEqual(0.5)
    const overflow = await readOverflow(page)
    expect(overflow.document).toBeLessThanOrEqual(1)
    expect(overflow.main).toBeLessThanOrEqual(1)
  })

  test('keeps applied filters in the URL through reload and history', async ({ page }) => {
    await page.setViewportSize({ width: 1440, height: 900 })
    await installControllerFixture(page)
    await routeManyClients(page, 12)
    await page.goto('/clients')
    await expect(page.getByText('Network: local')).toBeVisible()
    await page.getByRole('button', { name: 'Add filter' }).click()
    const panel = page.getByRole('dialog', { name: 'Filters' })
    await panel.getByRole('button', { name: /^upstream/ }).click()
    await expect(page).toHaveURL(/\/clients\?scope=upstream$/)
    await page.keyboard.press('Escape')
    await expect(panel).toHaveCount(0)
    await expect(page.getByRole('button', { name: 'Add filter' })).toBeFocused()

    await page.reload()
    await expect(page.getByText('Network: upstream')).toBeVisible()
    await page.getByRole('button', { name: 'Devices', exact: true }).click()
    await expect(page).toHaveURL(/\/devices$/)
    await page.goBack()
    await expect(page).toHaveURL(/\/clients\?scope=upstream$/)
    await expect(page.getByText('Network: upstream')).toBeVisible()

    await page.getByRole('button', { name: 'Clear', exact: true }).click()
    await expect(page).toHaveURL(/\/clients\?scope=&presence=$/)
    await expect(page.getByText(/^(Network|Presence):/)).toHaveCount(0)
  })

  test('390x844: list rows of 56 px, one Filter chip opening a sheet, no sideways scroll', async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 })
    await installControllerFixture(page)
    await routeManyClients(page, 40)
    await page.goto('/clients')
    const table = page.getByRole('table', { name: 'Client devices' })
    await expect(table.getByRole('row').nth(1)).toBeVisible()
    expect(await table.locator('tr[data-row]').evaluateAll((rows) => [...new Set(rows.map((row) => row.getBoundingClientRect().height))])).toEqual([56])
    expect(await page.locator('.dg-scroll').evaluate((element) => element.scrollWidth - element.clientWidth)).toBeLessThanOrEqual(1)
    await expect(page.getByRole('button', { name: 'Columns' })).toHaveCount(0)
    // Line one is the face and the state word; line two the two chosen facts. Where the text is drawn, not which cell holds it.
    const first = table.locator('tr[data-row]').first()
    await expect(first).toContainText('Client 0')
    const drawn = await first.evaluate((tr) => {
      const box = tr.getBoundingClientRect()
      const found: { text: string; left: number; right: number; line: 1 | 2 }[] = []
      const walker = document.createTreeWalker(tr, NodeFilter.SHOW_TEXT)
      for (let node = walker.nextNode(); node; node = walker.nextNode()) {
        const text = (node.textContent ?? '').trim()
        if (!text || !node.parentElement?.checkVisibility({ visibilityProperty: true })) continue
        const range = document.createRange()
        range.selectNodeContents(node)
        const rect = range.getBoundingClientRect()
        if (rect.width <= 1 || rect.height <= 1) continue
        found.push({ text, left: rect.left, right: rect.right, line: rect.top + rect.height / 2 < box.top + box.height / 2 ? 1 : 2 })
      }
      return found
    })
    // Read as drawn, left to right, with no overlap on either line.
    const read = (line: 1 | 2) => drawn.filter((item) => item.line === line).sort((a, b) => a.left - b.left)
    for (const line of [1, 2] as const) {
      const items = read(line)
      items.slice(1).forEach((item, i) => expect(item.left, JSON.stringify(drawn)).toBeGreaterThanOrEqual(items[i].right - 0.5))
    }
    expect(read(1).map((item) => item.text).join(' '), JSON.stringify(drawn)).toBe('Client 0 online')
    expect(read(2).map((item) => item.text).join(' '), JSON.stringify(drawn)).toMatch(/^192\.168\.1\.20\s+\D?55\s*dBm$/)

    // The visible "Filter (2)" leads the name, then the noun (label in name).
    await page.getByRole('button', { name: /^Filter \(2\) / }).click()
    const sheet = page.getByRole('dialog', { name: 'Filters' })
    const box = (await sheet.boundingBox())!
    expect(box.x).toBe(0)
    expect(Math.round(box.width)).toBe(390)
    expect(Math.round(box.y + box.height)).toBe(844)
    await sheet.getByRole('button', { name: /^upstream/ }).click()
    await expect(page).toHaveURL(/scope=upstream/)
    await sheet.getByRole('button', { name: 'Done' }).click()
    await expect(sheet).toHaveCount(0)
    const overflow = await readOverflow(page)
    expect(overflow.document).toBeLessThanOrEqual(1)
    expect(overflow.main).toBeLessThanOrEqual(1)
  })

  test('the Columns and filter panels take focus when opened by keyboard, close on Escape, and hand focus back', async ({ page }) => {
    await page.setViewportSize({ width: 1440, height: 900 })
    await installControllerFixture(page)
    await routeManyClients(page, 12)
    await page.goto('/clients')
    await expect(page.getByText('Network: local')).toBeVisible()

    const columns = page.getByRole('button', { name: 'Columns' })
    await columns.focus()
    await page.keyboard.press('Enter')
    const picker = page.getByRole('dialog', { name: 'Columns' })
    await expect(picker).toBeVisible()
    expect(await picker.evaluate((element) => element.contains(document.activeElement))).toBe(true)
    await page.keyboard.press('Escape')
    await expect(picker).toHaveCount(0)
    await expect(columns).toBeFocused()

    await page.getByRole('button', { name: 'Add filter' }).focus()
    await page.keyboard.press('Enter')
    const panel = page.getByRole('dialog', { name: 'Filters' })
    await expect(panel).toBeVisible()
    expect(await panel.evaluate((element) => element.contains(document.activeElement))).toBe(true)
    await page.keyboard.press('Escape')
    await expect(panel).toHaveCount(0)
    await expect(page.getByRole('button', { name: 'Add filter' })).toBeFocused()

    // Removing a chip unmounts the pressed button; focus must not fall to the document.
    await page.getByRole('button', { name: 'Remove filter Network: local' }).focus()
    await page.keyboard.press('Enter')
    await expect(page.getByText('Network: local')).toHaveCount(0)
    await expect(page.getByRole('button', { name: 'Add filter' })).toBeFocused()
  })

  test('Clear filters in the empty filtered state hands focus to Add filter', async ({ page }) => {
    await page.setViewportSize({ width: 1440, height: 900 })
    await installControllerFixture(page)
    await routeManyClients(page, 12)
    // Nothing is on the upstream network: choosing it leaves the filtered-empty state with its Clear filters button.
    await page.route('**/api/v1/clients?*', (route) => route.request().url().includes('scope=upstream')
      ? route.fulfill({ json: { ...clientPage, clients: [], total: 0 } })
      : route.fallback())
    await page.goto('/clients?scope=upstream')
    await expect(page.getByText('No clients match these filters.')).toBeVisible()
    await page.getByRole('button', { name: 'Clear filters' }).focus()
    await page.keyboard.press('Enter')
    await expect(page.getByText('No clients match these filters.')).toHaveCount(0)
    await expect(page.getByRole('button', { name: 'Clear filters' })).toHaveCount(0)
    await expect(page.getByRole('button', { name: 'Add filter' })).toBeFocused()
  })

  test('Logs filters are chips whose choice lives in the URL and is sent to the server', async ({ page }) => {
    await page.setViewportSize({ width: 1440, height: 900 })
    await installControllerFixture(page)
    const requested: URL[] = []
    await page.route('**/api/v1/events?*', (route) => {
      requested.push(new URL(route.request().url()))
      return route.fulfill({ json: {
        events: [{
          ID: 1, TS: 1_788_000_000, DeviceID: 1, Category: 'system', Severity: 'warning', Event: 'fixture.event',
          Detail: { message: 'fixture' }, Source: 'openwrt-logd', SourceID: '1', SourceBoot: 'fixture', IngestedAt: 1_788_000_000_000,
          ClientMAC: '', Action: '', Direction: '', InIface: '', OutIface: '', SrcIP: '', DstIP: '', SrcPort: null, DstPort: null,
          ZoneIn: '', ZoneOut: '', PolicyID: null,
        }],
        total: 1, limit: 100, scope: 'general', next_before: null,
        facets: {
          category: [{ value: 'system', count: 1 }, { value: 'wifi', count: 4 }],
          severity: [{ value: 'warning', count: 1 }, { value: 'error', count: 4 }],
        },
        conditions: [],
        coverage: { complete: true, expected_devices: 0, observed_devices: 0, gaps: [] },
      } })
    })
    await page.goto('/logs')
    await expect(page.getByRole('table', { name: 'General events' })).toBeVisible()
    await expect(page.getByText(/^(Severity|Category):/)).toHaveCount(0)

    await page.getByRole('button', { name: 'Add filter' }).click()
    await page.getByRole('dialog', { name: 'Filters' }).getByRole('button', { name: /^error/ }).click()
    await expect(page).toHaveURL(/\/logs\?severity=error$/)
    await expect(page.getByText('Severity: error')).toBeVisible()
    await expect.poll(() => requested.at(-1)?.searchParams.get('severity')).toBe('error')

    await page.reload()
    await expect(page.getByText('Severity: error')).toBeVisible()
    await page.getByRole('button', { name: 'Remove filter Severity: error' }).click()
    await expect(page.getByText(/^(Severity|Category):/)).toHaveCount(0)
    await expect.poll(() => requested.at(-1)?.searchParams.get('severity') ?? '').toBe('')
  })

  for (const [width, height, rowHeight] of [[1440, 900, 36], [390, 844, 56]] as const) {
    test(`${width} px: a first load draws eight placeholder rows of ${rowHeight} px below the header, each with something painted in it`, async ({ page }) => {
      await page.setViewportSize({ width, height })
      await installControllerFixture(page)
      // The first query never answers, so the first load stays in progress.
      await page.route('**/api/v1/clients?*', () => {})
      await page.goto('/clients')
      await expect(page.getByText('Loading clients…')).toBeAttached()
      const table = page.getByRole('table', { name: 'Client devices' })
      // Visible full-width bands of one row height below the table's top edge.
      const bands = () => table.evaluate((element, rowHeight) => {
        const edge = element.getBoundingClientRect()
        const found = new Map<number, { left: number; top: number; width: number; height: number }>()
        for (const node of document.querySelectorAll<HTMLElement>('#main-content *')) {
          const box = node.getBoundingClientRect()
          if (Math.abs(box.height - rowHeight) > 0.5 || box.width < edge.width * 0.8 || box.top < edge.top - 1) continue
          if (!node.checkVisibility({ visibilityProperty: true })) continue
          const seen = found.get(Math.round(box.top))
          if (!seen || seen.width < box.width) found.set(Math.round(box.top), { left: Math.round(box.left), top: Math.round(box.top), width: Math.round(box.width), height: rowHeight })
        }
        return [...found.values()].sort((a, b) => a.top - b.top)
      }, rowHeight)
      // A band counts as a placeholder when its middle (clear of the edges, where a row border would sit)
      // holds pixels that differ from the page colour beside it, so a blank band does not count.
      const painted = async () => {
        const rows = await bands()
        if (rows.length === 0) return { bands: 0, painted: 0 }
        const first = rows[0]
        const last = rows[rows.length - 1]
        // A strip over the leading cells is enough to tell a painted band from a blank one. The full 1360 px
        // width comes back from the page as 1.5 million numbers, which takes longer than this poll allows
        // whenever the suite runs in parallel, so the check timed out on a screen that had not changed.
        const strip = Math.min(first.width, 360)
        const shot = await rasterAt(page, { x: first.left, y: first.top, width: strip, height: last.top + last.height - first.top })
        let withPaint = 0
        for (const band of rows) {
          const top = band.top - first.top
          const background = [0, 1, 2].map((c) => shot.data[((top + band.height / 2) * shot.width + 1) * 4 + c])
          let ink = 0
          for (let y = top + 4; y < top + band.height - 4; y++) {
            for (let x = 0; x < shot.width; x++) if (isInk(shot, x, y, background)) ink++
          }
          if (ink >= 100) withPaint++
        }
        return { bands: rows.length, painted: withPaint }
      }
      await expect.poll(painted).toEqual({ bands: 8, painted: 8 })
    })
  }

  for (const theme of ['dark', 'light'] as const) {
    test(`${theme}: a memory figure of 90 % or more is drawn in the warning colour, 89 % is not`, async ({ page }) => {
      await page.setViewportSize({ width: 1440, height: 900 })
      await page.emulateMedia({ colorScheme: theme })
      await installControllerFixture(page)
      const now = Math.floor(Date.now() / 1000)
      const device = (id: number, name: string, memory: number) => ({
        id, name, mac: `02:00:00:00:00:0${id}`, host: `192.0.2.${id}`, role: 'gateway', functions: ['gateway'],
        adopted: true, adopted_at: 1, class: null, firmware: 'OpenWrt 24.10.2', last_seen: now, poll_state: 'ready',
        status: 'online', management_mode: 'managed',
        vitals: { as_of: now, uptime_s: 3600, load1: 0.1, mem_pct: memory, clients: 1 },
      })
      await page.route('**/api/v1/devices', (route) => route.fulfill({ json: { devices: [device(1, 'Tight', 90), device(2, 'Roomy', 89)] } }))
      await page.goto('/devices')
      const warning = await resolveColour(page, 'var(--warning)')
      const colour = (name: string, text: string) => page.locator('tr[data-row]', { hasText: name })
        .getByText(text, { exact: true }).evaluate((node) => getComputedStyle(node).color)
      expect(await colour('Tight', '90%')).toBe(warning)
      expect(await colour('Roomy', '89%')).not.toBe(warning)
    })
  }

  // The 24 h trend is a three-bucket series with the middle bucket missing. What a person sees: the trend colour on
  // each side of the gap and none across it. Read from the cell's pixels, so any way of drawing it counts, and a
  // trend that is not painted at all fails.
  for (const theme of ['dark', 'light'] as const) {
    test(`${theme}: a trend with a missing bucket is painted on both sides of it and not across it`, async ({ page }) => {
      await page.setViewportSize({ width: 1440, height: 900 })
      await page.emulateMedia({ colorScheme: theme })
      await installControllerFixture(page)
      const now = Math.floor(Date.now() / 1000)
      await page.route('**/api/v1/devices', (route) => route.fulfill({ json: { devices: [{
        id: 1, name: 'Edge', mac: '02:00:00:00:00:01', host: '192.0.2.1', role: 'gateway', functions: ['gateway'],
        adopted: true, adopted_at: 1, class: null, firmware: 'OpenWrt 24.10.2', last_seen: now, poll_state: 'ready',
        status: 'online', management_mode: 'managed',
        vitals: { as_of: now, uptime_s: 3600, load1: 0.1, mem_pct: 40, clients: 1 },
      }] } }))
      await page.route('**/api/v1/devices/trends', (route) => route.fulfill({ json: {
        from: now * 1000 - 900_000, to: now * 1000, bucket_ms: 300_000, resolution: '5m',
        devices: [{ device_id: 1, kind: 'iface_rx_bps', key: 'wan', unit: 'bytes/s', values: [1_000_000, null, 2_000_000], as_of: now * 1000 }],
      } }))
      await page.goto('/devices')
      const chart = page.locator('tr[data-row]', { hasText: 'Edge' }).getByRole('img', { name: /^Download rate on the WAN of Edge/ })
      await expect(chart).toBeVisible()
      await page.mouse.move(1, 899)
      const accent = rgbOf(await resolveColour(page, 'var(--accent)'))
      const base = rgbOf(await resolveColour(page, 'var(--border-strong)'))
      // Pixels whose nearest colour among the trend colour, the hairline baseline and the cell background is the trend colour.
      const painted = async () => {
        const box = (await chart.boundingBox())!
        const shot = await rasterAt(page, { x: Math.floor(box.x), y: Math.floor(box.y), width: Math.ceil(box.width), height: Math.ceil(box.height) })
        const background = [0, 1, 2].map((c) => shot.data[c])
        const distance = (x: number, y: number, colour: number[]) => [0, 1, 2].reduce((sum, c) => sum + (shot.data[(y * shot.width + x) * 4 + c] - colour[c]) ** 2, 0)
        const inColumns = (from: number, to: number) => {
          let count = 0
          for (let y = 0; y < shot.height; y++) {
            for (let x = from; x < to; x++) {
              const own = distance(x, y, accent)
              if (own < distance(x, y, background) && own < distance(x, y, base)) count++
            }
          }
          return count
        }
        // Three equal buckets: the first and third thirds hold samples, the middle third (less a margin for round line ends) none.
        const third = shot.width / 3
        return {
          before: inColumns(0, Math.floor(third) - 2) >= 20,
          across: inColumns(Math.ceil(third) + 4, Math.floor(2 * third) - 4),
          after: inColumns(Math.ceil(2 * third) + 2, shot.width) >= 20,
        }
      }
      await expect.poll(painted).toEqual({ before: true, across: 0, after: true })
    })
  }

  test('a column widens and narrows by 16 px from the keyboard, from a stored starting width, and keeps its width after a reload', async ({ page }) => {
    await page.setViewportSize({ width: 1440, height: 900 })
    await installControllerFixture(page)
    await routeManyClients(page, 12)
    // The MAC column starts at 220 px, well above its minimum, so narrowing is never held back by a clamp.
    // The seed is written only when nothing is stored, so what the test saves survives its own reload.
    await page.addInitScript(([key, value]) => {
      if (localStorage.getItem(key) === null) localStorage.setItem(key, value)
    }, ['oonfee.columns.clients', JSON.stringify({ hidden: [], order: [], widths: { mac: 220 } })])
    await page.goto('/clients')
    const table = page.getByRole('table', { name: 'Client devices' })
    await expect(table.locator('tr[data-row]').first()).toBeVisible()
    const header = table.getByRole('columnheader', { name: 'MAC' })
    const width = async () => (await header.boundingBox())!.width
    await expect.poll(width).toBeCloseTo(220, 0)
    await header.getByRole('button').focus()
    await page.keyboard.press('Alt+ArrowRight')
    await expect.poll(width).toBeCloseTo(236, 0)
    await page.keyboard.press('Alt+ArrowLeft')
    await expect.poll(width).toBeCloseTo(220, 0)
    await page.keyboard.press('Alt+ArrowLeft')
    await expect.poll(width).toBeCloseTo(204, 0)
    await page.reload()
    await expect(table.locator('tr[data-row]').first()).toBeVisible()
    await expect.poll(width).toBeCloseTo(204, 0)
  })
})

/** What a CSS colour value resolves to on this page, in the form getComputedStyle reports. */
function resolveColour(page: Page, value: string) {
  return page.evaluate((value) => {
    const probe = document.createElement('span')
    probe.style.color = value
    document.body.append(probe)
    const colour = getComputedStyle(probe).color
    probe.remove()
    return colour
  }, value)
}

function rgbOf(colour: string): number[] {
  return (colour.match(/[\d.]+/g) ?? []).slice(0, 3).map(Number)
}

function near(a: number[], b: number[]): boolean {
  return a.length === 3 && a.every((value, index) => Math.abs(value - b[index]) <= 8)
}

type Raster = { width: number; height: number; data: number[] }

/** The pixels of a region of the page as drawn on screen (RGBA, row by row). */
async function rasterAt(page: Page, clip: { x: number; y: number; width: number; height: number }): Promise<Raster> {
  const png = await page.screenshot({ clip, animations: 'disabled' })
  return page.evaluate(async (data) => {
    const image = new Image()
    image.src = `data:image/png;base64,${data}`
    await image.decode()
    const canvas = document.createElement('canvas')
    canvas.width = image.width
    canvas.height = image.height
    const context = canvas.getContext('2d')!
    context.drawImage(image, 0, 0)
    return { width: image.width, height: image.height, data: [...context.getImageData(0, 0, image.width, image.height).data] }
  }, png.toString('base64'))
}

/** Whether the pixel at (x, y) of a raster is within a small tolerance of a colour. */
function isColour(r: Raster, x: number, y: number, colour: number[]): boolean {
  const at = (y * r.width + x) * 4
  return near([r.data[at], r.data[at + 1], r.data[at + 2]], colour)
}

/** Whether the pixel at (x, y) of a raster differs visibly from a background colour. */
function isInk(r: Raster, x: number, y: number, background: number[]): boolean {
  const at = (y * r.width + x) * 4
  return [0, 1, 2].some((c) => Math.abs(r.data[at + c] - background[c]) > 3)
}

// A fully populated table (every metric, a suggestion, scanning, a past scan) must still fit its page.
for (const width of [768, 1024, 1440]) {
  test(`${width}px a fully populated Radios table does not scroll sideways`, async ({ page }) => {
    await page.setViewportSize({ width, height: 900 })
    const unexpectedRequests = await installControllerFixture(page, topology, { statistics: true })
    const populated = structuredClone(radios)
    populated.devices[0].radios = ['radio0', 'radio1'].map((key, index) => ({
      ...populated.devices[0].radios[0],
      radio_key: key,
      interfaces: [{ name: `phy${index}-ap0`, mode: 'ap' }],
      scan_capability: 'present',
      suggested: { channel: 44, mhz: 5220, score: 91.2, basis: 'scan-v1 spectral overlap', scan_id: 2, observed_at: 1_788_000_000_000 },
      latest_scan: { id: 2, status: 'completed', started_at: 1_788_000_000_000, finished_at: 1_788_000_030_000 },
    })) as never
    await page.route('**/api/v1/radios', (route) => route.fulfill({ status: 200, json: populated }))
    await page.goto('/radios')
    await expect(page.getByRole('table', { name: 'Per-radio observability' })).toBeVisible()
    await expect(page.getByRole('columnheader', { name: 'Utilization' })).toBeVisible()
    await expect(page.getByRole('button', { name: 'Scan…' }).first()).toBeVisible()
    await expect(page.getByRole('button', { name: 'Suggested channel for Fixture AP radio0' })).toBeVisible()
    const overflow = await page.locator('.dg-scroll').first().evaluate((el) => el.scrollWidth - el.clientWidth)
    expect(overflow).toBeLessThanOrEqual(1)
    const page_ = await readOverflow(page)
    expect(page_.document).toBeLessThanOrEqual(1)
    expect(page_.main).toBeLessThanOrEqual(1)
    expect(unexpectedRequests).toEqual([])
  })
}

test('390px the Suggestion popover wraps its text inside the panel', { tag: '@webkit' }, async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 })
  await installControllerFixture(page)
  const withSuggestion = structuredClone(radios)
  Object.assign(withSuggestion.devices[0].radios[0], {
    suggested: { channel: 44, mhz: 5220, score: 91.2, basis: 'scan-v1 spectral overlap with neighbouring networks', scan_id: 2, observed_at: 1_788_000_000_000 },
  })
  await page.route('**/api/v1/radios', (route) => route.fulfill({ status: 200, json: withSuggestion }))
  await page.goto('/radios')
  await page.getByRole('button', { name: 'Suggested channel for Fixture AP radio0' }).click()
  const panel = page.getByRole('dialog', { name: 'Suggested channel · Fixture AP radio0' })
  await expect(panel).toBeVisible()
  expect(await panel.evaluate((el) => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(1)
})

// A list row's fact slot is one 16 px line and the row holds one 44 px target: a radio that can be scanned shows its
// scan's state in the row, and Scan… (a whole button, inside the panel) in its Details, which opens the same
// confirmation.
test('390px a phone Radios row keeps Scan… in Details, whole and working', { tag: '@webkit' }, async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 })
  const unexpectedRequests = await installControllerFixture(page, topology, { statistics: true })
  const scannable = structuredClone(radios)
  Object.assign(scannable.devices[0].radios[0], {
    interfaces: [{ name: 'phy0-ap0', mode: 'ap' }], scan_capability: 'present',
    latest_scan: { id: 2, status: 'completed', started_at: 1_788_000_000_000, finished_at: 1_788_000_030_000 },
  })
  await page.route('**/api/v1/radios', (route) => route.fulfill({ status: 200, json: scannable }))
  await page.goto('/radios')
  const details = page.getByRole('button', { name: 'Details for Fixture AP radio0' })
  await expect(details).toBeVisible()
  await expect(page.locator('tr[data-row]').getByRole('button', { name: 'Scan…' })).toHaveCount(0)
  await details.click()
  const panel = page.getByRole('dialog', { name: 'Details · Fixture AP radio0' })
  const scan = panel.getByRole('button', { name: 'Scan…' })
  await expect(scan).toBeVisible()
  const [p, s] = await Promise.all([panel.boundingBox(), scan.boundingBox()])
  expect(s!.y >= p!.y && s!.y + s!.height <= p!.y + p!.height && s!.x >= p!.x && s!.x + s!.width <= p!.x + p!.width).toBe(true)
  expect(await panel.evaluate((el) => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(1)
  await scan.click()
  await expect(panel).toBeHidden()
  await expect(page.getByRole('dialog', { name: /Scan Fixture AP · radio0/ })).toBeVisible()
  await page.getByRole('button', { name: 'Cancel' }).click()
  await expect(details).toBeFocused()
  expect(unexpectedRequests).toEqual([])
})

/** The fixture radio with one stored scan rolled up, with the values the controller computes for it: a −50 dBm 20 MHz
 *  network on 36 (congestion 50.0), a −51 dBm one on 44 (49.5), 52 restricted, 60 unknown, and the suggestion the
 *  same scan gives (44: its score is 100 − its congestion). */
function analysedRadios() {
  const analysed = structuredClone(radios)
  const observedAt = 1_788_000_000_000 - 2 * 60 * 60 * 1000
  const empty = { networks: 0, overlapping: 0, unknown_signal: 0, widths: [], unknown_width: 0 }
  Object.assign(analysed.devices[0].radios[0], {
    latest_scan: { id: 9, radio: { device_id: 7, radio_key: 'radio0' }, status: 'completed', started_at: observedAt - 20_000, finished_at: observedAt, detail: {} },
    latest_observations: [
      { scan_id: 9, bssid: '02:00:5e:00:00:01', ssid: 'Neighbour', mhz: 5180, channel: 36, signal: -50, width: 20,
        span_from_mhz: 5170, span_to_mhz: 5190, span_width_mhz: 20, span_width_known: true },
      { scan_id: 9, bssid: '02:00:5e:00:00:02', ssid: 'Next door', mhz: 5220, channel: 44, signal: -51, width: 20,
        span_from_mhz: 5210, span_to_mhz: 5230, span_width_mhz: 20, span_width_known: true },
    ],
    analysis: { basis: 'scan-v2 congestion', scan_id: 9, observed_at: observedAt, unlisted: 0, channels: [
      { band: '5g', channel: 36, mhz: 5180, availability: 'enabled', networks: 1, overlapping: 1, strongest_dbm: -50, unknown_signal: 0,
        widths: [{ mhz: 20, networks: 1 }], unknown_width: 0, congestion: 50 },
      { band: '5g', channel: 44, mhz: 5220, availability: 'enabled', networks: 1, overlapping: 1, strongest_dbm: -51, unknown_signal: 0,
        widths: [{ mhz: 20, networks: 1 }], unknown_width: 0, congestion: 49.5 },
      { band: '5g', channel: 52, mhz: 5260, availability: 'restricted', ...empty, congestion: null },
      { band: '5g', channel: 60, mhz: 5300, availability: 'unknown', ...empty, congestion: null },
    ] },
    suggested: { channel: 44, mhz: 5220, score: 50.5, basis: 'scan-v2', scan_id: 9, observed_at: observedAt },
  })
  return analysed
}

test('the neighbour chart is a dated snapshot, names unknown channels, agrees with the suggestion, and offers no apply', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 })
  const unexpectedRequests = await installControllerFixture(page, topology, { statistics: true })
  await page.route('**/api/v1/radios', (route) => route.fulfill({ status: 200, json: analysedRadios() }))
  await page.goto('/radios')
  const article = page.getByRole('article', { name: 'Fixture AP · radio0' })
  await expect(article).toContainText('Snapshot, not continuous')
  await expect(article).toContainText(/Scanned \d+ \w+( \d{4})?, \d\d:\d\d \(\d+ \w+ ago\)/)
  const strip = article.getByRole('listbox', { name: /^Scan congestion by channel/ })
  // A channel without a value says why, in its name and on its face; it is never a blank cell, and it never claims
  // the channel is empty.
  await expect(strip.getByRole('option', { name: /^Channel 52: restricted, so no congestion value$/ })).toHaveText('–')
  await expect(strip.getByRole('option', { name: /^Channel 60: congestion unknown: availability not reported$/ })).toHaveText('?')
  // The radio's own measurement is a separate, differently named reading, with no channel number it cannot vouch for.
  await expect(article.locator('.radio-analysis-utilization')).toContainText('Utilization measured by the radio on its own channel')
  await expect(article.locator('.radio-analysis-utilization')).not.toContainText(/congestion|channel \d/i)
  // The suggestion and the strip agree, to the suggestion's own precision. A cell shows the whole number below its
  // value, so 49.5 stays in the moderate step, under 50; its name and tooltip carry the exact value.
  const fortyFour = strip.getByRole('option', { name: /^Channel 44: scan congestion 49\.5 of 100/ })
  await expect(fortyFour).toHaveText('49')
  await expect(fortyFour).toHaveAttribute('data-level', 'moderate')
  // Hovering a cell shows its facts in a visible tooltip, by the cell. The pointer can cross the gap onto the tooltip
  // and stay there (WCAG 1.4.13, hoverable); Escape dismisses it; leaving both puts it away.
  const tip = page.locator('.radio-heat-tip')
  await fortyFour.hover()
  await expect(tip).toBeVisible()
  await expect(tip).toHaveText(/^Channel 44scan congestion 49\.5 of 100/)
  await expect(tip).toHaveAttribute('data-placement', 'below')
  const [cellBox, tipBox] = [await fortyFour.boundingBox(), await tip.boundingBox()]
  expect(Math.abs(tipBox!.y - (cellBox!.y + cellBox!.height + 4))).toBeLessThanOrEqual(1)
  await page.mouse.move(cellBox!.x + cellBox!.width / 2, tipBox!.y + tipBox!.height / 2, { steps: 12 })
  await page.waitForTimeout(600)
  await expect(tip).toBeVisible()
  await expect(tip).toHaveAttribute('data-channel', '44')
  await page.keyboard.press('Escape')
  await expect(tip).toBeHidden()
  await fortyFour.hover()
  await expect(tip).toBeVisible()
  await page.mouse.move(0, 0)
  await expect(tip).toBeHidden()
  await page.getByRole('button', { name: 'Suggested channel for Fixture AP radio0' }).click()
  const panel = page.getByRole('dialog', { name: 'Suggested channel · Fixture AP radio0' })
  await expect(panel).toContainText('Channel 44, score 50.5')
  // Advice only: neither the suggestion nor the analyser has anything that changes a channel.
  await expect(panel.getByRole('button', { name: /apply|use channel|set channel|change/i })).toHaveCount(0)
  await page.keyboard.press('Escape')
  // The popover hands focus back to its button; wait for that before taking focus to the strip.
  await expect(panel).toBeHidden()
  await expect(page.getByRole('button', { name: 'Suggested channel for Fixture AP radio0' })).toBeFocused()
  await expect(article.getByRole('button', { name: /apply|use channel|set channel|change/i })).toHaveCount(0)
  // One tab stop; the arrow keys move along the strip and the readout follows.
  const first = strip.getByRole('option', { selected: true })
  await first.focus()
  await expect(first).toBeFocused()
  // The same tooltip follows keyboard focus, and Escape puts it away without moving focus.
  await expect(tip).toHaveAttribute('data-channel', '36')
  await page.keyboard.press('ArrowRight')
  await expect(article.locator('.radio-analysis-readout')).toContainText('Channel 44 · scan congestion 49.5 of 100')
  await expect(tip).toHaveAttribute('data-channel', '44')
  await expect(tip).toBeVisible()
  await page.keyboard.press('End')
  await expect(strip.getByRole('option', { name: /^Channel 60/ })).toBeFocused()
  await expect(article.locator('.radio-analysis-readout')).toHaveText('Channel 60 · congestion unknown: availability not reported')
  await expect(tip).toHaveText('Channel 60congestion unknown: availability not reported')
  await page.keyboard.press('Escape')
  await expect(tip).toBeHidden()
  await expect(strip.getByRole('option', { name: /^Channel 60/ })).toBeFocused()
  // Reading the analyser and the suggestion sent nothing: every request the fixture did not expect is recorded here.
  expect(unexpectedRequests).toEqual([])
})

test('the radio’s own channel gets an unknown cell when the scanned list leaves it out, and a weak overlap is not "none"', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 })
  await installControllerFixture(page, topology, { statistics: true })
  const analysed = analysedRadios()
  const radio = analysed.devices[0].radios[0] as unknown as {
    latest_observations: Array<{ channel: number; signal: number }>
    analysis: { channels: Array<{ channel: number; congestion: number | null; strongest_dbm?: number }> }
  }
  radio.analysis.channels = radio.analysis.channels.filter((row) => row.channel !== 36)
  // The network on 44 at −100 dBm overlaps it but is too weak to count: the controller gives 44 exactly 0.
  radio.latest_observations = radio.latest_observations.filter((row) => row.channel === 44).map((row) => ({ ...row, signal: -100 }))
  Object.assign(radio.analysis.channels[0], { congestion: 0, strongest_dbm: -100 })
  await page.route('**/api/v1/radios', (route) => route.fulfill({ status: 200, json: analysed }))
  await page.goto('/radios')
  const strip = page.getByRole('listbox', { name: /^Scan congestion by channel/ })
  await expect(strip.getByRole('option', { name: /^Channel 36, this radio’s channel: congestion unknown: not in this radio’s channel list$/ })).toHaveText('?')
  await expect(strip.getByRole('option', { name: /^Channel 44: scan congestion 0\.0 of 100: the networks overlapping it are too weak to count/ })).toHaveText('0')
})

test('a neighbour that counts toward a listed channel is drawn at its full width, though its own channel is not listed', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 })
  await installControllerFixture(page, topology, { statistics: true })
  const analysed = analysedRadios()
  const radio = analysed.devices[0].radios[0] as unknown as { latest_observations: unknown[]; analysis: { channels: unknown[] } }
  // Only 36 and 149 are listed. An 80 MHz network on 157 occupies 149–161 (5735–5815 MHz) and overlaps 149.
  radio.latest_observations = [{ scan_id: 9, bssid: '02:00:5e:00:00:03', ssid: 'Wide', mhz: 5785, channel: 157, signal: -60, width: 80,
    span_from_mhz: 5735, span_to_mhz: 5815, span_width_mhz: 80, span_width_known: true }]
  radio.analysis.channels = [
    { band: '5g', channel: 36, mhz: 5180, availability: 'enabled', networks: 0, overlapping: 0, unknown_signal: 0, widths: [], unknown_width: 0, congestion: 0 },
    { band: '5g', channel: 149, mhz: 5745, availability: 'enabled', networks: 0, overlapping: 1, strongest_dbm: -60, unknown_signal: 0,
      widths: [{ mhz: 80, networks: 1 }], unknown_width: 0, congestion: 44.4 },
  ]
  await page.route('**/api/v1/radios', (route) => route.fulfill({ status: 200, json: analysed }))
  await page.goto('/radios')
  const article = page.getByRole('article', { name: 'Fixture AP · radio0' })
  const cell = await article.getByRole('option', { name: /^Channel 149/ }).boundingBox()
  const mark = await article.locator('.radio-neighbour').boundingBox()
  // A heat cell is one 20 MHz channel: the mark starts at 149's cell and is four cells wide, not clipped to one.
  expect(Math.abs(mark!.x - cell!.x)).toBeLessThanOrEqual(1)
  expect(mark!.width / cell!.width).toBeCloseTo(4, 1)
  await expect(article).not.toContainText('not drawn')
})

test('near the bottom of the window the heat tooltip opens above its cell, whole', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 })
  await installControllerFixture(page, topology, { statistics: true })
  await page.route('**/api/v1/radios', (route) => route.fulfill({ status: 200, json: analysedRadios() }))
  await page.goto('/radios')
  const strip = page.getByRole('article', { name: 'Fixture AP · radio0' }).getByRole('listbox', { name: /^Scan congestion by channel/ })
  const cell = strip.getByRole('option', { name: /^Channel 44/ })
  // The fixture page is too short to scroll the strip to the bottom edge, so the window is made just taller than the
  // cell's bottom: there is no room for the tooltip below it.
  const before = (await cell.boundingBox())!
  const height = Math.ceil(before.y + before.height) + 12
  await page.setViewportSize({ width: 1440, height })
  const cellBox = (await cell.boundingBox())!
  expect(cellBox.y + cellBox.height).toBeGreaterThan(height - 40)
  await cell.hover()
  const tip = page.locator('.radio-heat-tip')
  await expect(tip).toHaveAttribute('data-placement', 'above')
  const tipBox = (await tip.boundingBox())!
  expect(Math.abs(tipBox.y + tipBox.height + 4 - cellBox.y)).toBeLessThanOrEqual(1)
  expect(tipBox.y).toBeGreaterThanOrEqual(8)
  // Still hoverable when it opens above: the pointer crosses up onto it and it stays.
  await page.mouse.move(cellBox.x + cellBox.width / 2, tipBox.y + tipBox.height / 2, { steps: 12 })
  await page.waitForTimeout(600)
  await expect(tip).toBeVisible()
})

for (const width of [320, 390]) {
  test(`${width}px the neighbour chart fits the band to the screen, keeps its signal labels in their gutter, and offers a channel picker`, async ({ page }) => {
    await page.setViewportSize({ width, height: 844 })
    await installControllerFixture(page, topology, { statistics: true })
    const wide = analysedRadios()
    // Twelve channels with three digits: wider than a phone at a desktop's smallest slot.
    const channels = [36, 40, 44, 48, 52, 56, 60, 64, 149, 153, 157, 161]
    wide.devices[0].radios[0].channels = channels.map((channel) => ({ band: '5g', channel, mhz: 5000 + channel * 5, state: channel === 36 ? 'in-use' : 'enabled',
      availability: 'enabled', in_use: channel === 36, restricted: false, dfs: null, excluded: null, flags: [] })) as never
    ;(wide.devices[0].radios[0] as unknown as { analysis: { channels: unknown[] } }).analysis.channels = channels.map((channel) => ({
      band: '5g', channel, mhz: 5000 + channel * 5, availability: 'enabled', networks: 0, overlapping: 0, unknown_signal: 0, widths: [], unknown_width: 0, congestion: 0 }))
    await page.route('**/api/v1/radios', (route) => route.fulfill({ status: 200, json: wide }))
    await page.goto('/radios')
    const scroller = page.locator('.radio-analysis-scroll')
    await expect(scroller).toBeVisible()
    // Every channel is in view at once: nothing scrolls, and the last cell ends inside the plot.
    expect(await scroller.evaluate((el) => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(1)
    const last = await page.getByRole('option', { name: /^Channel 161/ }).evaluate((el) => el.getBoundingClientRect().right)
    expect(last).toBeLessThanOrEqual(await scroller.evaluate((el) => el.getBoundingClientRect().right) + 1)
    const label = await page.locator('.radio-analysis-yaxis span').first().evaluate((el) => {
      const plot = el.closest('.radio-analysis-plot')!.querySelector('.radio-analysis-scroll')!.getBoundingClientRect()
      return { right: el.getBoundingClientRect().right, plotLeft: plot.left }
    })
    expect(label.right).toBeLessThanOrEqual(label.plotLeft)
    // The picker is the touch target, and the readout follows it.
    const picker = page.getByRole('combobox', { name: 'Channel, Fixture AP · radio0' })
    expect((await picker.boundingBox())!.height).toBeGreaterThanOrEqual(44)
    await picker.selectOption('161')
    await expect(page.locator('.radio-analysis-readout')).toContainText('Channel 161 · scan congestion 0.0 of 100')
    // A tooltip for the last cell is measured at its natural width and moved in from the right edge, not squeezed
    // into the few pixels right of the cell.
    await page.getByRole('option', { name: /^Channel 161/ }).focus()
    const tip = (await page.locator('.radio-heat-tip').boundingBox())!
    expect(tip.x).toBeGreaterThanOrEqual(8)
    expect(tip.x + tip.width).toBeLessThanOrEqual(width - 8 + 1)
    expect(tip.width).toBeGreaterThan(200)
    const overflow = await readOverflow(page)
    expect(overflow.document).toBeLessThanOrEqual(1)
    expect(overflow.main).toBeLessThanOrEqual(1)
  })
}

// On a phone the radio's own channel label is a badge wider than its slot: centred on its tick, unless that would
// put it past an edge of the plot, where it is held inside. Sparse lists make few, wide slots and long gaps, so the
// radio's channel can sit near an edge without being in the first or last few percent; doubled text widens the badge.
for (const width of [320, 390]) {
  test(`${width}px the radio's channel badge stays inside the plot and on its tick with a sparse channel list`, async ({ page }) => {
    await page.setViewportSize({ width, height: 844 })
    await installControllerFixture(page, topology, { statistics: true })
    const cases: Array<{ band: string; channels: number[]; current: number }> = [
      { band: '5g', channels: [36, 165], current: 165 },
      { band: '5g', channels: [36, 40, 165], current: 40 },
      { band: '5g', channels: [149], current: 149 },
      { band: '5g', channels: [100, 104, 108, 112, 116, 120, 124, 128, 132, 136, 140, 144, 149, 153, 157, 161, 165], current: 104 },
      { band: '5g', channels: [36, 40, 44, 48, 52, 56, 60, 64, 100, 104, 108, 112, 116, 120, 124, 128, 132, 136, 140, 144, 149, 153, 157, 161, 165], current: 161 },
      { band: '2g', channels: [1, 6, 11], current: 11 },
      { band: '2g', channels: [1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13], current: 2 },
    ]
    const mhzOf = (band: string, channel: number) => band === '2g' ? 2407 + channel * 5 : 5000 + channel * 5
    for (const { band, channels, current } of cases) {
      const fixture = analysedRadios()
      const radio = fixture.devices[0].radios[0] as unknown as Record<string, unknown> & { analysis: { channels: unknown[] } }
      Object.assign(radio, { band, current_channel: current, current_mhz: mhzOf(band, current), htmode: band === '2g' ? 'HT20' : 'VHT20',
        latest_observations: [], suggested: null })
      radio.channels = channels.map((channel) => ({ band, channel, mhz: mhzOf(band, channel), state: channel === current ? 'in-use' : 'enabled',
        availability: 'enabled', in_use: channel === current, restricted: false, dfs: null, excluded: null, flags: [] }))
      radio.analysis.channels = channels.map((channel) => ({ band, channel, mhz: mhzOf(band, channel), availability: 'enabled',
        networks: 0, overlapping: 0, unknown_signal: 0, widths: [], unknown_width: 0, congestion: 0 }))
      await page.unroute('**/api/v1/radios')
      await page.route('**/api/v1/radios', (route) => route.fulfill({ status: 200, json: fixture }))
      for (const doubled of [false, true]) {
        await page.goto('/radios')
        const badge = page.locator('.radio-analysis-axis .radio-channel[data-state="in-use"] .radio-channel-label')
        await expect(badge).toHaveText(String(current))
        if (doubled) await doubleTextSizes(page)
        const what = `${band} ${channels.join(',')} on ${current}${doubled ? ', text doubled' : ''}`
        await expect.poll(() => badge.evaluate((label) => {
          // The drawn plot: on a sparse list it is capped well short of the scroller's width.
          const plot = label.closest('.radio-analysis-axis')!.getBoundingClientRect()
          const slot = label.closest('.radio-channel')!.getBoundingClientRect()
          const box = label.getBoundingClientRect()
          const scroller = label.closest('.radio-analysis-scroll')!.getBoundingClientRect()
          const tick = slot.left + slot.width / 2
          const centredOnTick = Math.abs(box.left + box.width / 2 - tick) <= 1
          // Wider than the whole plot (one channel, doubled text): from the plot's left edge, and inside the scroller.
          if (box.width >= plot.width) {
            return { inside: box.left >= scroller.left - 0.5 && box.right <= scroller.right + 0.5, placed: Math.abs(box.left - plot.left) <= 1 }
          }
          const fitsCentred = tick - box.width / 2 >= plot.left - 0.5 && tick + box.width / 2 <= plot.right + 0.5
          const inside = box.left >= plot.left - 0.5 && box.right <= plot.right + 0.5
          // Held at an edge only when centring would cross it; otherwise centred on the tick.
          const placed = fitsCentred ? centredOnTick
            : Math.abs(box.left - plot.left) <= 1 || Math.abs(box.right - plot.right) <= 1
          return { inside, placed }
        }), { message: what }).toEqual({ inside: true, placed: true })
      }
    }
  })
}

for (const width of [720, 768, 900]) {
  test(`${width}px a long device name leaves the Suggestion button inside its cell and nothing scrolls sideways`, async ({ page }) => {
    await page.setViewportSize({ width, height: 900 })
    await installControllerFixture(page, topology, { statistics: true })
    const long = structuredClone(radios)
    long.devices[0].name = 'Workspace access point upstairs'
    Object.assign(long.devices[0].radios[0], {
      interfaces: [{ name: 'phy0-ap0', mode: 'ap' }], scan_capability: 'present',
      suggested: { channel: 44, mhz: 5220, score: 91.2, basis: 'scan-v1 spectral overlap', scan_id: 2, observed_at: 1_788_000_000_000 },
      latest_scan: { id: 2, status: 'failed', started_at: 1_788_000_000_000, finished_at: 1_788_000_030_000 },
    })
    await page.route('**/api/v1/radios', (route) => route.fulfill({ status: 200, json: long }))
    await page.goto('/radios')
    const button = page.getByRole('button', { name: 'Suggested channel for Workspace access point upstairs radio0' })
    await expect(button).toBeVisible()
    const inside = await button.evaluate((el) => {
      const cell = el.closest('td')!.getBoundingClientRect()
      const box = el.getBoundingClientRect()
      return box.left >= cell.left - 1 && box.right <= cell.right + 1
    })
    expect(inside).toBe(true)
    await expect(page.getByText('radio0').first()).toBeVisible()
    expect(await page.locator('.dg-scroll').first().evaluate((el) => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(1)
    const overflow = await readOverflow(page)
    expect(overflow.document).toBeLessThanOrEqual(1)
    expect(overflow.main).toBeLessThanOrEqual(1)
  })
}

// A phone list row is 56 px and has room for one finger target beside the band: a radio with a suggestion and readings
// that gave way gets one Details control holding both, and its 44 px target lands on it.
test.describe('radio list rows on a coarse pointer', () => {
  test.use({ hasTouch: true, isMobile: true })
  for (const width of [320, 390]) {
    test(`${width}px a radio's suggestion and readings sit behind one 44 px control`, { tag: '@webkit' }, async ({ page }) => {
      await page.setViewportSize({ width, height: 844 })
      await installControllerFixture(page, topology, { statistics: true })
      const both = structuredClone(radios)
      Object.assign(both.devices[0].radios[0], {
        suggested: { channel: 44, mhz: 5220, score: 91.2, basis: 'scan-v1 spectral overlap', scan_id: 2, observed_at: 1_788_000_000_000 },
      })
      await page.route('**/api/v1/radios', (route) => route.fulfill({ status: 200, json: both }))
      await page.goto('/radios')
      expect(await page.evaluate(() => matchMedia('(pointer: coarse)').matches)).toBe(true)
      const name = `${both.devices[0].name} ${both.devices[0].radios[0].radio_key}`
      const details = page.getByRole('button', { name: `Details for ${name}`, exact: true })
      await expect(details).toBeVisible()
      const cell = details.locator('xpath=ancestor::td[1]')
      await expect(cell.getByRole('button')).toHaveCount(1)
      expect(await details.evaluate((button) => {
        const rect = button.getBoundingClientRect()
        const x = rect.left + rect.width / 2, y = rect.top + rect.height / 2
        const hit = (dx: number, dy: number) => document.elementFromPoint(x + dx, y + dy)?.closest('button') === button
        return [hit(-20, -20), hit(20, -20), hit(-20, 20), hit(20, 20)]
      })).toEqual([true, true, true, true])
      await details.tap()
      const panel = page.getByRole('dialog', { name: `Details · ${name}` })
      await expect(panel).toContainText('Channel 44, score 91.2')
      await expect(panel.locator('.radios-readings li').first()).toBeVisible()
      await expect(page.getByText("open Details beside the radio's band")).toBeVisible()
      expect((await readOverflow(page)).document).toBeLessThanOrEqual(1)
    })
  }
})

// A paused device is drawn with its own mark, and pausing and resuming from Manage by keyboard keeps focus on the
// control: a button that went disabled while the request ran would drop focus to the page.
test('a paused device has its own mark, and pause and resume by keyboard keep focus on the control', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 })
  await page.emulateMedia({ colorScheme: 'dark' })
  const unexpected = await installControllerFixture(page)
  const now = Math.floor(Date.now() / 1000)
  const device = (id: number, name: string, status: string, pausedAt: number | null) => ({
    id, name, mac: `02:00:00:00:10:0${id}`, host: `192.0.2.${id}`, role: 'ap', functions: ['ap', 'switch'],
    management_mode: 'managed', adopted: true, adopted_at: 1, class: null, firmware: 'OpenWrt 24.10.2',
    last_seen: now - 3600, poll_state: 'baseline', status, paused_at: pausedAt,
    vitals: { as_of: now - 3600, uptime_s: 3600, load1: 0.1, mem_pct: 40, clients: 1 },
  })
  const office = device(1, 'Office AP', 'paused', now - 7200)
  const garage = device(2, 'Garage AP', 'offline', null)
  const lab = device(3, 'Lab AP', 'unknown', null)
  const spare = { ...device(4, 'Spare router', 'pending', null), adopted: false, adopted_at: null, poll_state: '' }
  const requests: boolean[] = []
  let release: () => void = () => {}
  await page.route('**/api/v1/devices**', async (route) => {
    const path = new URL(route.request().url()).pathname
    if (path === '/api/v1/devices') return route.fulfill({ json: { devices: [office, garage, lab, spare] } })
    if (path === '/api/v1/devices/1') {
      return route.fulfill({ json: { ...office, capabilities: null, interfaces: [], radios: [], stations: [], broadcast_known: true,
        owned_sections: [], owned_sections_known: true } })
    }
    if (path === '/api/v1/devices/1/paused') {
      const paused = (route.request().postDataJSON() as { paused: boolean }).paused
      requests.push(paused)
      await new Promise<void>((resolve) => { release = resolve })
      Object.assign(office, paused ? { status: 'paused', paused_at: now } : { status: 'offline', paused_at: null })
      return route.fulfill({ json: { paused_at: office.paused_at, changed: true } })
    }
    if (path === '/api/v1/devices/1/series') return route.fulfill({ json: { series: {} } })
    if (path === '/api/v1/devices/1/overhead') return route.fulfill({ status: 404, json: { error: 'this device is not being polled' } })
    if (path === '/api/v1/devices/1/capabilities/lldp') {
      return route.fulfill({ json: { device_id: 1, name: 'Office AP', state: 'not_installed', requested_packages: ['lldpd'], added_packages: [] } })
    }
    return route.fallback()
  })
  await page.goto('/devices')

  const mark = (name: string) => page.locator('tr[data-row]', { hasText: name }).locator('.device-face-dot .ui-status-dot')
    .evaluate((dot) => { const s = getComputedStyle(dot); return { radius: s.borderTopLeftRadius, fill: s.backgroundColor } })
  const critical = await resolveColour(page, 'var(--critical)')
  expect(await mark('Office AP')).toEqual({ radius: '0px', fill: 'rgba(0, 0, 0, 0)' })
  expect((await mark('Garage AP')).fill).toBe(critical)

  // The count is a sentence of states; at 320 px it wraps inside the toolbar rather than being cut by a clipped edge.
  await page.setViewportSize({ width: 320, height: 800 })
  const count = page.locator('.dg-count').first()
  await expect(count).toContainText('1 paused')
  expect(await count.evaluate((el) => {
    const own = el.getBoundingClientRect()
    const cut: string[] = []
    if (el.scrollWidth > el.clientWidth + 1) cut.push('count')
    for (let at = el.parentElement; at; at = at.parentElement) {
      if (getComputedStyle(at).overflowX === 'visible') continue
      const box = at.getBoundingClientRect()
      if (own.right > box.right + 1 || own.left < box.left - 1) cut.push(at.className || at.tagName)
    }
    return cut
  })).toEqual([])
  await page.setViewportSize({ width: 1440, height: 900 })

  await page.goto('/devices?open=1&tab=manage')
  const panel = page.locator('.property-panel')
  const resume = panel.getByRole('button', { name: 'Resume polling' })
  await resume.focus()
  await page.keyboard.press('Enter')
  const pending = panel.getByRole('button', { name: 'Resuming…' })
  await expect(pending).toBeFocused()
  await page.keyboard.press('Enter') // ignored while the first request runs
  release()
  const pause = panel.getByRole('button', { name: 'Pause polling' })
  await expect(pause).toBeFocused()
  await page.keyboard.press('Enter')
  await expect(panel.getByRole('button', { name: 'Pausing…' })).toBeFocused()
  release()
  await expect(resume).toBeFocused()
  expect(requests).toEqual([false, true])
  expect(unexpected).toEqual([])
})

test('an API token is created by keyboard as read only and its secret is gone once the panel closes', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 })
  const unexpected = await installControllerFixture(page)
  const secret = 'oft_' + 'Q'.repeat(43)
  const bodies: unknown[] = []
  await page.route('**/api/v1/tokens', async (route) => {
    if (route.request().method() !== 'POST') return route.fallback()
    bodies.push(route.request().postDataJSON())
    await route.fulfill({ status: 201, json: { secret, token: {
      id: 3, name: 'Home Assistant', role: 'viewer', role_label: 'Read only', owner_admin_id: 1, owner_username: 'operator',
      created_at: fixtureNowSeconds, expires_at: fixtureNowSeconds + 86_400 * 90, last_used_at: null,
    } } })
  })
  await page.goto('/settings?section=tokens')
  await expect(page.getByRole('heading', { level: 1, name: 'API tokens' })).toBeVisible()
  await expect(page.getByText('Expired', { exact: true }).first()).toBeVisible()

  await page.getByRole('button', { name: 'Create a token' }).focus()
  await page.keyboard.press('Enter')
  const panel = page.getByRole('dialog', { name: 'Create a token' })
  const name = panel.getByLabel('Name', { exact: true })
  await name.focus()
  await page.keyboard.type('Home Assistant')
  await expect(panel.getByRole('combobox', { name: 'Role' })).toHaveValue('viewer')
  await expectWithin(page, page.locator('.property-panel'), panel.getByRole('combobox', { name: 'Expires after' }))
  await page.keyboard.press('Enter')

  const shown = page.getByLabel('Token', { exact: true })
  await expect(shown).toHaveValue(secret)
  await expect(shown).toHaveAttribute('readonly', '')
  await expectWithin(page, page.locator('.property-panel'), shown)
  expect(bodies).toEqual([{ name: 'Home Assistant', role: 'viewer', expires_in_days: 90, assistant: false }])

  await page.getByRole('button', { name: 'I have stored the token' }).click()
  await expect(page.locator('.property-panel')).toHaveCount(0)
  expect(await page.content()).not.toContain(secret)
  expect(unexpected).toEqual([])
})

test('while a new token shows, the docked Create button and the section list ask first and the shell holds the page', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 })
  const unexpected = await installControllerFixture(page)
  const secret = 'oft_' + 'R'.repeat(43)
  await page.route('**/api/v1/tokens', async (route) => {
    if (route.request().method() !== 'POST') return route.fallback()
    await route.fulfill({ status: 201, json: { secret, token: {
      id: 3, name: 'Home Assistant', role: 'viewer', role_label: 'Read only', owner_admin_id: 1, owner_username: 'operator',
      created_at: fixtureNowSeconds, expires_at: fixtureNowSeconds + 86_400 * 90, last_used_at: null,
    } } })
  })
  await page.goto('/settings?section=tokens')
  await page.getByRole('button', { name: 'Create a token' }).click()
  await page.getByRole('complementary', { name: 'Details: Create a token' }).getByLabel('Name', { exact: true }).fill('Home Assistant')
  await page.getByRole('button', { name: 'Create token' }).click()
  const shown = page.getByLabel('Token', { exact: true })
  await expect(shown).toHaveValue(secret)
  await expect(page.getByRole('navigation', { name: 'Main navigation' })).toHaveAttribute('inert', '')

  await page.getByRole('button', { name: 'Create a token' }).click()
  await expect(page.getByRole('button', { name: 'Keep it open' })).toBeFocused()
  await expect(shown).toHaveValue(secret)
  await page.getByRole('button', { name: 'Keep it open' }).click()

  await page.getByRole('navigation', { name: 'Settings sections' }).getByRole('link', { name: 'Accounts' }).click()
  await expect(page.getByRole('button', { name: 'Keep it open' })).toBeFocused()
  await expect(page.getByRole('navigation', { name: 'Settings sections' }).getByRole('link', { name: 'API tokens' })).toHaveAttribute('aria-current', 'page')
  await page.getByRole('button', { name: 'Close and lose the token' }).click()
  await expect(page.getByRole('heading', { level: 1, name: 'Accounts' })).toBeVisible()
  await expect(page).toHaveURL(/section=accounts/)
  await expect(page.getByRole('navigation', { name: 'Main navigation' })).not.toHaveAttribute('inert', '')
  expect(await page.content()).not.toContain(secret)
  expect(unexpected).toEqual([])
})

// A split with a radio whose band is unknown, four-digit counts and a radio key of wide glyphs: the widest content
// the opt-in columns are asked to hold. Their floor is measured from what is drawn, so a saved narrower width is
// clamped up to it; and the "Band unknown" label inside the split is a whole 44 px target on a coarse pointer.
test.describe('Clients by band and Clients per radio with wide content', () => {
  const now = Math.floor(Date.now() / 1000)
  const keys = ['radio0', 'radio1', 'radio2', 'WMWMWMWMWMWMWMWM']
  const ap = {
    id: 1, name: 'Hall access point', mac: '02:00:00:00:00:01', host: '192.0.2.1', role: 'ap', functions: ['ap'],
    adopted: true, adopted_at: 1, class: null, firmware: 'OpenWrt 24.10.2', last_seen: now, poll_state: 'ready',
    status: 'online', management_mode: 'managed',
    vitals: { as_of: now, uptime_s: 3600, load1: 0.1, mem_pct: 40, clients: 4936, radio_clients: [
      { radio_key: 'radio0', band: '5g', clients: 1234 }, { radio_key: 'radio1', band: '2g', clients: 1234 },
      { radio_key: 'radio2', band: '6g', clients: 1234 }, { radio_key: 'WMWMWMWMWMWMWMWM', clients: 1234 },
    ] },
  }
  async function install(page: Page, widths: Record<string, number> | null, fleet: Array<typeof ap> = [ap]) {
    await installControllerFixture(page)
    await page.route('**/api/v1/devices', (route) => route.fulfill({ json: { devices: fleet } }))
    await page.route('**/api/v1/devices/trends', (route) => route.fulfill({ json: {
      from: now * 1000 - 900_000, to: now * 1000, bucket_ms: 300_000, resolution: '5m',
      devices: [{ device_id: 1, kind: 'device_clients', key: null, unit: 'stations', values: [1, 2, 3], as_of: now * 1000,
        radios: keys.map((radio_key) => ({ radio_key, values: [1, 2, 3], as_of: now * 1000 })) }],
    } }))
    await page.addInitScript((saved) => localStorage.setItem('oonfee.columns.devices', JSON.stringify({
      hidden: [], order: [], shown: ['bands', 'radioTrends'], ...(saved ? { widths: saved } : {}),
    })), widths)
    await page.goto('/devices')
  }
  const row = (page: Page) => page.locator('tr[data-row]', { hasText: 'Hall access point' })

  test('a saved narrower width is clamped up to the widest split and sparkline row drawn', async ({ page }) => {
    await page.setViewportSize({ width: 1440, height: 900 })
    await install(page, { bands: 140, radioTrends: 160 })
    await expect(row(page).locator('.radio-trend')).toHaveCount(4)
    const fits = () => row(page).evaluate((tr) => [...tr.querySelectorAll<HTMLElement>('.band-counts, .radio-trends')].map((content) => {
      const cell = content.closest('td')!
      const style = getComputedStyle(cell)
      const inner = cell.clientWidth - parseFloat(style.paddingLeft) - parseFloat(style.paddingRight)
      return Math.max(content.getBoundingClientRect().width, content.scrollWidth) <= inner + 0.5
    }))
    await expect.poll(fits).toEqual([true, true])
  })

  // Over the windowing limit, the wide AP is not drawn until the grid scrolls to it, and scrolling mounts its row
  // without re-rendering the screen: the floor must still grow to it, and stay while it is on screen.
  test('a wide row first drawn by scrolling a windowed fleet is not clipped', async ({ page }) => {
    await page.setViewportSize({ width: 1440, height: 900 })
    const plain = Array.from({ length: 199 }, (_, i) => ({
      ...ap, id: 100 + i, name: `AP ${String(i).padStart(3, '0')}`, mac: `02:00:00:00:01:${(i % 256).toString(16).padStart(2, '0')}`,
      vitals: { ...ap.vitals, clients: 3, radio_clients: [{ radio_key: 'radio0', band: '5g', clients: 3 }] },
    }))
    // Listed last, the wide AP is outside the first window of drawn rows.
    await install(page, { bands: 140, radioTrends: 160 }, [...plain, { ...ap, name: 'Zeta access point' }])
    await expect(page.locator('.dg[data-virtual]')).toHaveCount(1)
    const wide = page.locator('tr[data-row]', { hasText: 'Zeta access point' })
    await expect(wide).toHaveCount(0)
    await page.locator('.dg-scroll').evaluate((el) => { el.scrollTop = el.scrollHeight })
    await expect(wide.locator('.radio-trend')).toHaveCount(4)
    const fits = () => wide.evaluate((tr) => [...tr.querySelectorAll<HTMLElement>('.band-counts, .radio-trends')].map((content) => {
      const cell = content.closest('td')!
      const style = getComputedStyle(cell)
      const inner = cell.clientWidth - parseFloat(style.paddingLeft) - parseFloat(style.paddingRight)
      return Math.max(content.getBoundingClientRect().width, content.scrollWidth) <= inner + 0.5
    }))
    await expect.poll(fits).toEqual([true, true])
  })

  test.describe('on a coarse pointer', () => {
    test.use({ viewport: { width: 1440, height: 900 }, hasTouch: true, isMobile: true })

    test('the "Band unknown" label inside the split is a whole 44 px target', async ({ page }) => {
      await install(page, null)
      expect(await page.evaluate(() => matchMedia('(pointer: coarse)').matches)).toBe(true)
      const label = row(page).locator('.band-counts')
        .getByRole('button', { name: /^Band unknown: The radio's band couldn't be established/ })
      await expect(label).toBeVisible()
      expect(await label.evaluate((button) => {
        const rect = button.getBoundingClientRect()
        const x = rect.left + rect.width / 2, y = rect.top + rect.height / 2
        const hit = (dx: number, dy: number) => document.elementFromPoint(x + dx, y + dy)?.closest('button') === button
        return [hit(-20, -20), hit(20, -20), hit(-20, 20), hit(20, 20)]
      })).toEqual([true, true, true, true])
    })
  })
})

// Roaming rows wrap (whole flag pairs stay together), so they differ in height. Over the windowing limit the grid must
// size and place its window from every row's own height, from the first paint: without a warm-up pass, the scroll
// height is the same wherever the grid is scrolled (the thumb does not jump), the drawn rows cover the box, and the
// last SSID ends where the scroll does; and the same after a refresh that rewraps rows nobody has scrolled to, and
// after a resize. A page key moves by a box of measured rows, and a link to an SSID far down the list shows its row.
test('the windowed roaming table measures its wrapping rows', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 })
  // The real clock keeps running; only the report's 30 s refresh is brought forward.
  await page.clock.install()
  await installControllerFixture(page)
  const flags = (f: 'on' | 'unknown') => ({ r: f, k: f, v: f })
  const split = { r: 1, k: 1, v: 1, of: 2 }
  const whole = { r: 1, k: 1, v: 1, of: 1 }
  const ssids = Array.from({ length: 200 }, (_, i) => ({
    wlan_id: i + 1, ssid: `SSID ${String(i).padStart(3, '0')}`,
    // "on 1/2" pairs take a line each in Desired; plain "on" pairs share lines. Tall rows first and short ones
    // after, so a height taken from the first drawn row is wrong for the end of the list.
    desired: flags('on'), desired_tally: i < 100 ? split : whole,
    read_back: flags('on'), read_back_tally: whole, runtime: flags('unknown'), runtime_tally: whole,
    drift: 'no', drift_count: 0, aps: [],
  }))
  let served = ssids
  await page.route('**/api/v1/site/roaming-status', (route) => route.fulfill({ json: { ssids: served, skipped: [] } }))
  await page.goto('/settings?section=wireless')
  const grid = page.locator('.dg:has([data-roam-ssid])')
  await expect(grid).toHaveAttribute('data-virtual', 'true')
  const scroller = grid.locator('.dg-scroll')
  const settle = () => page.evaluate(() => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done))))
  const read = () => scroller.evaluate((el) => {
    const box = el.getBoundingClientRect()
    const header = el.querySelector('thead')?.getBoundingClientRect().height ?? 0
    const drawn = [...el.querySelectorAll<HTMLElement>('tr[data-row]')]
    const first = drawn[0].getBoundingClientRect()
    const last = drawn[drawn.length - 1].getBoundingClientRect()
    return {
      height: el.scrollHeight,
      covered: first.top <= box.top + header + 1 && last.bottom >= box.bottom - 1,
      lastIndex: Number(drawn[drawn.length - 1].dataset.index),
      lastBottom: Math.round(last.bottom - box.bottom),
    }
  })
  const steady = async (label: string) => {
    await scroller.evaluate((el) => { el.scrollTop = 0 })
    await settle()
    const atTop = await read()
    for (const fraction of [0.5, 1]) {
      await scroller.evaluate((el, f) => { el.scrollTop = (el.scrollHeight - el.clientHeight) * f }, fraction)
      await settle()
      const at = await read()
      expect(Math.abs(at.height - atTop.height), `${label}: scroll height at ${fraction} vs top`).toBeLessThanOrEqual(1)
      expect(at.covered, `${label}: rows cover the box at ${fraction}`).toBe(true)
      if (fraction === 1) {
        expect(at.lastIndex).toBe(ssids.length - 1)
        expect(Math.abs(at.lastBottom), `${label}: the last row ends where the scroll does`).toBeLessThanOrEqual(1)
      }
    }
  }
  // The first pass, straight after load: no row has been scrolled into view yet.
  await steady('first pass')
  const rowHeight = (index: number) => scroller.locator(`tr[data-index="${index}"]`)
    .evaluate((tr) => Math.round(tr.getBoundingClientRect().height))
  // The short rows are shorter where the plain "on" pairs fit on shared lines. In a wider system font (WebKit on
  // a Linux runner) they wrap to the same height as the tall rows, and the measurements above still have to hold.
  const shortRow = await rowHeight(199)
  const tallRow = await scroller.evaluate((el) => { el.scrollTop = 0 }).then(settle).then(() => rowHeight(0))
  expect(shortRow).toBeLessThanOrEqual(tallRow)
  // False only where the font wraps both kinds of row alike. Chromium on the same runner still has mixed heights.
  const mixedHeights = shortRow < tallRow

  // A page key from the last row moves the focus by about a box of the short rows, not by a count taken from a tall
  // one, and back. The move is in body offsets: the row's place in the box and the grid's own scroll together.
  await scroller.locator('tr[data-row]').first().focus()
  await page.keyboard.press('End')
  await settle()
  const box = await scroller.evaluate((el) => el.clientHeight - (el.querySelector('thead')?.getBoundingClientRect().height ?? 0))
  const offset = () => page.locator('tr[data-row]:focus').evaluate((tr) =>
    tr.getBoundingClientRect().top + tr.closest('.dg-scroll')!.scrollTop)
  for (const key of ['PageUp', 'PageDown']) {
    const before = await offset()
    const index = Number(await page.locator('tr[data-row]:focus').getAttribute('data-index'))
    await page.keyboard.press(key)
    await settle()
    const focused = page.locator('tr[data-row]:focus')
    const moved = Math.abs(await offset() - before)
    const now = Number(await focused.getAttribute('data-index'))
    expect(key === 'PageUp' ? now < index : now > index, `${key} moved the focus from ${index} to ${now}`).toBe(true)
    // The span is the box less one row; measured, the move falls between that less a few rows and the box itself.
    const rowNow = await focused.evaluate((tr) => tr.getBoundingClientRect().height)
    expect(moved, `${key} moved ${moved} px in a ${box} px box`).toBeGreaterThan(box - 3 * rowNow)
    expect(moved).toBeLessThanOrEqual(box)
  }

  // A refresh hands over the same SSIDs with the last fifty now split, so taller, while none of them is on screen:
  // the grid measures them again before it paints rather than keep the heights it had for them.
  served = ssids.map((s, i) => (i >= 150 ? { ...s, desired_tally: split } : s))
  await scroller.evaluate((el) => { el.scrollTop = 0 })
  await settle()
  const heightBefore = await scroller.evaluate((el) => el.scrollHeight)
  await page.clock.fastForward(30_000)
  if (mixedHeights) await expect.poll(() => scroller.evaluate((el) => el.scrollHeight)).toBeGreaterThan(heightBefore)
  else await settle()
  await steady('after a refresh')

  // A narrower window rewraps the rows: the grid measures them again before it paints.
  await page.setViewportSize({ width: 1080, height: 900 })
  await expect(grid).toHaveAttribute('data-virtual', 'true')
  await settle()
  await steady('after a resize')

  // A link to an SSID far down the list scrolls its row into the box.
  await page.goto('/settings?section=wireless&roam=180')
  const target = scroller.locator('tr[data-index="179"]')
  await expect(target).toHaveAttribute('aria-current', 'true')
  await expect(target).toBeVisible()
  expect(await target.evaluate((tr) => {
    const box = tr.closest('.dg-scroll')!.getBoundingClientRect()
    const row = tr.getBoundingClientRect()
    return row.top >= box.top - 1 && row.bottom <= box.bottom + 1
  })).toBe(true)
})

// The roaming table turns into a list only when its default column widths do not fit. A column widened past the room
// left, by dragging its handle or by Alt+Right, keeps the table and scrolls it sideways: the handle being dragged and
// the header being widened stay, so the column can be narrowed again.
test('1080px widening a roaming column past the room keeps the table and its resize handle', async ({ page }) => {
  await page.setViewportSize({ width: 1080, height: 900 })
  await installControllerFixture(page)
  const whole = { r: 1, k: 1, v: 1, of: 1 }
  const on = { r: 'on', k: 'on', v: 'on' }
  const ssids = Array.from({ length: 3 }, (_, i) => ({
    wlan_id: i + 1, ssid: `SSID ${i}`, desired: on, desired_tally: whole, read_back: on, read_back_tally: whole,
    runtime: on, runtime_tally: whole, drift: 'no', drift_count: 0, aps: [],
  }))
  await page.route('**/api/v1/site/roaming-status', (route) => route.fulfill({ json: { ssids, skipped: [] } }))
  await page.goto('/settings?section=wireless')
  const grid = page.locator('.dg:has([data-roam-ssid])')
  await expect(grid).toHaveAttribute('data-mode', 'table')
  const header = grid.getByRole('columnheader').nth(1)
  const width = async () => (await header.boundingBox())!.width
  const start = await width()
  const handle = header.locator('.dg-resize')
  const h = (await handle.boundingBox())!
  await page.mouse.move(h.x + h.width / 2, h.y + h.height / 2)
  await page.mouse.down()
  for (let dx = 100; dx <= 900; dx += 100) {
    await page.mouse.move(h.x + h.width / 2 + dx, h.y + h.height / 2)
    await expect(grid).toHaveAttribute('data-mode', 'table')
    await expect(handle).toBeAttached()
  }
  await page.mouse.up()
  const dragged = await width()
  expect(dragged).toBeGreaterThan(start + 400)
  await expect(grid).toHaveAttribute('data-mode', 'table')
  expect(await grid.locator('.dg-scroll').evaluate((el) => el.scrollWidth - el.clientWidth)).toBeGreaterThan(100)
  // The keyboard: wider still, then back, with focus kept on the header throughout.
  const target = header.locator('[data-th]')
  await target.focus()
  for (let i = 0; i < 10; i++) await page.keyboard.press('Alt+ArrowRight')
  await expect.poll(width).toBeCloseTo(dragged + 160, 0)
  await expect(grid).toHaveAttribute('data-mode', 'table')
  await expect(target).toBeFocused()
  for (let i = 0; i < 10; i++) await page.keyboard.press('Alt+ArrowLeft')
  await expect.poll(width).toBeCloseTo(dragged, 0)
  await expect(target).toBeFocused()
  expect((await readOverflow(page)).document).toBeLessThanOrEqual(1)
})
