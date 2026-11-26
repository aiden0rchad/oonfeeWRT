import type {
  Client, ClientReport, ClientReportRow, Dashboard, DashboardAccessPoint, DashboardMetric, Device, DeviceDetail, DeviceTrend, DeviceTrends, DeviceVitals, EventRow, InferredType,
  PolicyCapability, PolicyMaster, PolicyRow, PolicySet, RadioChannelAnalysis, RadiosResponse, RadioScanBSS, ReportFigure, RoamPair, RoamReport, RoamRow, RouterReport, Series, Site, SpeedTestCollection,
  RoamingAP, RoamingStatusResult, SteeringNode, SteeringStatusResult, TopologyEdge, TopologySnapshot, WiFiQuality, WiFiQualityRadio,
} from '../lib/api'
import demoScans from './radioScans.json'
import type { AlertResponse } from '../lib/alerts'

// Original synthetic fixtures. No captured controller responses or identities.
// Locally administered MAC addresses and RFC 5737 documentation networks only.
export const demoNow = Math.floor(Date.now() / 300_000) * 300_000
export const demoSeconds = demoNow / 1000
const day = 86_400
export const demoMAC = (id: number) => `02:00:5e:10:00:${id.toString(16).padStart(2, '0')}`

const clientNames = ['Design laptop', 'Desk workstation', 'Prototype lab', 'Guest tablet', 'Meeting display', 'Studio printer', 'Media bridge', 'Archived test phone']
/** Each associated client's band. Meeting display is heard on two BSSes of its access point at once, so, as the controller does,
 *  it carries no band and no RF reading: the association is ambiguous. */
const clientBands: Array<Client['band']> = ['5g', '5g', '2g', '2g']
/** What the controller's classifier answers for each name. Every demo MAC is locally administered, so no vendor is ever
 *  read: a guess here can only come from a hostname rule, and a name no rule matches is unknown for that reason. */
const laptopRule = 'name has the word "laptop", "desktop", "notebook", "workstation" or "pc"'
const unmatched: InferredType = { kind: 'unknown', evidence: 'none', unknown_reason: 'locally_administered' }
const clientTypes: InferredType[] = [
  { kind: 'computer', evidence: 'hostname_rule', rule: laptopRule },
  { kind: 'computer', evidence: 'hostname_rule', rule: laptopRule },
  unmatched,
  { kind: 'tablet', evidence: 'hostname_rule', rule: 'name has the word "tablet"' },
  unmatched,
  { kind: 'printer', evidence: 'hostname_rule', rule: 'name has the word "printer"' },
  unmatched,
  { kind: 'phone', evidence: 'hostname_rule', rule: 'name has the word "phone"' },
]
export const clients: Client[] = clientNames.map((name, index) => ({
  mac: demoMAC(index + 32), name, ipv4: `192.0.2.${index + 40}`, first_seen: demoSeconds - (index + 2) * day,
  last_seen: demoSeconds - (index === 7 ? 4 * 3600 : 0), blocked: false,
  connection: index < 5 || index === 7 ? 'wireless' : 'unknown', online: index !== 7,
  ...(index < 4 ? { signal: -45 - index * 6, tx_retry_pct: 1.2 + index * .8, device_id: index < 3 ? 2 : 3, band: clientBands[index] } : {}),
  ...(index === 4 ? { device_id: 3, association_ambiguous: true, band_unknown: 'ambiguous' as const } : {}),
  // Online and reported by no access point: the controller says so rather than leaving the screen to guess.
  ...(index === 5 || index === 6 ? { band_unknown: 'no_live_association' as const } : {}),
  scope: 'local', group: index === 3 ? 'Guests' : 'Studio', inferred_type: clientTypes[index],
}))

/** Seconds since the poll the offline device last answered. */
const offlineFor = 3 * 3600

/** What each device's newest successful poll measured, relative to the demo clock. One device has no memory total, one access point
 *  could not count its stations (so it has no split by band either), and the offline device's values are the older ones it last reported.
 *  Demo radio0 is 5 GHz and radio1 2.4 GHz. */
function demoVitals(id: number): DeviceVitals {
  const online = clients.filter((client) => client.online && client.device_id === id)
  const on = (band: string) => online.filter((client) => client.band === band).length
  switch (id) {
    case 1: return { as_of: demoSeconds - 20, uptime_s: 41 * day + 5 * 3600, load1: 0.42, mem_pct: 38, clients: 0, radio_clients: [] }
    case 2: return { as_of: demoSeconds - 35, uptime_s: 12 * day + 3600, load1: 0.18, mem_pct: null,
      clients: online.length, radio_clients: [{ radio_key: 'radio0', band: '5g', clients: on('5g') }, { radio_key: 'radio1', band: '2g', clients: on('2g') }] }
    case 3: return { as_of: demoSeconds - 50, uptime_s: 12 * day + 7200, load1: 0.09, mem_pct: 47, clients: null, radio_clients: null }
    default: return { as_of: demoSeconds - offlineFor, uptime_s: 6 * day + 1800, load1: 0.03, mem_pct: 31, clients: 0, radio_clients: [] }
  }
}

export const devices: Device[] = [
  ['Studio gateway', 'gateway', ['gateway', 'switch']],
  ['Workspace access point', 'ap', ['ap']],
  ['Lounge access point', 'ap', ['ap']],
  ['Lab switch', 'switch', ['switch']],
].map(([name, role, functions], index) => ({
  id: index + 1, name: String(name), role: String(role), functions: functions as Device['functions'],
  mac: demoMAC(index + 1), host: `192.0.2.${index + 1}`, management_mode: 'managed', adopted: true,
  adopted_at: demoSeconds - 45 * day, class: index === 0 ? 'A' : 'B', firmware: 'OpenWrt 25.12.0',
  last_seen: index === 3 ? demoSeconds - offlineFor : demoSeconds, poll_state: 'baseline',
  status: index === 3 ? 'offline' : 'online', tier: 'baseline', vitals: demoVitals(index + 1),
}))

export function assertRange(from: number, to: number, unit = 1) {
  if (!Number.isSafeInteger(from) || !Number.isSafeInteger(to) || from < 0 || to <= from || to - from > 31 * day * unit) {
    throw new Error('Demo time ranges must be finite, ordered, and no longer than 31 days.')
  }
}

const metricKinds = new Set([
  'iface_rx_bps', 'iface_tx_bps', 'site_wan_latency_ms', 'site_wan_loss_pct', 'site_wan_up',
  'sys_load1', 'sys_mem_pct', 'radio_utilization_pct', 'radio_interference_pct',
  'radio_rx_airtime_pct', 'radio_tx_airtime_pct', 'radio_retry_delta_pct', 'radio_tx_fail_delta_pct', 'radio_signal_avg_dbm', 'radio_clients',
])

function metricValue(kind: string, ts: number, id: number, key = '') {
  const wave = Math.sin(ts / 3600 + id) * .5 + Math.sin(ts / 713 + id * 2) * .25
  const rush = Math.pow(Math.max(0, Math.sin(ts / day * Math.PI * 2 - 1)), 2)
  switch (kind) {
    case 'iface_rx_bps': return 7_000_000 + rush * 14_000_000 + wave * 2_000_000
    case 'iface_tx_bps': return 1_800_000 + rush * 4_000_000 + wave * 500_000
    case 'site_wan_latency_ms': return 15 + rush * 8 + wave * 3
    case 'site_wan_loss_pct': return Math.floor(ts / 300) % 103 === 0 ? .4 : 0
    case 'site_wan_up': return 1
    case 'sys_load1': return .25 + rush * .35 + wave * .12
    case 'sys_mem_pct': return 39 + id * 3 + rush * 7 + wave * 2
    case 'radio_utilization_pct': return 18 + id * 3 + rush * 15 + wave * 4
    case 'radio_interference_pct': return 3.5 + rush * 2 + wave
    case 'radio_retry_delta_pct': return 2.5 + rush * 3 + wave
    case 'radio_rx_airtime_pct': return 12 + rush * 9 + wave * 2
    case 'radio_tx_airtime_pct': return 8 + rush * 6 + wave
    case 'radio_tx_fail_delta_pct': return .3 + rush * .2
    case 'radio_signal_avg_dbm': return -52 + wave * 6
    // Stations per radio: the 5 GHz radio (radio0) carries most of them, and both empty out overnight.
    case 'radio_clients': return Math.max(0, key === 'radio0' ? 1.2 + rush * 4 + wave : .6 + rush * 1.5 + wave * .5)
    default: throw new Error('This metric is not part of the isolated demo.')
  }
}

export function series(kind: string, deviceID: number, key: string, from: number, to: number): Series {
  assertRange(from, to)
  if (!devices.some((device) => device.id === deviceID) || !metricKinds.has(kind)) throw new Error('Unknown demo series source.')
  const keys = catalog(deviceID).series[kind]
  if (!keys?.includes(key)) throw new Error('Unknown demo series key.')
  const hourly = to - from > 7 * day
  const step = hourly ? 3600 : 300
  const points: Series['points'] = []
  for (let ts = Math.ceil(from / step) * step; ts + step <= to; ts += step) {
    // A reproducible collection gap, never converted to zero or interpolated.
    if (Math.floor(ts / step) % 211 === 0) continue
    const avg = metricValue(kind, ts, deviceID, key)
    const spread = kind === 'site_wan_up' || kind === 'site_wan_loss_pct' ? 0 : Math.abs(avg) * .06
    points.push({ ts, avg, min: avg < 0 ? avg - spread : Math.max(0, avg - spread), max: avg + spread, cnt: hourly ? 360 : 30 })
  }
  return { device_id: deviceID, kind, key, resolution: hourly ? '1h' : '5m', points }
}

/** When the demo controller began recording polls: earlier periods show the start of history, not an outage. */
export const demoPollHistoryStart = Math.floor((demoSeconds - 20 * day) / 3600) * 3600

function reportFigure(kind: string, deviceID: number, key: string, from: number, to: number, step: number): ReportFigure {
  const start = Math.ceil(from / step) * step
  const end = Math.floor(to / step) * step
  let observed = 0, samples = 0, weighted = 0, peak: number | null = null
  for (let ts = start; ts + step <= end; ts += step) {
    if (Math.floor(ts / step) % 211 === 0) continue
    if (deviceID === 4 && ts + step > demoSeconds - offlineFor) continue
    const cnt = step === 3600 ? 60 : 5
    const avg = kind === 'poll_round_trip_ms' ? 38 + deviceID * 9 + Math.sin(ts / 3600 + deviceID) * 6 : metricValue(kind, ts, deviceID, key)
    observed++
    samples += cnt
    weighted += avg * cnt
    peak = Math.max(peak ?? avg, avg * 1.06)
  }
  return { average: samples ? weighted / samples : null, peak, observed, expected: Math.max(0, (end - start) / step), samples, interval_seconds: step }
}

/** GET /reports/routers for the demo: the Lab switch stopped answering `offlineFor` ago, and one five-minute window
 *  in 211 is a controller gap (no poll), which lowers coverage and never availability. Availability counts five-minute
 *  windows at either resolution, as the controller does. */
export function routerReport(from: number, to: number): RouterReport {
  assertRange(from, to)
  const step = to - from > 7 * day ? 3600 : 300
  const window = 300
  const end = Math.floor(to / step) * step
  return { from, to, resolution: step === 3600 ? '1h' : '5m', bucket_seconds: step, history_start: demoPollHistoryStart,
    routers: [...devices].sort((a, b) => a.name.localeCompare(b.name)).map((device) => {
      const since = Math.max(Math.ceil(from / step) * step, Math.floor(demoPollHistoryStart / step) * step)
      const windowsSince = Math.max(Math.ceil(from / step) * step, Math.floor(demoPollHistoryStart / window) * window)
      let observed = 0, silent = 0, polls = 0
      for (let ts = windowsSince; ts + window <= end; ts += window) {
        if (Math.floor(ts / window) % 211 === 0) continue
        observed++
        polls += 5
        if (device.id === 4 && ts + window > demoSeconds - offlineFor) silent++
      }
      return { device_id: device.id, name: device.name, adopted_at: device.adopted_at!, paused_at: null,
        availability: { value: observed ? (observed - silent) / observed : null, observed, expected: Math.max(0, (end - windowsSince) / window),
          interval_seconds: window, polls, answered: polls - silent * 5, silent: step === window ? silent : null },
        poll_round_trip_ms: reportFigure('poll_round_trip_ms', device.id, '', since, to, step),
        memory_pct: reportFigure('sys_mem_pct', device.id, '', from, to, step),
        interfaces: catalog(device.id).series.iface_rx_bps.map((key) => ({ key,
          rx_bps: reportFigure('iface_rx_bps', device.id, key, from, to, step), tx_bps: reportFigure('iface_tx_bps', device.id, key, from, to, step) })),
      }
    }) }
}

/** Association history in the demo begins 12 days ago, so the 30-day report shows where its history starts. */
const demoAssociationStart = demoSeconds - 12 * day
/** Share of each wireless client's observed time it was present; the wired ones (5, 6) have no Wi-Fi history. */
const demoPresence: Record<number, number> = { 0: 0.995, 1: 0.62, 2: 0.88, 3: 0.41, 4: 0.97, 7: 0.12 }

/** Every demo roam in [from, to): each wireless client roams between the two access points every 3 + i hours,
 *  newest first; even-numbered clients use 802.11r. */
function demoRoams(from: number, to: number, client = '') {
  const roams: RoamRow[] = []
  const ap = (id: number) => devices[id - 1]
  for (const index of Object.keys(demoPresence).map(Number)) {
    const owner = clients[index]
    if (client && owner.mac !== client) continue
    const every = (3 + index) * 3600
    for (let n = Math.floor(demoSeconds / every); n * every >= Math.max(from, demoAssociationStart); n--) {
      const at = n * every + index * 97
      if (at >= to || at >= demoSeconds) continue
      if (at < from) break
      const [a, b] = n % 2 === 0 ? [2, 3] : [3, 2]
      roams.push({ at_ms: at * 1000, client_mac: owner.mac, client_name: owner.name, from_device_id: a, from_name: ap(a).name,
        from_iface: 'phy1-ap0', to_device_id: b, to_name: ap(b).name, to_iface: 'phy1-ap0', fast_transition: index % 2 === 0 })
    }
  }
  return roams.sort((x, y) => y.at_ms - x.at_ms)
}

/** GET /reports/clients for the demo: presence over the observed time, 3 % of it a log gap; the wired clients read unknown. */
export function clientReport(from: number, to: number): ClientReport {
  assertRange(from, to)
  const roams = demoRoams(from, to)
  const lo = Math.max(from, demoAssociationStart) * 1000
  const hi = Math.min(to, demoSeconds) * 1000
  // Observations come only from the time association history covers; the denominator is the whole elapsed period,
  // as the live API returns it.
  const readable = Math.max(0, hi - lo)
  const expected = Math.max(0, hi - from * 1000)
  const rows: ClientReportRow[] = clients.map((client, index) => {
    const share = demoPresence[index]
    if (share == null) return { mac: client.mac, name: client.name, state: 'unknown',
      reason: 'No Wi-Fi association line is retained for this client: it is wired, on a router whose log the controller does not read, or has not joined or left since the history began',
      availability: { value: null, present_ms: 0, absent_ms: 0, observed_ms: 0, expected_ms: expected }, roams: 0, fast_roams: 0, disconnects: 0 }
    const observed = Math.round(readable * 0.97)
    const present = Math.round(observed * share)
    const own = roams.filter((roam) => roam.client_mac === client.mac)
    return { mac: client.mac, name: client.name, state: 'measured',
      availability: { value: observed ? present / observed : null, present_ms: present, absent_ms: observed - present, observed_ms: observed, expected_ms: expected },
      roams: own.length, fast_roams: own.filter((roam) => roam.fast_transition).length, disconnects: Math.round((1 - share) * readable / 3_600_000 / 6) }
  })
  rows.sort((a, b) => Number(b.state === 'measured') - Number(a.state === 'measured') || a.name.localeCompare(b.name))
  return { from, to, history_start_ms: demoAssociationStart * 1000, pruned_through_ms: null, truncated: false, clients_truncated: false, clients: rows }
}

/** GET /reports/roams for the demo: the newest 200, and every access-point pair among all of them. */
export function roamReport(from: number, to: number, client = ''): RoamReport {
  assertRange(from, to)
  const all = demoRoams(from, to, client)
  const pairs = new Map<string, RoamPair>()
  for (const roam of all) {
    const key = `${roam.from_device_id}>${roam.to_device_id}`
    const pair = pairs.get(key) ?? { from_device_id: roam.from_device_id, from_name: roam.from_name, to_device_id: roam.to_device_id, to_name: roam.to_name, roams: 0, fast: 0 }
    pair.roams++
    if (roam.fast_transition) pair.fast++
    pairs.set(key, pair)
  }
  return { from, to, history_start_ms: demoAssociationStart * 1000, pruned_through_ms: null, truncated: false, total: all.length, limit: 200,
    roams: all.slice(0, 200), pairs: [...pairs.values()].sort((a, b) => b.roams - a.roams) }
}

export function catalog(id: number): { series: Record<string, string[]> } {
  const radio = id === 2 || id === 3
  return { series: {
    iface_rx_bps: id === 1 ? ['wan', 'br-lan'] : ['br-lan'], iface_tx_bps: id === 1 ? ['wan', 'br-lan'] : ['br-lan'],
    sys_load1: [''], sys_mem_pct: [''],
    ...(id === 1 ? { site_wan_latency_ms: [''], site_wan_loss_pct: [''], site_wan_up: [''] } : {}),
    ...(radio ? Object.fromEntries(['radio_utilization_pct', 'radio_interference_pct', 'radio_rx_airtime_pct', 'radio_tx_airtime_pct', 'radio_retry_delta_pct', 'radio_tx_fail_delta_pct', 'radio_signal_avg_dbm', 'radio_clients'].map((kind) => [kind, ['radio0', 'radio1']])) : {}),
  } }
}

export function deviceDetail(id: number): DeviceDetail {
  const device = devices.find((item) => item.id === id)
  if (!device) throw new Error('Unknown demo device.')
  const radio = device.functions?.includes('ap') ?? false
  return { ...device, capabilities: {
    Board: { Model: `Synthetic ${device.role} reference device`, Target: 'demo/generic', Release: '25.12.0', Kernel: '6.6' },
    Notes: ['Original demonstration fixture; not a hardware compatibility claim.'],
  }, interfaces: id === 1 ? ['wan', 'br-lan'] : ['br-lan'], wan_interface: id === 1 ? 'wan' : null,
  radios: radio ? ['radio0', 'radio1'] : [], stations: clients.filter((client) => client.device_id === id).map((client) => client.mac),
  degraded: [], broadcast_known: true, owned_sections_known: true, owned_sections: radio ? ['oonfeewrt_studio'] : [],
  broadcasting: radio ? [{ ssid: 'Studio demo', iface: 'phy0-ap0', origin: 'ours', section: 'oonfeewrt_studio' }] : [],
  }
}

export const events: EventRow[] = Array.from({ length: 18 }, (_, index) => ({
  ID: 100 - index, TS: demoSeconds - index * 720, DeviceID: index % 4 + 1,
  Category: index % 3 === 0 ? 'client' : 'system', Severity: index === 3 ? 'warning' : 'info',
  Event: index === 3 ? 'demo.wan_latency' : index % 3 === 0 ? 'client.associated' : 'device.observed',
  Detail: { message: index === 3 ? 'Synthetic brief latency increase; recovered after five minutes.' : 'Synthetic observation for the isolated demonstration.' },
  // Ingestion time is Unix milliseconds on the API (store.go: Event.IngestedAt); TS stays in seconds.
  Source: 'demo-fixture', SourceID: `demo-event-${index}`, SourceBoot: 'demo-boot', IngestedAt: (demoSeconds - index * 720) * 1000,
  ClientMAC: index % 3 === 0 ? clients[index % clients.length].mac : '', Action: '', Direction: '', InIface: '', OutIface: '',
  SrcIP: '', DstIP: '', SrcPort: null, DstPort: null, ZoneIn: '', ZoneOut: '', PolicyID: null,
}))

function wanMetric(kind: string, sourceKind: string, unit: string, key: string): DashboardMetric {
  const observations = series(sourceKind, 1, key, demoSeconds - 6 * 3600, demoSeconds)
  const points = observations.points.map((point) => ({ ts: point.ts * 1000, value: point.avg }))
  return { kind, unit, meaning: 'Synthetic demonstration observations; not measured network traffic.',
    status: 'fresh', value: points.at(-1)?.value ?? null, as_of: demoNow, points }
}

const syntheticMeaning = 'Synthetic demonstration observations; not measured network traffic.'

/** ap-wifi-v1 as the controller computes it (internal/telemetry/experience.go): fixed weights, null on any missing input. */
const clamp = (value: number) => Math.max(0, Math.min(100, value))
const wifiV1 = (signal: number, retry: number, failed: number) => .45 * clamp((signal + 90) * 2.5) + .35 * (100 - clamp(retry)) + .2 * (100 - clamp(failed))
const apQuality = (experience: number | null, utilization: number | null, retry: number | null) =>
  experience == null || utilization == null || retry == null ? null : .5 * clamp(experience) + .25 * (100 - clamp(utilization)) + .25 * (100 - clamp(retry))

/**
 * Each demo access point's Wi-Fi quality as GET /wifi-quality answers it, from the newest five-minute bucket of the demo
 * series. The workspace access point has both radios measured. The lounge access point is null: Meeting display is heard
 * on both of its radios, so it is placed on neither (counted on the access point, not on a radio), which leaves its
 * 5 GHz radio with no client experience, and its 2.4 GHz radio has no retry rate (one client sent no counters in that
 * bucket). The radio that does have inputs is never scored alone.
 */
const bandWords: Record<string, string> = { '2g': '2.4 GHz', '5g': '5 GHz' }
const inputWords = { client_experience: 'client experience', utilization: 'utilisation', retry: 'retry rate' } as const
export function wifiQuality(id: number, now = demoNow): WiFiQuality {
  const device = devices.find((item) => item.id === id && item.functions?.includes('ap'))
  if (!device) throw new Error('Unknown demo access point.')
  const bucket = Math.floor(now / 300_000) * 300_000 - 300_000
  const at = bucket / 1000
  const online = clients.filter((client) => client.online && client.device_id === id)
  const ambiguous = online.filter((client) => client.association_ambiguous)
  const radios: WiFiQualityRadio[] = (['radio0', 'radio1'] as const).map((key) => {
    const band = key === 'radio0' ? '5g' : '2g'
    const associated = online.filter((client) => !client.association_ambiguous && client.band === band)
    const placed = associated.filter((client) => client.signal != null)
    const experience = placed.length === 0 ? null
      : placed.reduce((sum, client) => sum + wifiV1(client.signal!, client.tx_retry_pct ?? 0, .3), 0) / placed.length
    const utilization = metricValue('radio_utilization_pct', at, id, key)
    const retry = id === 3 && key === 'radio1' ? null : metricValue('radio_retry_delta_pct', at, id, key)
    const score = apQuality(experience, utilization, retry)
    const missing: WiFiQualityRadio['missing'] = [
      ...(experience == null ? ['client_experience' as const] : []), ...(retry == null ? ['retry' as const] : []),
    ]
    return {
      radio_key: key, band, state: score == null ? 'unavailable' : 'measured', score, missing,
      ...(score == null ? { reason: [
        ...(experience == null ? [ambiguous.length > 0
          ? 'No client experience could be placed on this radio: a reading is placed only for a client associated with one radio for the whole bucket.'
          : 'No client associated with this radio for the whole bucket had a wifi-v1 reading.'] : []),
        ...(retry == null ? ['No retry rate was recorded: it needs every associated client\'s counters in a poll.'] : []),
      ].join(' ') } : {}),
      client_experience: experience, utilization_pct: utilization, retry_pct: retry,
      clients_covered: placed.length, clients_associated: associated.length,
    }
  })
  const unavailable = radios.filter((radio) => radio.score == null)
  const score = unavailable.length > 0 ? null : Math.min(...radios.map((radio) => radio.score!))
  const reason = `Not computed: ${unavailable.map((radio) => `${bandWords[radio.band!]} (${radio.radio_key}) has no ${radio.missing.map((input) => inputWords[input]).join(', ')}`).join('; ')}.`
    + (unavailable.length < radios.length ? ' The radios that have every input are not scored alone.' : '')
  return {
    device_id: id, name: device.name, status: device.status, score, freshness: 'fresh',
    bucket_start: bucket, as_of: bucket + 300_000,
    ...(score == null ? { reason } : {}),
    clients_covered: radios.reduce((sum, radio) => sum + radio.clients_covered, 0),
    clients_associated: online.length,
    clients_unattributed: ambiguous.filter((client) => client.signal != null).length, radios,
  }
}

/** Each demo access point with the stations the demo clients list puts on it and the busier of its two radios. */
const accessPoints: DashboardAccessPoint[] = devices.filter((device) => device.functions?.includes('ap')).map((device) => {
  const from = demoSeconds - 6 * 3600
  const connected = clients.filter((client) => client.online && client.device_id === device.id).length
  const airtime = ['radio0', 'radio1'].map((key) => series('radio_utilization_pct', device.id, key, from, demoSeconds).points)
  // The same reproducible collection gap as every other demo series: not observed, never zero.
  const stations = airtime[0].map((point) => ({
    ts: point.ts * 1000,
    value: point.ts > demoSeconds - 3600 ? connected : Math.max(0, connected + Math.round(Math.sin(point.ts / 5400 + device.id) * 1.4)),
  }))
  const busiest = airtime[0].map((point, index) => ({ ts: point.ts * 1000, value: Math.max(point.avg, airtime[1][index].avg) }))
  return {
    device_id: device.id, name: device.name, status: device.status,
    clients: { kind: 'device_clients', unit: 'stations', meaning: syntheticMeaning, status: 'fresh',
      value: stations.at(-1)?.value ?? null, as_of: demoNow, points: stations },
    airtime_pct: { kind: 'ap_airtime_pct', unit: '%', meaning: syntheticMeaning, status: 'fresh',
      value: busiest.at(-1)?.value ?? null, as_of: demoNow, points: busiest },
    wifi_quality: wifiQuality(device.id),
  }
})

const baseDashboard: Dashboard = {
  devices: {
    total: devices.length, online: devices.filter((device) => device.status === 'online').length,
    offline: devices.filter((device) => device.status === 'offline').length, pending: 0,
    paused: devices.filter((device) => device.status === 'paused').length, unknown: 0,
  },
  wireless_clients: clients.filter((client) => client.online && client.connection === 'wireless').length,
  wireless_clients_complete: true, known_devices: clients.length, active_devices: clients.filter((client) => client.online).length,
  upstream_devices: 0, unscoped_devices: 0, gateway_uplinks: [{ device_id: 1, name: devices[0].name, state: 'up' }],
  focused_devices: 0, quiesced_devices: 0, series_count: 42, recent_events: events.slice(0, 6), recent_alert_events: events.filter((event) => event.Severity === 'warning'),
  wan: { target: '203.0.113.1', probe: 'icmp', freshness: 'fresh', as_of: demoNow,
    gateway: { device_id: 1, name: devices[0].name, route_interface: 'wan', series_key: 'wan' },
    resolution: '5m', bucket_ms: 300_000, from: demoNow - 6 * 3600_000, to: demoNow,
    metrics: {
      download_bps: wanMetric('site_wan_download_bps', 'iface_rx_bps', 'B/s', 'wan'),
      upload_bps: wanMetric('site_wan_upload_bps', 'iface_tx_bps', 'B/s', 'wan'),
      latency_ms: wanMetric('site_wan_latency_ms', 'site_wan_latency_ms', 'ms', ''),
      loss_pct: wanMetric('site_wan_loss_pct', 'site_wan_loss_pct', 'percent', ''),
      reachable: wanMetric('site_wan_reachable', 'site_wan_up', 'boolean', ''),
    },
  },
  access_points: accessPoints,
}

/**
 * The dashboard as the demo controller answers a request made at `now`. The
 * samples are the fixed demo series; only the evidence times follow the clock,
 * as a live controller's do, so the demo never reads as stale while it is open.
 */
export function dashboard(now = Date.now()): Dashboard {
  const stamp = (metric: DashboardMetric): DashboardMetric => ({ ...metric, as_of: now })
  const { wan, access_points } = baseDashboard
  return {
    ...baseDashboard,
    wan: {
      ...wan,
      as_of: now,
      metrics: {
        download_bps: stamp(wan.metrics.download_bps),
        upload_bps: stamp(wan.metrics.upload_bps),
        latency_ms: stamp(wan.metrics.latency_ms),
        loss_pct: stamp(wan.metrics.loss_pct),
        reachable: stamp(wan.metrics.reachable),
      },
    },
    access_points: access_points.map((point) => ({
      ...point,
      clients: stamp(point.clients),
      airtime_pct: stamp(point.airtime_pct),
      wifi_quality: wifiQuality(point.device_id, now),
    })),
  }
}

const trendBucketMS = 300_000

/**
 * The 24 h device trend as the demo controller answers it: 288 five-minute
 * buckets ending at the demo clock. The gateway draws its WAN receive rate,
 * an access point the stations on it, and the switch has no series. Buckets
 * the demo collection skipped stay null; the 211-bucket cadence guarantees at
 * least one inside any 24 h window.
 */
export function deviceTrends(to = demoNow): DeviceTrends {
  const from = to - 288 * trendBucketMS
  const fromS = from / 1000
  const toS = to / 1000
  const place = (points: Array<{ ts: number, value: number }>): { values: Array<number | null>, asOf: number | null } => {
    const values: Array<number | null> = Array.from({ length: 288 }, () => null)
    let asOf: number | null = null
    for (const point of points) {
      const bucket = (point.ts - fromS) / 300
      if (Number.isInteger(bucket) && bucket >= 0 && bucket < 288) {
        values[bucket] = point.value
        asOf = from + (bucket + 1) * trendBucketMS
      }
    }
    return { values, asOf }
  }
  const trends: DeviceTrend[] = devices.map((device) => {
    if (device.id === 1) {
      const placed = place(series('iface_rx_bps', 1, 'wan', fromS, toS).points.map((point) => ({ ts: point.ts, value: point.avg })))
      return { device_id: 1, kind: 'iface_rx_bps', key: 'wan', unit: 'bytes/s', meaning: 'Synthetic demonstration observations; not measured network traffic.',
        values: placed.values, as_of: placed.asOf }
    }
    if (device.functions?.includes('ap')) {
      const connected = clients.filter((client) => client.online && client.device_id === device.id).length
      // The same grid and gaps as the radio series; the stations rise and fall around today's count, exactly today's in the last hour.
      const points = series('radio_utilization_pct', device.id, 'radio0', fromS, toS).points.map((point) => ({
        ts: point.ts,
        value: point.ts > toS - 3600 ? connected : Math.max(0, connected + Math.round(Math.sin(point.ts / 5400 + device.id) * 1.4)),
      }))
      const placed = place(points)
      // Stations per radio under their UCI keys, on the same grid and gaps, as the controller keeps them apart from the total.
      const radioTrends = ['radio0', 'radio1'].map((key) => {
        const line = place(series('radio_clients', device.id, key, fromS, toS).points.map((point) => ({ ts: point.ts, value: point.avg })))
        return { radio_key: key, values: line.values, as_of: line.asOf }
      })
      return { device_id: device.id, kind: 'device_clients', key: null, unit: 'stations', meaning: syntheticMeaning, values: placed.values, as_of: placed.asOf, radios: radioTrends }
    }
    return { device_id: device.id, kind: null, key: null, reason: 'no suitable series for this device type', values: [], as_of: null }
  })
  return { from, to, bucket_ms: trendBucketMS, resolution: '5m', devices: trends }
}

export function topology(from = demoNow - day * 1000, to = demoNow): TopologySnapshot {
  const nodes: TopologySnapshot['nodes'] = [
    { id: 'synthetic:internet', name: 'Internet', kind: 'synthetic', synthetic: true },
    ...devices.map((device) => ({ id: `device:${device.id}`, name: device.name, kind: 'device' as const, device_id: device.id, online: device.status === 'online', synthetic: false })),
    ...clients.map((client) => ({ id: `client:${client.mac}`, name: client.name, kind: 'client' as const, mac: client.mac, online: client.online, synthetic: false })),
  ]
  const edge = (id: number, parent: string, child: string, port: string, medium: TopologyEdge['medium'], confidence: TopologyEdge['confidence']): TopologyEdge => ({
    id, parent_id: parent, child_id: child, parent_port: port, medium, confidence,
    valid_from: from, last_seen: to, evidence: [{ kind: 'synthetic-example', source: 'demo-fixture', detail: { note: 'Illustrative evidence only; no router was contacted.' } }], ambiguities: [],
  })
  const edges = [
    edge(1, 'synthetic:internet', 'device:1', 'wan', 'uplink', 'measured'),
    edge(2, 'device:1', 'device:4', 'lan1', 'wired', 'measured'),
    edge(3, 'device:4', 'device:2', 'port2', 'wired', 'measured'),
    edge(4, 'device:4', 'device:3', 'port3', 'wired', 'measured'),
    ...clients.filter((client) => client.online).map((client, index) => edge(index + 10, `device:${client.device_id ?? 4}`, `client:${client.mac}`,
      client.connection === 'wireless' ? 'phy0-ap0' : `port${index + 4}`, client.connection === 'wireless' ? 'wireless' : 'wired', client.connection === 'wireless' ? 'measured' : 'inferred')),
  ]
  return { at: to, complete: true, truncated: false, gaps: [], nodes, edges,
    last_known_edges: [{ ...edge(90, 'device:3', `client:${clients[7].mac}`, 'phy0-ap0', 'wireless', 'measured'), valid_from: from - day * 1000, valid_to: from - 1000 }],
  }
}

/** The demo's stored scans (radioScans.json): their spans and roll-ups are this controller's own output for them, kept
 *  equal by a Go test. Each scan's channel list is also the radio's channel list, so the plan and the roll-up agree. */
const storedScans = demoScans.scans as Array<{
  device_id: number; radio_key: string; minutes_ago: number
  channels: Array<{ channel: number; mhz: number; availability: 'enabled' | 'restricted' | 'unknown' }>
  observations: Array<Omit<RadioScanBSS, 'scan_id'>>
  analysis: Omit<RadioChannelAnalysis, 'scan_id' | 'observed_at'>
}>

const scanAvailability = (deviceID: number, radioKey: string, channel: number) =>
  storedScans.find((scan) => scan.device_id === deviceID && scan.radio_key === radioKey)?.channels
    .find((row) => row.channel === channel)?.availability ?? 'enabled'

function storedScan(deviceID: number, radioKey: string) {
  const index = storedScans.findIndex((scan) => scan.device_id === deviceID && scan.radio_key === radioKey)
  if (index < 0) return {}
  const scan = storedScans[index]
  const id = 700 + index
  const finishedAt = demoNow - scan.minutes_ago * 60_000
  return {
    latest_scan: { id, radio: { device_id: deviceID, radio_key: radioKey }, started_at: finishedAt - 9_000, finished_at: finishedAt,
      status: 'completed' as const, detail: {} },
    latest_observations: scan.observations.map((row) => ({ ...row, scan_id: id })),
    analysis: { ...scan.analysis, scan_id: id, observed_at: finishedAt },
  }
}

export const radios: RadiosResponse = {
  generated_at: demoNow, gaps: [], devices: devices.filter((device) => device.functions?.includes('ap')).map((device) => ({
    device_id: device.id, name: device.name, status: { observed_at: demoNow, last_poll_ok: true, consecutive_failures: 0, stale: false },
    radios: [0, 1].map((index) => {
      const currentChannel = index === 0 ? (device.id === 2 ? 36 : 149) : (device.id === 2 ? 1 : 11)
      return { radio_key: `radio${index}`, up: true, band: index === 0 ? '5g' : '2g', configured_channel: String(currentChannel),
        htmode: index === 0 ? 'VHT80' : 'HT20', current_channel: currentChannel, current_mhz: index === 0 ? 5000 + currentChannel * 5 : 2407 + currentChannel * 5,
        inventory_observed_at: demoNow, channels_observed_at: demoNow, stale: false, interfaces: [{ name: `phy${index}-ap0`, mode: 'ap' }], channels_known: true,
        channels: (index === 0 ? [36, 40, 44, 48, 52, 56, 60, 64, 149, 153, 157, 161] : [1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11]).map((channel) => {
          const availability = scanAvailability(device.id, `radio${index}`, channel)
          return { band: index === 0 ? '5g' : '2g', channel, mhz: index === 0 ? 5000 + channel * 5 : 2407 + channel * 5,
            state: channel === currentChannel ? 'in-use' as const : availability, availability, in_use: channel === currentChannel,
            restricted: availability === 'unknown' ? null : availability === 'restricted',
            dfs: index === 0 && channel >= 52 && channel <= 64, excluded: false, flags: [] }
        }), scan_capability: 'absent' as const, latest_observations: [], ...storedScan(device.id, `radio${index}`),
      }
    }),
  })),
}

const policySets: PolicySet[] = [{ id: 1, name: 'Studio media', members: [clients[4].mac, clients[6].mac] }]

/** Rows as the controller's policy master builds them (internal/api/policy.go): sorted by order scope, so the stored
 *  records (display_only) come before zone forwarding, each with its server-authored effective scope and saved rule. */
const policyRows: PolicyRow[] = [
  { id: 'policy:1', record_id: 1, origin: 'manual', kind: 'firewall_rule', name: 'Keep studio media off the Internet', enabled: true, order: 0,
    order_scope: 'display_only', mutable: true, renderable: true,
    effective_scope: { source_zone: 'lan', destination_zone: 'wan', source_macs: policySets[0].members, source_set: { id: 1, name: 'Studio media' },
      address_families: ['ipv4'], connection_scope: 'new', existing_connections: 'may_persist_until_conntrack_expiry' },
    rule: { action: 'reject', source_zone: 'lan', destination_zone: 'wan', protocols: ['all'], source_set_id: 1 } },
  { id: 'policy:2', record_id: 2, origin: 'manual', kind: 'port_forward', name: 'Prototype lab console', enabled: true, order: 1,
    order_scope: 'display_only', mutable: true, renderable: true,
    effective_scope: { source_zone: 'wan', destination_zone: 'lan', destination_ip: clients[2].ipv4,
      address_families: ['ipv4'], connection_scope: 'new', existing_connections: 'retain_their_original_conntrack_mapping_until_expiry' },
    rule: { source_zone: 'wan', destination_zone: 'lan', protocols: ['tcp'], external_port: 8443, destination_ip: clients[2].ipv4, destination_port: 443,
      source_cidr: '198.51.100.0/24' } },
  { id: 'policy:3', record_id: 3, origin: 'manual', kind: 'static_route', name: 'Bench network', enabled: false, order: 2,
    order_scope: 'display_only', mutable: true, renderable: true,
    effective_scope: { target: '203.0.113.0/24', via: 'wan', gateway: '198.51.100.1', address_families: ['ipv4'] },
    rule: { network_id: 0, target: '203.0.113.0/24', gateway: '198.51.100.1', metric: 10 } },
  { id: 'zone:lan', origin: 'zone_matrix', kind: 'zone_forward', name: 'Forward from lan', enabled: true, order: 0,
    order_scope: 'zone_forwarding', mutable: true, renderable: true,
    effective_scope: { source_zone: 'lan', destination_zones: ['wan'], connection_scope: 'new', existing_connections: 'may_persist_until_conntrack_expiry' },
    rule: { forward_to: ['wan'], explicit: true } },
]

const policyCapabilities: PolicyCapability[] = [
  { kind: 'firewall', available: true }, { kind: 'nat', available: true }, { kind: 'route', available: true },
  { kind: 'fixed_ip', available: true }, { kind: 'policy_set', available: true },
  { kind: 'connection_state', available: true, reason: 'firewall, NAT and client-block changes govern new flows; existing conntrack entries are not flushed and can persist until expiry' },
  { kind: 'priority', available: false, reason: 'unavailable: order is display-only; this release rejects overlapping managed rules instead of pretending UCI section names enforce evaluation priority' },
  { kind: 'qos', available: false, reason: 'unavailable: this build does not observe or own an SQM/tc backend' },
  { kind: 'rate_limit', available: false, reason: 'unavailable: per-client rate limiting is QoS-backend gated' },
  { kind: 'application', available: false, reason: 'unavailable: application identity requires a separately observed DPI capability; none is built' },
]

export const policyMaster: PolicyMaster = { rows: policyRows, capabilities: policyCapabilities }

export const site: Site = { name: 'Studio demonstration', uuid: '00000000-0000-4000-8000-000000000015',
  wlans: [{ id: 1, ssid: 'Studio demo', bands: ['2g', '5g'], security_mode: 'psk2', pmf: '1', network_id: 1, group_id: 1,
    has_key: true, roaming: { ft: true, ft_over_ds: false, kv: true, ft_with_psk2: true }, hidden: false, isolate: false, max_assoc: 64, allow_uplink: false, enabled: true }],
  meshes: [], uplinks: [], groups: [{ id: 1, name: 'Studio access points', device_ids: [2, 3] }],
  networks: [{ id: 1, name: 'studio', vlan: 1, cidr: '192.0.2.1/24', zone: 'lan', ipv6: { mode: 'preserve', assignment_length: 64 }, enabled: true,
    dhcp: { enabled: true, start: 40, limit: 100, leasetime: '12h' } }], zones: [{ name: 'lan', forward_to: ['wan'], explicit: true }],
  policies: policyRows, policy_sets: policySets, policy_capabilities: policyCapabilities, problems: [], overrides: [], overridable: [], override_note: 'Isolated demonstration: configuration writes are disabled.',
}

/** 802.11r/k/v for the one demo WLAN on both access points and both radios. The Lounge's 2.4 GHz configuration has k and v off
 *  where the site settings want them on, so it drifts; the Workspace's 5 GHz BSS showed its neighbour report counter rise, so
 *  its runtime k is on. Everything else at runtime is unknown, as it is on stock OpenWrt. The wording is the controller's. */
const roamingRuntimeRV = 'hostapd reports no field that says whether 802.11r or 802.11v is on.'
const roamingAP = (device: number, radio: 'radio0' | 'radio1', iface: string, over: Partial<RoamingAP>): RoamingAP => ({
  device_id: device, device_name: devices[device - 1].name, section: `oowrt_wlan1_${radio}`, radio, band: radio === 'radio0' ? '5g' : '2g', iface,
  desired: { r: 'on', k: 'on', v: 'on' }, read_back: { r: 'on', k: 'on', v: 'on' }, read_back_at: demoSeconds - 9 * 60,
  runtime: { r: 'unknown', k: 'unknown', v: 'unknown' }, runtime_at: demoSeconds - 40,
  runtime_note: 'k is unknown: the neighbour report counter has not risen between two polls. It stays still when k is off and also when no client asks. ' + roamingRuntimeRV,
  neighbour_reports_counted: 0, neighbour_report_rose_from: null, neighbour_report_rose_at: null,
  transition: { queries_received: 0, requests_sent: 0, responses_received: 0 }, drift: 'no', ...over,
})
export const roamingStatus: RoamingStatusResult = {
  ssids: [{
    wlan_id: 1, ssid: site.wlans[0].ssid,
    desired: { r: 'on', k: 'on', v: 'on' }, desired_tally: { r: 4, k: 4, v: 4, of: 4 },
    read_back: { r: 'on', k: 'mixed', v: 'mixed' }, read_back_tally: { r: 4, k: 0, v: 0, of: 4 },
    runtime: { r: 'unknown', k: 'on', v: 'unknown' }, runtime_tally: { r: 4, k: 1, v: 4, of: 4 },
    drift: 'yes', drift_count: 1,
    aps: [
      roamingAP(3, 'radio0', 'phy0-ap0', {}),
      roamingAP(3, 'radio1', 'phy1-ap0', {
        read_back: { r: 'on', k: 'off', v: 'off' }, drift: 'yes',
        drift_reason: 'Read back has k off and v off; desired has k on and v on.',
      }),
      roamingAP(2, 'radio0', 'phy0-ap0', {
        runtime: { r: 'unknown', k: 'on', v: 'unknown' }, neighbour_reports_counted: 37,
        neighbour_report_rose_from: demoSeconds - 7 * 60, neighbour_report_rose_at: demoSeconds - 6 * 60,
        runtime_note: 'k was observed on: hostapd\'s neighbour report counter rose between two polls, and hostapd counts a report only while rrm_neighbor_report is on. ' + roamingRuntimeRV,
        transition: { queries_received: 4, requests_sent: 2, responses_received: 2 },
      }),
      roamingAP(2, 'radio1', 'phy1-ap0', {}),
    ],
  }],
  skipped: [],
}

// usteer's node dump shape (usteer 7532e12, ubus.c usteer_dump_node), on the two demo access points hearing each other.
const usteerNode = (iface: string, bssid: string, freq: number, over: Partial<SteeringNode>): SteeringNode => ({
  name: `hostapd.${iface}`, iface, bssid, ssid: site.wlans[0].ssid, freq_mhz: freq, band: freq > 5000 ? '5g' : '2g',
  clients: 0, max_clients: null, noise_dbm: -92, load_pct: 14, roams_in: null, roams_out: null, ...over,
})
const usteerPeer = (peer: string, n: SteeringNode, roamsIn: number, roamsOut: number): SteeringNode => ({
  ...n, name: `${peer}#${n.name}`, peer, noise_dbm: null, roams_in: roamsIn, roams_out: roamsOut,
})
const lounge = [usteerNode('phy0-ap0', '02:00:5e:00:03:50', 5180, { clients: 6 }), usteerNode('phy1-ap0', '02:00:5e:00:03:24', 2412, { clients: 2, load_pct: 31 })]
const office = [usteerNode('phy0-ap0', '02:00:5e:00:02:50', 5500, { clients: 3 }), usteerNode('phy1-ap0', '02:00:5e:00:02:24', 2437, { clients: 1, load_pct: 27 })]
export const steeringStatus: SteeringStatusResult = {
  interval_s: 900,
  devices: [
    { device_id: 2, device_name: devices[1].name, state: 'running', reason: 'usteer answered both reads.',
      read_at: demoSeconds - 2 * 60, stale: false, paused: false, local: office,
      remote: lounge.map((n, i) => usteerPeer('192.168.1.3', n, [9, 2][i], [12, 1][i])) },
    { device_id: 3, device_name: devices[2].name, state: 'running', reason: 'usteer answered both reads.',
      read_at: demoSeconds - 4 * 60, stale: false, paused: false, local: lounge,
      remote: office.map((n, i) => usteerPeer('192.168.1.2', n, [12, 1][i], [9, 2][i])) },
  ],
}

export const alerts: AlertResponse = {
  // The demo's rules are evaluated as the page is read; a load-time stamp would go stale after three minutes.
  get evaluated_at() { return Math.floor(Date.now() / 1000) },
  rules: [
    { id: 1, name: 'Gateway reachability', condition: 'device_offline', category: 'device', urgency: 'critical', device_id: 1, threshold: 0, hold_seconds: 300, cooldown_seconds: 3600, enabled: true,
      state: 'clear', since: demoSeconds - day, value: 0, observed_at: demoSeconds, reason: 'Synthetic healthy observation.' },
    { id: 2, name: 'Sustained WAN latency', condition: 'wan_latency', category: 'internet', urgency: 'warning', device_id: 1, threshold: 80, hold_seconds: 300, cooldown_seconds: 3600, enabled: true,
      state: 'clear', since: demoSeconds - 3600, value: 18.4, observed_at: demoSeconds, reason: 'Below the configured threshold.' },
    { id: 3, name: 'WAN packet loss', condition: 'wan_loss', category: 'internet', urgency: 'warning', device_id: 1, threshold: 3, hold_seconds: 300, cooldown_seconds: 3600, enabled: true,
      state: 'clear', since: demoSeconds - day, value: 0, observed_at: demoSeconds, reason: 'No sustained synthetic packet loss.' },
    // The demo's newest completed speed test finished 25 hours ago: stale, so the rule awaits evidence rather than reading as clear.
    { id: 4, name: 'Speed test below plan', condition: 'speed_below_plan', category: 'internet', urgency: 'warning', device_id: 0, threshold: 80, hold_seconds: 0, cooldown_seconds: 86400, enabled: true,
      state: 'unknown', since: null, value: null, observed_at: null,
      reason: 'The latest completed Cloudflare speed test is more than 24 hours old; a stale test is never evidence, and nothing runs tests on a schedule. Run a new test against Cloudflare' },
    { id: 5, name: 'Gateway memory', condition: 'memory_use', category: 'system', urgency: 'info', device_id: 1, threshold: 90, hold_seconds: 900, cooldown_seconds: 3600, enabled: true,
      state: 'clear', since: demoSeconds - day, value: 41.2, observed_at: demoSeconds, reason: 'Below the configured threshold.' },
    { id: 6, name: 'Lounge roaming', condition: 'roam_rate', category: 'wifi', urgency: 'warning', device_id: 3, threshold: 30, hold_seconds: 300, cooldown_seconds: 3600, enabled: true,
      state: 'clear', since: demoSeconds - day, value: 2, observed_at: demoSeconds, reason: 'Below the configured threshold.' },
  ],
  incidents: [{ id: 1, rule_id: 2, rule_name: 'Sustained WAN latency', device_id: 1, device_name: devices[0].name, condition: 'wan_latency', category: 'internet', urgency: 'warning',
    state: 'resolved', started_at: demoSeconds - 3900, resolved_at: demoSeconds - 3600, value: 86, delivery_state: 'not_configured', delivery_error: '' }],
  delivery: { configured: false, host: '', enabled: false, last_attempt_at: null, last_success_at: null, last_error: '' },
  channels: [], private_ntfy: { allowed: false, changed_at: null, changed_by: '' }, push: { removed: [] },
}

// When the demo's plan was raised to 1000/200; tests since then ran under it.
const demoPlanRevision = demoNow - 14 * day * 1000

// Six weeks of occasional manual tests under a 600/200 Mbit/s plan, raised to
// 1000/200 two weeks ago, with one failed attempt: enough to read a trend
// against the plan in force at each test. They are recorded under the default
// provider's name and fixed origin, the only source whose results are read
// against the plan; the method says they are illustrations, and nothing was sent.
const demoSpeed = [
  [1, 912, 204], [3, 948, 211], [6, 871, 198], [9, 0, 0], [12, 934, 207], [15, 602, 188],
  [19, 588, 196], [23, 541, 201], [27, 612, 199], [31, 579, 192], [36, 604, 210], [41, 596, 205],
] as const
export const speedTests: SpeedTestCollection = {
  jobs: demoSpeed.map(([daysAgo, down, up], index) => {
    const failed = down === 0
    // An hour apart per row, starting an hour back, so even the newest finished more than 24 hours before demoNow.
    const created = demoNow - daysAgo * day * 1000 - (index + 1) * 3_600_000
    return { id: `demo-speed-${index}`, plan_id: 'demo-read-only', state: failed ? 'failed' : 'completed', phase: failed ? 'failed' : 'complete',
      progress_percent: failed ? 40 : 100,
      provider: 'Cloudflare', method: 'illustrative result', provenance: 'controller-host', endpoint: 'https://speed.cloudflare.com', estimated_bytes: 0,
      created_at: created, finished_at: created + 30_000,
      download_mbps: failed ? null : down, upload_mbps: failed ? null : up, idle_latency_ms: failed ? null : 16 + (index % 3),
      idle_jitter_ms: failed ? null : 1.8 + (index % 3) * .2,
      loaded_latency_ms: null, loaded_jitter_ms: null, bytes_downloaded: 0, bytes_uploaded: 0,
      error: failed ? 'Synthetic example: the provider did not answer within 30 seconds.' : null,
      contracted_download_mbps: daysAgo < 14 ? 1000 : 600, contracted_upload_mbps: 200,
      contracted_plan_revision: daysAgo < 14 ? demoPlanRevision : demoPlanRevision - 28 * day * 1000,
    }
  }), active: null,
  test: { plan_id: 'demo-read-only', provider: 'Synthetic example', method: 'illustrative result', provenance: 'controller-host', endpoint: 'speed.example.invalid',
    download_endpoint: '', upload_endpoint: '', estimated_bytes: 0, max_duration_seconds: 0 }, limits: { max_history: 500 },
  disclosure: { vantage_point: 'demo', router_management_calls: false, router_changes: false, saturation_warning: 'Speed tests cannot run in the isolated demo.', privacy: 'All results are generated locally; nothing is sent to a provider.' },
  contracted_plan: { download_mbps: 1000, upload_mbps: 200, updated_at: demoPlanRevision, updated_by: 'demo-owner' },
  // The newest completed demo test (index 0) is the one the decision judged.
  below_plan_evidence: { usable: false, job_id: 'demo-speed-0',
    reason: 'The latest completed Cloudflare speed test is more than 24 hours old; a stale test is never evidence, and nothing runs tests on a schedule. Run a new test against Cloudflare' },
}
