import controllerAPISource from '../lib/api.ts?raw'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { api, ApiError } from './api'
import { isDemo } from './mode'
import { Live } from './live'
import { registerControllerApp } from './pwa'
import { clients, demoCabling, demoMAC, demoNow, demoSeconds, devices, series, switchPortsReport, topology } from './fixtures'

const request = vi.fn(() => { throw new Error('Network use is forbidden in the isolated demo') })
beforeEach(() => {
  request.mockClear()
  vi.stubGlobal('fetch', request)
  vi.stubGlobal('WebSocket', request)
  vi.stubGlobal('EventSource', request)
})
afterEach(() => {
  expect(request).not.toHaveBeenCalled()
  vi.unstubAllGlobals()
})

describe('isolated demo', () => {
  it('works out its cable check by the controller\'s rules: the faulty cable moves only to the free port with exactly its VLANs, and no link but a measured one is judged', async () => {
    // The plain rack read carries no cable check at all; only the opted-in read does.
    expect(await api.rack()).not.toHaveProperty('proposals')
    const { proposals } = await api.rackWithProposals()
    // lan13 is the one other port that reads as free, and it carries exactly lan8's VLANs and untagged VLAN.
    expect(proposals.moves.map((item) => [item.child_id, item.from_port, item.to_port])).toEqual([['device:12', 'lan8', 'lan13']])
    expect(proposals.left_out).toEqual([])
    expect(proposals.moves[0].reasons.join(' ')).toMatch(/half duplex.*firing/)
    expect(proposals.not_considered.map((item) => [item.child_id, item.why]).sort()).toEqual([['device:10', 'inferred'], ['device:11', 'ambiguous']])
    expect(proposals.checked).toBe(2)
    expect(proposals.valid_until).toBeGreaterThan(proposals.at)
  })

  it('withholds the move when a link named the free-looking port in the last 24 hours', () => {
    const move = demoCabling().moves[0]
    const hour = 3_600_000
    const view = demoCabling({ extraLinks: [{ parent: move.parent_id, child: 'device:99', port: move.to_port, medium: 'wired',
      confidence: 'inferred', start: demoNow - 5 * hour, end: demoNow - 4 * hour }] })
    expect(view.moves).toEqual([])
    expect(view.left_out.map((item) => [item.child_id, item.why])).toEqual([[move.child_id, 'no_free_port']])
    // An Internet uplink names the child's own port: one on the switch's lan13 in the last day holds it too.
    const uplink = demoCabling({ extraLinks: [{ parent: 'synthetic:internet', child: move.parent_id, port: move.to_port, medium: 'uplink',
      confidence: 'measured', start: demoNow - 5 * hour, end: demoNow - 4 * hour }] })
    expect(uplink.moves).toEqual([])
  })

  it('gives one free port to one move only, and says which move took it', () => {
    const base = demoCabling()
    const move = base.moves[0]
    // A second faulty measured cable on the same switch, on lan20, from another racked device.
    const map = topology()
    const first = map.edges.find((edge) => Number(edge.id) === move.edge_id)!
    map.edges = [...map.edges, { ...first, id: '9001', child_id: 'device:10', parent_port: 'lan20' }]
    const ports = (id: number) => {
      const res = switchPortsReport(id)
      if (`device:${id}` !== move.parent_id) return res
      const faulty = res.ports.find((p) => p.interface === move.from_port)!
      return { ...res, ports: [...res.ports, { ...faulty, key: 'lan20', name: 'lan20', interface: 'lan20' }] }
    }
    const view = demoCabling({ map, ports })
    expect(view.moves.map((item) => [item.from_port, item.to_port])).toEqual([[move.from_port, move.to_port]])
    expect(view.left_out.map((item) => [item.port, item.why])).toEqual([['lan20', 'no_free_port']])
    expect(view.left_out[0].detail).toBe(`The eligible port ${move.to_port} is already the suggested destination for the cable on ${move.from_port}.`)
  })

  it('applies the controller\u2019s usage vetoes: unread port rules, an unread connection state, an unnamed wired port', () => {
    const move = demoCabling().moves[0]
    const withPorts = (change: (res: ReturnType<typeof switchPortsReport>) => ReturnType<typeof switchPortsReport>) =>
      (id: number) => `device:${id}` === move.parent_id ? change(switchPortsReport(id)) : switchPortsReport(id)
    const rules = demoCabling({ ports: withPorts((res) => ({ ...res, alerts_reason: 'The port rules could not be read' })) })
    expect(rules.left_out.map((item) => item.why)).toEqual(['usage_unknown'])
    const unread = demoCabling({ ports: withPorts((res) => ({ ...res, ports: res.ports.map((p) =>
      p.interface === move.to_port ? { ...p, connected_reason: 'The forwarding table was not read.' } : p) })) })
    expect(unread.moves.map((item) => item.to_port)).not.toContain(move.to_port)
    const map = topology()
    const first = map.edges.find((edge) => Number(edge.id) === move.edge_id)!
    map.edges = [...map.edges, { ...first, id: '9002', child_id: 'client:02:00:00:00:00:99', parent_port: undefined }]
    expect(demoCabling({ map }).left_out.map((item) => item.why)).toEqual(['usage_unknown'])
    // An ended wired link in the last day that named no port withholds the move too; a wireless one, or one older than
    // the day, does not.
    const hour = 3_600_000
    const unnamed = (medium: 'wired' | 'wireless', end: number) => demoCabling({ extraLinks: [{ parent: move.parent_id,
      child: 'client:02:00:00:00:00:98', port: '', medium, confidence: 'inferred', start: end - hour, end }] })
    expect(unnamed('wired', demoNow - 5 * hour).left_out.map((item) => item.why)).toEqual(['usage_unknown'])
    expect(unnamed('wireless', demoNow - 5 * hour).moves.map((item) => item.to_port)).toEqual([move.to_port])
    expect(unnamed('wired', demoNow - 25 * hour).moves.map((item) => item.to_port)).toEqual([move.to_port])
  })

  it('supplies populated read-only workspaces without network calls or shared mutable responses', async () => {
    expect(isDemo).toBe(true)
    expect(await api.setupState()).toEqual({ needs_setup: false })
    expect((await api.session()).role).toBe('viewer')
    // Checking for a release is a controller POST, refused like every write.
    await expect(api.checkUpdates()).rejects.toMatchObject({ status: 403, writeState: 'none' })
    const results = await Promise.all([
      api.dashboard(), api.devices(), api.device(1), api.deviceSeries(1), api.clients(), api.radios(), api.alerts(), api.firmware(),
      api.site(), api.account(), api.accountSessions(), api.events(), api.policies(), api.lastNeighbours(), api.meshHealth(), api.roamingStatus(),
      api.restoreSuppression(), api.diagnostics(), api.backups(), api.restores(), api.scanPlan(), api.speedTests(),
      api.adguard(), api.updates(),
    ])
    // Every screen reads the same fleet: counts agree between endpoints.
    expect(results[0].devices.total).toBe(results[1].devices.length)
    expect(results[4].total).toBe(clients.length)
    expect(results[5].devices).toHaveLength(devices.filter((device) => device.functions?.includes('ap')).length)
    expect(results[7].installation.enabled).toBe(false)
    expect(results[7].devices.map((device) => device.device_id)).toEqual(devices.map((device) => device.id))
    // The one policy master feeds both endpoints, as on the controller, so Policy's tabs never disagree.
    expect(results[8].policies).toEqual(results[12].rows)
    expect(results[8].policy_capabilities).toEqual(results[12].capabilities)
    expect(results[10].sessions.filter((item) => item.current)).toHaveLength(1)
    // A saved connection says a password exists but never carries one.
    expect(results.at(-2)).not.toHaveProperty('password')
    // The update plan is never ready, so the demo can never offer an update it cannot perform.
    expect(results.at(-1)).toMatchObject({ install_kind: 'binary', install: { ready: false } })
    results[1].devices[0].name = 'Changed only in caller memory'
    expect((await api.devices()).devices[0].name).toBe('Studio gateway')
  })

  it('refuses every unsupported production method, including present and future mutations', async () => {
    const source = controllerAPISource.split('export const api = {')[1]
    const methods = [...source.matchAll(/^  (\w+):/gm)].map((match) => match[1])
    const supported = new Set(Object.keys(api))
    // Pinned: a new reader has to be added here on purpose, so a writer cannot slip into the allowlist unnoticed.
    expect([...supported].sort()).toEqual(['account', 'accountSessions', 'adguard', 'adguardHistory', 'alerts', 'backups', 'clientObservability',
      'clientReport', 'clients', 'dashboard', 'device', 'deviceSeries', 'deviceTrends', 'devices', 'diagnostics', 'eventDetail', 'events', 'firmware',
      'lastNeighbours', 'meshHealth', 'mqtt', 'policies', 'rack', 'rackWithProposals', 'radios', 'restoreSuppression', 'restores', 'roamReport', 'roamingStatus', 'routerReport',
      'scanPlan', 'session', 'setupState', 'signalMatrix', 'site', 'snmp', 'speedTests', 'stats', 'steeringStatus', 'switchPorts', 'topology', 'topologyHistory', 'topologyLayout',
      'updates', 'wifiQuality', 'wireGuardPeers', 'wlan'])
    const denied = methods.filter((name) => !supported.has(name))
    expect(denied).toEqual(expect.arrayContaining(['setup', 'login', 'logout', 'adopt', 'scan', 'scanRadio', 'startSpeedTest', 'checkFirmware', 'applySite', 'uploadRestore', 'saveAlertRule', 'saveAdguard', 'deleteAdguard', 'checkAdguard', 'checkWireGuard', 'addSnmp', 'saveSnmp', 'deleteSnmp', 'setPortOrder', 'setStickyThreshold', 'setWireGuardPeerSetting']))
    for (const name of [...denied, 'futureMutation']) {
      const method = (api as unknown as Record<string, (...args: unknown[]) => unknown>)[name]
      if (name === 'backupDownloadURL') expect(() => method('example')).toThrow(ApiError)
      else await expect(method('example')).rejects.toMatchObject({ status: 403, writeState: 'none' })
    }
    expect(methods.length).toBeGreaterThan(90)
  })

  it('never opens a live channel or schedules reconnections', () => {
    vi.useFakeTimers()
    try {
      const live = new Live()
      const state = vi.fn()
      live.onState = state
      live.connect()
      const unwatch = live.watch(1)
      const off = live.on(() => {})
      unwatch(); off(); live.close()
      expect(state).toHaveBeenCalledWith(false)
      expect(vi.getTimerCount()).toBe(0)
    } finally { vi.useRealTimers() }
  })

  it('never registers the controller service worker', () => {
    vi.stubGlobal('navigator', { serviceWorker: { register: request } })
    registerControllerApp()
    expect(request).not.toHaveBeenCalled()
  })

  it('returns deterministic, bounded, source-specific series with explicit gaps', async () => {
    const from = demoSeconds - 7 * 86_400
    const first = series('iface_rx_bps', 1, 'wan', from, demoSeconds)
    expect(first).toEqual(series('iface_rx_bps', 1, 'wan', from, demoSeconds))
    expect(first.points.length).toBeLessThan(2016)
    expect(first.points.length).toBeGreaterThan(1900)
    expect(first.points.every((point) => point.ts >= from && point.ts + 300 <= demoSeconds && point.min <= point.avg && point.max >= point.avg)).toBe(true)
    const longer = series('iface_rx_bps', 1, 'wan', demoSeconds - 31 * 86_400, demoSeconds)
    expect(longer.resolution).toBe('1h')
    expect(longer.points.length).toBeLessThanOrEqual(744)
    await expect(api.stats('iface_rx_bps', 99, 'wan', from, demoSeconds)).rejects.toThrow(/source/)
    // A known kind with a key never stored answers empty, as the controller does.
    expect((await api.stats('iface_rx_bps', 1, 'other', from, demoSeconds)).points).toEqual([])
    await expect(api.stats('unknown', 1, '', from, demoSeconds)).rejects.toThrow(/source/)
    for (const [start, end] of [[NaN, demoSeconds], [from, Infinity], [from, from], [demoSeconds - 32 * 86_400, demoSeconds]]) {
      await expect(api.stats('iface_rx_bps', 1, 'wan', start, end)).rejects.toThrow(/ranges/)
    }
  })

  it('gives every device its last polled vitals, with unknown and older values visible, and a 24 h trend with a real gap', async () => {
    const { devices: list } = await api.devices()
    const byName = new Map(list.map((device) => [device.name, device]))
    expect(list.every((device) => device.vitals && device.vitals.as_of <= demoSeconds && (device.vitals.uptime_s ?? 0) > 0)).toBe(true)
    expect(list.some((device) => device.vitals?.mem_pct === null)).toBe(true)
    const ap = list.filter((device) => device.functions?.includes('ap'))
    expect(ap.some((device) => device.vitals?.clients === null)).toBe(true)
    expect(ap.some((device) => (device.vitals?.clients ?? 0) > 0)).toBe(true)
    const offline = byName.get('Lab switch')!
    expect(offline.status).toBe('offline')
    expect(offline.vitals!.as_of).toBe(offline.last_seen)
    expect(demoSeconds - offline.vitals!.as_of).toBeGreaterThan(3600)
    for (const device of list.filter((item) => item.status === 'online')) expect(demoSeconds - device.vitals!.as_of).toBeLessThan(120)
    expect((await api.dashboard()).devices).toMatchObject({ total: list.length,
      online: list.filter((device) => device.status === 'online').length, offline: list.filter((device) => device.status === 'offline').length })

    const trends = await api.deviceTrends()
    expect(trends.to - trends.from).toBe(24 * 3600_000)
    expect(trends.resolution).toBe('5m')
    expect(trends.devices.map((trend) => trend.device_id)).toEqual(list.map((device) => device.id))
    const drawn = trends.devices.filter((trend) => trend.kind !== null)
    expect(drawn.every((trend) => trend.kind === 'iface_rx_bps' || trend.kind === 'device_clients')).toBe(true)
    for (const trend of drawn) {
      expect(trend.values).toHaveLength(288)
      expect(trend.values.some((value) => value === null)).toBe(true)
      expect(trend.values.filter((value) => value !== null).every((value) => value! >= 0)).toBe(true)
      // A paused device's whole window can be empty: then nothing is the newest bucket.
      const newest = Math.max(...trend.values.map((value, index) => (value === null ? -1 : index)))
      expect(trend.as_of).toBe(newest < 0 ? null : trends.from + (newest + 1) * trends.bucket_ms)
    }
    const switchTrend = trends.devices.find((trend) => trend.device_id === 4)!
    expect(switchTrend).toMatchObject({ kind: null, values: [], as_of: null })
    expect(switchTrend.reason).toBeTruthy()
    expect(trends).toEqual(await api.deviceTrends())
  })

  it('filters and pages clients with counts over matching data rather than a single page', async () => {
    const filtered = await api.clients({ presence: 'online', connection: 'wireless', scope: 'local', limit: 2, offset: 2 })
    const matching = clients.filter((client) => client.online && client.connection === 'wireless' && client.scope === 'local')
    expect(filtered.total).toBe(matching.length)
    expect(filtered.clients).toEqual(matching.slice(2, 4))
    // Each facet counts over the other filters, so offline here means offline, wireless and local.
    const offline = clients.filter((client) => !client.online).length
    const offlineMatching = clients.filter((client) => !client.online && client.connection === 'wireless' && client.scope === 'local').length
    expect(filtered.facets.presence).toContainEqual({ value: 'offline', count: offlineMatching })
    expect((await api.clients({ presence: 'offline' })).clients).toHaveLength(offline)
    expect((await api.clients({ offset: clients.length })).clients).toEqual([])
    await expect(api.clients({ limit: -1 })).rejects.toThrow(/bounds/)
    await expect(api.clients({ offset: Infinity })).rejects.toThrow(/bounds/)
    await expect(api.clients({ scope: 'anything' })).rejects.toThrow(/filter/)
  })

  it('keeps topology references coherent, and history to the links that overlapped the window', async () => {
    const snapshot = await api.topology()
    const ids = new Set(snapshot.nodes.map((node) => node.id))
    expect(snapshot.edges.every((edge) => ids.has(edge.parent_id) && ids.has(edge.child_id) && edge.valid_to == null)).toBe(true)
    expect(snapshot.nodes.filter((node) => node.kind === 'device')).toHaveLength(devices.length)
    // The offline Lab switch and the paused Gallery access point are last known now, not present.
    expect(snapshot.edges.some((edge) => edge.child_id === 'device:4' || edge.child_id === 'device:9')).toBe(false)
    expect(snapshot.last_known_edges!.map((edge) => edge.child_id)).toEqual(expect.arrayContaining(['device:4', 'device:9']))
    expect(snapshot.last_known_edges!.every((edge) => edge.valid_to! <= snapshot.at && ids.has(edge.parent_id))).toBe(true)
    // Each child has one present link: a roam ends one association before the next begins.
    const children = snapshot.edges.map((edge) => edge.child_id)
    expect(new Set(children).size).toBe(children.length)
    for (const [from, to] of [[demoNow - 24 * 3600_000, demoNow], [demoNow - 3600_000, demoNow], [demoNow - 31 * 86_400_000, demoNow - 30 * 86_400_000]]) {
      const historic = await api.topologyHistory(from, to)
      for (const edge of historic.edges) {
        expect(edge.valid_from).toBeLessThan(to)
        if (edge.valid_to != null) expect(edge.valid_to).toBeGreaterThan(from)
      }
    }
    // The Lab switch went silent three hours ago: inside a 24 h replay its uplink ends exactly when it last answered,
    // as the Devices list reports it.
    const day = await api.topologyHistory(demoNow - 24 * 3600_000, demoNow)
    expect(day.edges.find((edge) => edge.child_id === 'device:4')?.valid_to).toBe(devices[3].last_seen! * 1000)
    await expect(api.topologyHistory(demoNow - 32 * 86_400_000, demoNow)).rejects.toThrow(/ranges/)
  })

  it('uses only synthetic locally administered identities and documentation IPs', () => {
    for (const item of [...devices, ...clients]) expect(item.mac).toMatch(/^02:00:5e:10:[0-9a-f]{2}:[0-9a-f]{2}$/)
    for (const device of devices) expect(device.host).toMatch(/^192\.0\.2\.\d+$/)
    // The studio network is 192.0.2.0/24 and the guest network 198.51.100.0/25, both documentation ranges.
    for (const client of clients) expect(client.ipv4).toMatch(client.group === 'Guests' ? /^198\.51\.100\.([0-9]|[1-9][0-9]|1[01][0-9]|12[0-7])$/ : /^192\.0\.2\.\d+$/)
    const macs = [...devices, ...clients].map((item) => item.mac)
    const addresses = [...devices.map((device) => device.host), ...clients.map((client) => client.ipv4)]
    expect(new Set(macs).size).toBe(macs.length)
    expect(new Set(addresses).size).toBe(addresses.length)
    expect(demoMAC(42)).toBe('02:00:5e:10:00:2a')
  })

  it('does not manufacture AP evidence for unassociated or offline clients', async () => {
    const offline = clients[7]
    const detail = await api.clientObservability(offline.mac, demoNow - 6 * 3600_000, demoNow)
    expect(detail.ap_device_at.every((id) => id === null)).toBe(true)
    expect(detail.metrics.every((metric) => metric.values.every((value) => value === null))).toBe(true)
    expect(detail.paths[0].complete).toBe(false)
    const associated = await api.clientObservability(clients[0].mac, demoNow - 6 * 3600_000, demoNow)
    expect(associated.metrics[0].values.every((value) => typeof value === 'number')).toBe(true)
  })

  it('tells one story across screens: paths, roams, logs, neighbour counts and totals agree', async () => {
    // Every client path climbs the topology map's own links, hop by hop.
    const snapshot = await api.topology()
    const linked = new Set(snapshot.edges.map((edge) => `${edge.child_id}>${edge.parent_id}`))
    for (const client of clients.filter((item) => item.online && item.connection === 'wireless')) {
      const detail = await api.clientObservability(client.mac, demoNow - 3600_000, demoNow)
      const nodes = detail.paths[0].paths[0].node_ids
      for (let n = 0; n < nodes.length - 1; n++) expect(linked.has(`${nodes[n]}>${nodes[n + 1]}`)).toBe(true)
      // Signal only where the client list has one.
      if (client.signal == null) expect(detail.metrics[0].values.every((value) => value === null)).toBe(true)
    }
    // Each roaming client's newest roam ends on the access point it is on now.
    const roams = (await api.roamReport(demoSeconds - 7 * 86_400, demoSeconds)).roams
    const newest = new Map<string, number>()
    for (const roam of roams) if (!newest.has(roam.client_mac)) newest.set(roam.client_mac, roam.to_device_id)
    for (const client of clients.filter((item) => item.online && newest.has(item.mac))) expect(newest.get(client.mac)).toBe(client.device_id)
    // An audit row opens as the row that was listed; the general log carries no audit rows.
    const audit = (await api.events({ scope: 'audit' })).events ?? []
    expect(audit.length).toBeGreaterThan(0)
    for (const row of audit) expect(await api.eventDetail(row.ID)).toEqual(row)
    expect(((await api.events({ limit: 500 })).events ?? []).some((row) => row.Category === 'audit')).toBe(false)
    // Neighbour totals count BSSes, as the API does.
    const neighbours = (await api.lastNeighbours()).result!
    const bsses = neighbours.devices.flatMap((device) => device.bsses ?? [])
    expect(neighbours.updated + neighbours.unchanged).toBe(bsses.length)
    // The dashboard's wireless figure is the clients list's, and it says which access point left it short.
    const dash = await api.dashboard()
    expect(dash.wireless_clients).toBe(clients.filter((item) => item.online && item.connection === 'wireless').length)
    expect(dash.wireless_clients_complete).toBe(false)
  })

  it('honors abort signals without starting any transport', async () => {
    const controller = new AbortController()
    const pending = api.dashboard(controller.signal)
    controller.abort()
    await expect(pending).rejects.toMatchObject({ name: 'AbortError' })
  })
})
