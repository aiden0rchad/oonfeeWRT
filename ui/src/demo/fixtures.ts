import type {
  Client, ClientReport, ClientReportRow, Dashboard, DashboardAccessPoint, DashboardMetric, Device, DeviceDetail, DeviceTrend, DeviceTrends, DeviceVitals, EventRow, InferredType, PortFault, PortSetting, SwitchPort, SwitchPortsResult,
  NeighbourBSS, NeighbourDevice, NeighbourResult, PolicyCapability, PolicyMaster, PolicyRow, PolicySet, RadioChannelAnalysis, RadioClientCount, RadiosResponse, RadioScanBSS, ReportFigure, RoamPair, RoamReport, RoamRow, RouterReport, Series, Site, SpeedTestCollection,
  MeshHealthResult, RoamingAP, RoamingFlag, RoamingFlags, RoamingStatusResult, RoamingTally, SignalCell, SignalMatrix, StickyCandidate, StickyView, SteeringNode, SteeringStatusResult, TopologyEdge, TopologySnapshot, WiFiQuality, WiFiQualityRadio,
} from '../lib/api'
import demoScans from './radioScans.json'
import type { AlertResponse } from '../lib/alerts'
import type { SNMPPort, SNMPTargets } from '../lib/snmp'
import type { AdGuardConfig, AdGuardHistory, AdGuardHistoryRange, AdGuardHour, MQTTSetting } from '../lib/integrations'
import type { CablingLeftOut, CablingNotConsidered, CablingProposals, ControllerUpdateStatus, PortVLANs, RackLayout, TopologyEvidence, TopologyTunnel, TopologyWireGuardState, WireGuardPeer, WireGuardPeersResult } from '../lib/api'

// Original synthetic fixtures. No captured controller responses or identities.
// Locally administered MAC addresses and RFC 5737 documentation networks only.
export const demoNow = Math.floor(Date.now() / 300_000) * 300_000
export const demoSeconds = demoNow / 1000
const day = 86_400
/** Locally administered (02:…), so no vendor can be read from any demo address. */
export const demoMAC = (id: number) => `02:00:5e:10:${(id >> 8).toString(16).padStart(2, '0')}:${(id & 255).toString(16).padStart(2, '0')}`

/** Seconds since the poll the offline device last answered. */
const offlineFor = 3 * 3600
/** When an operator paused polling of the Gallery access point. */
export const demoPausedAt = demoSeconds - 26 * 3600

/**
 * The fleet, by fixed id: a gateway, three switches (the core one with sixteen ports), and eight access points, two of
 * them mesh points with no cable whose backhaul runs over 802.11s through the Library access point. The Lab switch
 * stopped answering `offlineFor` ago, polling of the Gallery access point is paused, and the Upstairs access point is
 * monitor-only: the controller reads it and writes nothing to it.
 */
const fleet: Array<[name: string, role: string, functions: NonNullable<Device['functions']>, firmware: string]> = [
  ['Studio gateway', 'gateway', ['gateway', 'switch'], '25.12.0'],
  ['Workspace access point', 'ap', ['ap'], '25.12.0'],
  ['Lounge access point', 'ap', ['ap'], '25.12.0'],
  ['Lab switch', 'switch', ['switch'], '24.10.4'],
  ['Core switch', 'switch', ['switch'], '25.12.0'],
  ['Library access point', 'ap', ['ap'], '25.12.0'],
  ['Garden mesh point', 'ap', ['ap'], '25.12.0'],
  ['Workshop mesh point', 'ap', ['ap'], '24.10.4'],
  ['Gallery access point', 'ap', ['ap'], '25.12.0'],
  ['Upstairs access point', 'ap', ['ap'], '24.10.4'],
  ['Annex switch', 'switch', ['switch'], '25.12.0'],
  ['Reception access point', 'ap', ['ap'], '25.12.0'],
]
const LAB = 4, CORE = 5, LIBRARY = 6, GARDEN = 7, WORKSHOP = 8, GALLERY = 9, UPSTAIRS = 10, ANNEX = 11, RECEPTION = 12
export const demoMeshPoints = [LIBRARY, GARDEN, WORKSHOP]
/** Each device's upstream device, the port on that device, and the medium: what the topology and client paths follow. */
const uplinkOf: Record<number, [parent: number, port: string, medium: TopologyEdge['medium']]> = {
  [CORE]: [1, 'lan1', 'wired'], [LAB]: [1, 'lan2', 'wired'], 2: [CORE, 'lan3', 'wired'], 3: [CORE, 'lan4', 'wired'],
  [LIBRARY]: [CORE, 'lan5', 'wired'], [ANNEX]: [CORE, 'lan6', 'wired'], [GALLERY]: [CORE, 'lan7', 'wired'], [RECEPTION]: [CORE, 'lan8', 'wired'],
  [UPSTAIRS]: [ANNEX, 'eth0.1', 'wired'], [GARDEN]: [LIBRARY, 'phy0-mesh0', 'mesh'], [WORKSHOP]: [GARDEN, 'phy0-mesh0', 'mesh'],
}
/** How each switch's ports are read: DSA user ports, or a swconfig switch (the Annex and the older Lab switch). */
const switchSource: Record<number, NonNullable<Device['switch_ports']>> = { 1: 'dsa', [CORE]: 'dsa', [ANNEX]: 'swconfig', [LAB]: 'swconfig' }
/** A device and every device above it, up to the gateway. */
export function uplinkChain(id: number): number[] {
  const chain = [id]
  while (uplinkOf[chain.at(-1)!]) chain.push(uplinkOf[chain.at(-1)!][0])
  return chain
}
/** How a device reaches the device above it. */
export const uplinkMedium = (id: number) => uplinkOf[id][2]

const clientNames = ['Design laptop', 'Desk workstation', 'Prototype lab', 'Guest tablet', 'Meeting display', 'Studio printer', 'Media bridge', 'Archived test phone']
/** Each associated client's band. Meeting display is heard on two BSSes of its access point at once, so, as the controller does,
 *  it carries no band and no RF reading: the association is ambiguous. */
const clientBands: Array<Client['band']> = ['5g', '5g', '2g', '2g']
/** What the controller's classifier answers for each name (internal/clienttype). Every demo MAC is locally administered, so
 *  no vendor is ever read: a guess here can only come from a hostname rule, and a name no rule matches is unknown for that reason. */
const laptopRule = 'name has the word "laptop", "desktop", "notebook", "workstation" or "pc"'
const unmatched: InferredType = { kind: 'unknown', evidence: 'none', unknown_reason: 'locally_administered' }
const byRule = (kind: InferredType['kind'], rule: string): InferredType => ({ kind, evidence: 'hostname_rule', rule })
const clientTypes: InferredType[] = [
  byRule('computer', laptopRule), byRule('computer', laptopRule), unmatched, byRule('tablet', 'name has the word "tablet"'),
  unmatched, byRule('printer', 'name has the word "printer"'), unmatched, byRule('phone', 'name has the word "phone"'),
]
const namedClients: Client[] = clientNames.map((name, index) => ({
  // The guest tablet is on the guest network's 198.51.100.0/25; generated guests start at .20.
  mac: demoMAC(index + 32), name, ipv4: index === 3 ? '198.51.100.10' : `192.0.2.${index + 40}`, first_seen: demoSeconds - (index + 2) * day,
  last_seen: demoSeconds - (index === 7 ? 4 * 3600 : 0), blocked: false,
  connection: index < 5 || index === 7 ? 'wireless' : 'unknown', online: index !== 7,
  ...(index < 4 ? { signal: -45 - index * 6, tx_retry_pct: 1.2 + index * .8, device_id: index < 3 ? 2 : 3, band: clientBands[index] } : {}),
  ...(index === 4 ? { device_id: 3, association_ambiguous: true, band_unknown: 'ambiguous' as const } : {}),
  // Online and reported by no access point: the controller says so rather than leaving the screen to guess.
  ...(index === 5 || index === 6 ? { band_unknown: 'no_live_association' as const } : {}),
  scope: 'local', group: index === 3 ? 'Guests' : 'Studio', inferred_type: clientTypes[index],
}))

/** A reproducible fraction in [0, 1) for client `n`: the same list on every load. */
const frac = (n: number, salt: number) => ((Math.imul(n + 1, 2654435761) ^ Math.imul(salt + 7, 40503)) >>> 0) % 10_007 / 10_007
/** What a generated client is called and what the classifier makes of the name. Wired things sit on switch ports. */
const things: Array<[word: string, type: InferredType, wired: boolean, band?: '2g']> = [
  ['laptop', byRule('computer', laptopRule), false], ['phone', byRule('phone', 'name has the word "phone"'), false],
  ['laptop', byRule('computer', laptopRule), false], ['phone', byRule('phone', 'name has the word "phone"'), false],
  ['tablet', byRule('tablet', 'name has the word "tablet"'), false], ['TV', byRule('tv', 'name has the word "tv"'), false],
  ['phone', byRule('phone', 'name has the word "phone"'), false], ['speaker', byRule('speaker', 'name has the word "speaker"'), false, '2g'],
  ['camera', byRule('camera', 'name has the word "camera" or "cctv"'), true], ['thermostat', byRule('smart_home', 'name has the word "thermostat"'), false, '2g'],
  ['laptop', byRule('computer', laptopRule), false], ['desktop', byRule('computer', laptopRule), true],
  ['sensor', unmatched, false, '2g'], ['display panel', unmatched, false], ['phone', byRule('phone', 'name has the word "phone"'), false],
  ['badge reader', unmatched, true], ['projector', unmatched, false], ['printer', byRule('printer', 'name has the word "printer"'), true],
]
/** Where a generated client is, which access point serves that place, and which switch its cable reaches. Gallery
 *  clients join Reception while the Gallery access point's polling is paused; the Archive is mostly powered off. */
const places: Array<[place: string, ap: number, switchPort: [number, string]]> = [
  ['Studio', 2, [CORE, 'lan9']], ['Bench', 2, [CORE, 'lan10']], ['Hall', 3, [CORE, 'lan11']], ['Library', LIBRARY, [CORE, 'lan12']],
  ['Garden', GARDEN, [CORE, 'lan14']], ['Workshop', WORKSHOP, [CORE, 'lan14']], ['Reception', RECEPTION, [CORE, 'lan15']],
  ['Gallery', RECEPTION, [CORE, 'lan16']], ['Annex', UPSTAIRS, [ANNEX, 'lan3']], ['Archive', UPSTAIRS, [ANNEX, 'lan4']],
]
/** The switch port each online wired client's cable is seen on, by MAC. */
export const wiredPort = new Map<string, [number, string]>([[namedClients[5].mac, [CORE, 'lan9']], [namedClients[6].mac, [CORE, 'lan10']]])
/** The access point each generated wireless client's place is served by, so one that left keeps where it was last seen. */
const placeAP = new Map<string, number>()
const seenNames = new Map<string, number>()
let guests = 0
const generatedClients: Client[] = Array.from({ length: 132 }, (_, n): Client => {
  const index = n + 8
  const [word, type, wired, onlyBand] = things[(n * 7 + Math.floor(n / things.length)) % things.length]
  const [place, apID, port] = places[(n * 3 + Math.floor(n / 10)) % places.length]
  const base = `${place} ${word}`
  const count = (seenNames.get(base) ?? 0) + 1
  seenNames.set(base, count)
  // Guests are on their own network (198.51.100.0/25, see site.networks). The monitor-only Upstairs access point carries
  // only the networks configured on it by hand, not the guest network, so nobody there is a guest.
  const guest = !wired && apID !== UPSTAIRS && (word === 'phone' || word === 'tablet') && frac(n, 1) < .35
  const online = place === 'Archive' ? frac(n, 2) < .3 : frac(n, 2) > .08
  const roll = frac(n, 3)
  const row: Client = {
    mac: demoMAC(index + 32), name: count > 1 ? `${base} ${count}` : base,
    ipv4: guest ? `198.51.100.${20 + guests++}` : `192.0.2.${40 + index}`, first_seen: demoSeconds - Math.round((1 + frac(n, 4) * 58) * day),
    last_seen: online ? demoSeconds : demoSeconds - Math.round((1 + frac(n, 5) * 70) * 3600), blocked: false,
    connection: wired ? 'unknown' : 'wireless', online, scope: 'local', group: guest ? 'Guests' : place === 'Studio' || place === 'Bench' ? 'Studio' : 'Shared spaces',
    inferred_type: type,
  }
  if (!wired) placeAP.set(row.mac, apID)
  if (!online) return row
  if (wired) {
    wiredPort.set(row.mac, port)
    return { ...row, band_unknown: 'no_live_association' }
  }
  // One association in twenty-five could not be read whole in the last poll: the client is there, its band is not known.
  if (roll > .96) return { ...row, device_id: apID, band_unknown: 'incomplete_read' }
  const band = onlyBand ?? (roll < .64 ? '5g' : '2g')
  return { ...row, device_id: apID, band, signal: Math.round(-41 - frac(n, 6) * 36), tx_retry_pct: Math.round((.6 + frac(n, 7) * 9) * 10) / 10 }
})
/** The Lounge access point's last poll could not read its station set whole (see dashboard wireless_clients_unknown_on).
 *  As the controller serves that state, its clients keep the access point and signal their recent RSSI shows, but no band:
 *  a band is only ever served from a complete live read. Their last known bands still shape the per-radio history. */
const lastKnownBand = new Map<string, NonNullable<Client['band']>>()
export const clients: Client[] = [...namedClients, ...generatedClients].map((client) => {
  if (!client.online || client.device_id !== 3 || client.association_ambiguous) return client
  if (client.band) lastKnownBand.set(client.mac, client.band)
  const { band: _band, ...rest } = client
  return { ...rest, band_unknown: 'incomplete_read' as const }
})

/** The demo device whose access list predates the /proc/stat grant (the Lounge access point). */
const CPU_REFUSED = 3
/** The demo device with no thermal zone (the core switch): its temperature is unavailable because there is no sensor. */
const NO_SENSOR = CORE

/** A device's hottest thermal zone, in °C, at `ts`. The Workshop access point has been heating up for the last three
 *  hours and is past its 80 °C rule; the rest sit in the 40s and 50s and follow the day's traffic a little. */
function demoTemp(ts: number, id: number): number {
  const wave = Math.sin(ts / 3600 + id) * .5 + Math.sin(ts / 713 + id * 2) * .25
  const rush = Math.pow(Math.max(0, Math.sin(ts / day * Math.PI * 2 - 1)), 2)
  if (id === WORKSHOP) return 68 + rush * 3 + wave + Math.min(16, Math.max(0, (ts - (demoSeconds - 3 * 3600)) / 3600 * 6))
  return 44 + (id % 6) * 2 + (id === 1 ? 6 : 0) + rush * 4 + wave * 1.5
}

/** The temperature vitals of each device's newest poll: measured, waiting (zones just listed after a restart), refused by
 *  an older access list, or no sensor at all. Never 0 for none. */
function demoTempVitals(id: number, asOf: number): Pick<DeviceVitals, 'temp_c' | 'temp_sensor' | 'temp_state' | 'temp_reason'> {
  if (id === 2) return { temp_state: 'waiting', temp_reason: 'the router’s thermal zones were listed on this poll; the first reading follows on the next poll' }
  if (id === CPU_REFUSED) return { temp_state: 'unavailable', temp_reason: 'the router’s access list does not let the controller read its thermal zones; refreshing controller access on this device installs the current list, which grants it' }
  if (id === NO_SENSOR) return { temp_state: 'unavailable', temp_reason: 'the router lists no thermal zone, so it has no temperature sensor the controller can read' }
  // As the daemon does: a paused or unanswering device's last figure is withdrawn, not shown as current.
  if (id === GALLERY) return { temp_state: 'unavailable', temp_reason: 'the device is paused, so there is no current temperature' }
  if (id === LAB) return { temp_state: 'unavailable', temp_reason: 'the router did not answer the last poll, so there is no current temperature' }
  return { temp_c: Math.round(demoTemp(asOf, id)), temp_sensor: id === 1 ? 'cpu-thermal' : 'soc-thermal', temp_state: 'measured' }
}


/** What each device's newest successful poll measured, relative to the demo clock. The Workspace access point has no memory
 *  total, the Lounge access point could not count its stations (so it has no split by band either), the offline switch's
 *  values are the older ones it last reported, and the paused access point's are from its last poll before the pause.
 *  Demo radio0 is 5 GHz and radio1 2.4 GHz. CPU: the Lounge access point is on an older access list that does not grant
 *  /proc/stat (unavailable), the Workspace access point has just restarted (first reading only), the rest are measured. */
function demoVitals(id: number, functions: NonNullable<Device['functions']>): DeviceVitals {
  const base = demoBaseVitals(id, functions)
  return { ...base, ...demoTempVitals(id, base.as_of) }
}

function demoBaseVitals(id: number, functions: NonNullable<Device['functions']>): DeviceVitals {
  const online = clients.filter((client) => client.online && client.device_id === id)
  const on = (band: string) => online.filter((client) => client.band === band).length
  const split: RadioClientCount[] = [{ radio_key: 'radio0', band: '5g', clients: on('5g') }, { radio_key: 'radio1', band: '2g', clients: on('2g') }]
  const uptime = (12 + id * 3) * day + id * 1800
  const cpu = (pct: number) => ({ cpu_pct: pct, cpu_state: 'measured' as const })
  switch (id) {
    case 1: return { as_of: demoSeconds - 20, uptime_s: 41 * day + 5 * 3600, load1: 0.42, mem_pct: 38, ...cpu(23), clients: 0, radio_clients: [] }
    case 2: return { as_of: demoSeconds - 35, uptime_s: 95, load1: 0.18, mem_pct: null, cpu_state: 'settling',
      cpu_reason: 'the router restarted since the last reading; CPU use follows on the next poll', clients: online.length, radio_clients: split }
    case CPU_REFUSED: return { as_of: demoSeconds - 50, uptime_s: uptime, load1: 0.09, mem_pct: 47, cpu_state: 'unavailable',
      cpu_reason: 'the router’s access list does not let the controller read /proc/stat; refreshing controller access on this device installs the current list, which grants it',
      clients: null, radio_clients: null }
    case LAB: return { as_of: demoSeconds - offlineFor, uptime_s: 6 * day + 1800, load1: 0.03, mem_pct: 31, ...cpu(4), clients: 0, radio_clients: [] }
    case GALLERY: return { as_of: demoPausedAt, uptime_s: 9 * day, load1: 0.11, mem_pct: 44, ...cpu(7), clients: 0, radio_clients: split.map((radio) => ({ ...radio, clients: 0 })) }
    default: return functions.includes('ap')
      ? { as_of: demoSeconds - 15 - id * 4, uptime_s: uptime, load1: Math.round((.08 + online.length * .02) * 100) / 100, mem_pct: 36 + id * 2, ...cpu(Math.min(96, 6 + online.length * 2 + (id === WORKSHOP ? 86 : 0))), clients: online.length, radio_clients: split }
      : { as_of: demoSeconds - 15 - id * 4, uptime_s: uptime, load1: 0.05 + id / 100, mem_pct: 22 + id, ...cpu(3 + id % 5), clients: 0, radio_clients: [] }
  }
}

export const devices: Device[] = fleet.map(([name, role, functions, release], index) => {
  const id = index + 1
  const status: Device['status'] = id === LAB ? 'offline' : id === GALLERY ? 'paused' : 'online'
  return {
    id, name, role, functions, mac: demoMAC(id), host: `192.0.2.${id}`, management_mode: id === UPSTAIRS ? 'monitor_only' : 'managed', adopted: true,
    adopted_at: demoSeconds - (45 - index * 2) * day, class: id === 1 ? 'A' : 'B', firmware: `OpenWrt ${release}`,
    last_seen: id === LAB ? demoSeconds - offlineFor : id === GALLERY ? demoPausedAt : demoSeconds, poll_state: 'baseline',
    status, ...(id === GALLERY ? { paused_at: demoPausedAt } : {}), ...(switchSource[id] ? { switch_ports: switchSource[id] } : {}),
    tier: 'baseline', vitals: demoVitals(id, functions),
  }
})
const isAP = (device: Device) => device.functions?.includes('ap') ?? false
/** When a device's polls stop: the offline switch stopped answering, the paused access point is not asked. */
const silentFrom = (id: number) => id === LAB ? demoSeconds - offlineFor : id === GALLERY ? demoPausedAt : Infinity
export function assertRange(from: number, to: number, unit = 1) {
  if (!Number.isSafeInteger(from) || !Number.isSafeInteger(to) || from < 0 || to <= from || to - from > 31 * day * unit) {
    throw new Error('Demo time ranges must be finite, ordered, and no longer than 31 days.')
  }
}

/** A fixed, made-up WireGuard public key: 32 bytes in standard base64. No real key is used. */
function demoWGKey(n: number) { return btoa(String.fromCharCode(...Array.from({ length: 32 }, (_, i) => (n * 53 + i * 29 + 7) & 255))) }
/** The gateway's WireGuard peers (Phase 33): one in use with a threshold, one past its threshold since its traffic stopped,
 *  one idle with none, which is never judged, and (Phase 34) a LAN client in use. `quietFor` is how long ago its
 *  counters last moved. */
const demoWGPeers = [
  { key: demoWGKey(1), handshakeAge: 70, quietFor: 0, threshold: 15 as number | null, rx: 1_843_000_000, tx: 421_000_000, scale: 1 },
  { key: demoWGKey(2), handshakeAge: 2 * 3600 + 600, quietFor: 2 * 3600 + 600, threshold: 15 as number | null, rx: 9_210_000_000, tx: 3_090_000_000, scale: 2.4 },
  { key: demoWGKey(3), handshakeAge: 9 * 3600, quietFor: 9 * 3600, threshold: null as number | null, rx: 120_400_000, tx: 30_900_000, scale: .15 },
  { key: demoWGKey(4), handshakeAge: 40, quietFor: 0, threshold: null as number | null, rx: 52_000_000, tx: 9_400_000, scale: .1 },
]
const demoWGSeriesKey = (key: string) => `wg0 ${key}`
/** A peer's rate is from its counters between two reads: zero once they stop moving, never a gap. */
function demoWGRate(kind: string, ts: number, key: string) {
  const peer = demoWGPeers.find((p) => demoWGSeriesKey(p.key) === key)
  if (!peer || ts >= demoSeconds - peer.quietFor) return 0
  const rush = Math.pow(Math.max(0, Math.sin(ts / day * Math.PI * 2 - 1)), 2)
  const base = (30_000 + rush * 380_000 + Math.max(0, Math.sin(ts / 900)) * 60_000) * peer.scale
  return kind === 'wg_peer_rx_bps' ? base : base * .28
}

const metricKinds = new Set([
  'iface_rx_bps', 'iface_tx_bps', 'site_wan_latency_ms', 'site_wan_loss_pct', 'site_wan_up',
  'sys_load1', 'sys_mem_pct', 'sys_cpu_pct', 'sys_temp_c', 'radio_utilization_pct', 'radio_interference_pct',
  'radio_rx_airtime_pct', 'radio_tx_airtime_pct', 'radio_retry_delta_pct', 'radio_tx_fail_delta_pct', 'radio_signal_avg_dbm', 'radio_clients',
  'port_carrier', 'port_speed_mbps', 'port_rx_errors', 'port_tx_errors', 'wg_peer_rx_bps', 'wg_peer_tx_bps',
])

/** Online stations per access point, as the clients list places them. */
const stationCount = new Map<number, number>()
for (const client of clients) if (client.online && client.device_id != null) stationCount.set(client.device_id, (stationCount.get(client.device_id) ?? 0) + 1)
/** Online stations per radio with a known band, as the clients list places them: the newest hour of each radio's series. */
const radioCount = new Map<string, number>()
for (const client of clients) {
  const band = client.band ?? lastKnownBand.get(client.mac)
  if (!client.online || client.device_id == null || !band) continue
  const key = `${client.device_id}:${band === '5g' ? 'radio0' : 'radio1'}`
  radioCount.set(key, (radioCount.get(key) ?? 0) + 1)
}
/** Three consecutive five-minute buckets in which WAN latency stayed past the alert threshold: long enough for the rule's
 *  300-second hold, so the incident opened after the first and resolved when the fourth came back under (log line too). */
const latencySpike = demoSeconds - 3900
const latencySpikeEnd = latencySpike + 900
/** The Lounge access point could not count its stations in the last hour, so nothing per station is stored for it then. */
const uncounted = (id: number, ts: number) => id === 3 && ts >= demoSeconds - 3600

function metricValue(kind: string, ts: number, id: number, key = '') {
  const wave = Math.sin(ts / 3600 + id) * .5 + Math.sin(ts / 713 + id * 2) * .25
  const rush = Math.pow(Math.max(0, Math.sin(ts / day * Math.PI * 2 - 1)), 2)
  // A switch port carries a share of the traffic: the lower the port number, the busier (lan1 is the core uplink).
  const share = /^lan\d+$/.test(key) ? 1.6 / (1 + Number(key.slice(3)) * .45) : 1
  const busy = Math.min(1.6, .55 + (stationCount.get(id) ?? 0) / 22)
  switch (kind) {
    case 'iface_rx_bps': return (7_000_000 + rush * 14_000_000 + wave * 2_000_000) * share
    case 'iface_tx_bps': return (1_800_000 + rush * 4_000_000 + wave * 500_000) * share
    case 'site_wan_latency_ms': return ts >= latencySpike && ts < latencySpikeEnd ? 86 : 15 + rush * 8 + wave * 3
    case 'site_wan_loss_pct': return Math.floor(ts / 300) % 103 === 0 ? .4 : 0
    case 'site_wan_up': return 1
    // A port's history (Phase 28b): link held, except the half-duplex core port, which drops now and then; errors only
    // on the two half-duplex ports, counted per reading.
    case 'port_carrier': {
      // The Lab switch's history is from before it stopped answering: its first four ports had link.
      const link = id === LAB ? (Number(key.split(':')[1]) < 4 ? 'up' : 'down') : demoPortLink(id, key)
      if (link !== 'up') return 0
      // Phase 29: the half-duplex core port flaps in the last hour, dropping on every third read.
      if (id === CORE && key === 'lan8' && ts >= demoSeconds - 3900) return Math.floor(ts / 300) % 3 === 0 ? 0 : 1
      return id === CORE && key === 'lan8' && Math.floor(ts / 300) % 37 === 0 ? 0 : 1
    }
    // Phase 29: the core switch's lan6 negotiated 1 Gb/s until two days ago and 100 Mb/s since.
    case 'port_speed_mbps': return id === CORE && key === 'lan6' && ts < demoSeconds - 2 * day ? 1000 : demoPortSpeed(id, key).speed_mbps ?? 0
    case 'port_rx_errors': return demoPortSpeed(id, key).duplex === 'half' ? Math.round(1 + rush * 6 + Math.max(0, wave) * 4) : 0
    case 'port_tx_errors': return demoPortSpeed(id, key).duplex === 'half' ? Math.round(rush * 3) : 0
    case 'sys_load1': return .25 + rush * .35 + wave * .12
    case 'sys_mem_pct': return 30 + (id % 7) * 4 + rush * 7 + wave * 2
    case 'sys_cpu_pct': return Math.min(97, (6 + (id % 5) * 2 + rush * 14 + wave * 3) * (id === 1 ? 1.6 : 1))
    case 'sys_temp_c': return demoTemp(ts, id)
    case 'wg_peer_rx_bps': case 'wg_peer_tx_bps': return demoWGRate(kind, ts, key)
    case 'radio_utilization_pct': return (14 + (id % 5) * 3 + rush * 15 + wave * 4) * busy
    case 'radio_interference_pct': return 3.5 + rush * 2 + wave
    case 'radio_retry_delta_pct': return (2.5 + rush * 3 + wave) * (id === GARDEN || id === WORKSHOP ? 1.8 : 1)
    case 'radio_rx_airtime_pct': return 12 + rush * 9 + wave * 2
    case 'radio_tx_airtime_pct': return 8 + rush * 6 + wave
    case 'radio_tx_fail_delta_pct': return .3 + rush * .2
    case 'radio_signal_avg_dbm': return -52 + wave * 6
    // Stations per radio: the newest hour is exactly what the clients list holds; earlier buckets rise and fall around it.
    case 'radio_clients': {
      const now = radioCount.get(`${id}:${key}`) ?? 0
      return ts >= demoSeconds - 3600 ? now : Math.max(0, now + Math.round(Math.sin(ts / 5400 + id + (key === 'radio1' ? 2 : 0)) * 1.4))
    }
    default: throw new Error('This metric is not part of the isolated demo.')
  }
}

export function series(kind: string, deviceID: number, key: string, from: number, to: number, askHourly = false): Series {
  assertRange(from, to)
  if (!devices.some((device) => device.id === deviceID) || !metricKinds.has(kind)) throw new Error('Unknown demo series source.')
  // The Lounge access point's access list refuses /proc/stat: a CPU chart asked for it gets no points, as the
  // controller answers for a kind it never stored, rather than a figure.
  if (kind === 'sys_cpu_pct' && deviceID === CPU_REFUSED) return { device_id: deviceID, kind, key, resolution: to - from > 7 * day ? '1h' : '5m', points: [] }
  const hourly = askHourly || to - from > 7 * day
  const keys = catalog(deviceID).series[kind]
  // A series never stored (a swconfig port with no reported speed, a port with no traffic history) answers empty, as
  // the controller does for a known kind.
  if (!keys?.includes(key)) return { device_id: deviceID, kind, key, resolution: hourly ? '1h' : '5m', points: [] }
  const step = hourly ? 3600 : 300
  const points: Series['points'] = []
  for (let ts = Math.ceil(from / step) * step; ts + step <= to; ts += step) {
    // A port's hour is made of the same five-minute readings its shorter ranges show, gaps and all.
    if (kind.startsWith('port_')) {
      const readings: number[] = []
      for (let at = ts; at < ts + step; at += 300) {
        const v = portReading(kind, deviceID, key, at)
        if (v != null) readings.push(v)
      }
      if (readings.length === 0) continue
      const avg = readings.reduce((sum, v) => sum + v, 0) / readings.length
      points.push({ ts, avg, min: Math.min(...readings), max: Math.max(...readings), cnt: readings.length })
      continue
    }
    // A reproducible collection gap, never converted to zero or interpolated.
    if (Math.floor(ts / step) % 211 === 0) continue
    // Nothing is stored before the controller began recording polls.
    if (ts < demoPollHistoryStart) continue
    // Nothing is stored once a device stops answering or its polling is paused.
    if (ts + step > silentFrom(deviceID)) break
    if (kind === 'radio_clients' && uncounted(deviceID, ts)) continue
    const avg = metricValue(kind, ts, deviceID, key)
    const spread = kind === 'site_wan_up' || kind === 'site_wan_loss_pct' ? 0 : Math.abs(avg) * .06
    const cnt = hourly ? 360 : 30
    points.push({ ts, avg, min: avg < 0 ? avg - spread : Math.max(0, avg - spread), max: avg + spread, cnt })
  }
  return { device_id: deviceID, kind, key, resolution: hourly ? '1h' : '5m', points }
}

/** A port's one reading for the five minutes from ts (a switch's ports are read every five minutes), or null for none. */
function portReading(kind: string, deviceID: number, key: string, ts: number): number | null {
  // A reproducible collection gap, never converted to zero or interpolated.
  if (Math.floor(ts / 300) % 211 === 0) return null
  if (ts < demoPollHistoryStart || ts + 300 > silentFrom(deviceID)) return null
  // A speed is stored only beside a reading of link that carried one.
  if (kind === 'port_speed_mbps' && (demoPortSpeed(deviceID, key).speed_mbps == null || metricValue('port_carrier', ts, deviceID, key) === 0)) return null
  return metricValue(kind, ts, deviceID, key)
}

/** When the demo controller began recording polls: earlier periods show the start of history, not an outage. */
export const demoPollHistoryStart = Math.floor((demoSeconds - 20 * day) / 3600) * 3600

function reportFigure(kind: string, deviceID: number, key: string, from: number, to: number, step: number): ReportFigure {
  // Neither observed nor expected before the controller began recording polls.
  const start = Math.max(Math.ceil(from / step) * step, Math.ceil(demoPollHistoryStart / step) * step)
  const end = Math.floor(to / step) * step
  let observed = 0, samples = 0, weighted = 0, peak: number | null = null
  for (let ts = start; ts + step <= end; ts += step) {
    if (Math.floor(ts / step) % 211 === 0) continue
    if (ts + step > silentFrom(deviceID)) continue
    if (kind === 'sys_cpu_pct' && deviceID === CPU_REFUSED) continue
    const cnt = step === 3600 ? 60 : 5
    const avg = kind === 'poll_round_trip_ms' ? 38 + deviceID * 9 + Math.sin(ts / 3600 + deviceID) * 6 : metricValue(kind, ts, deviceID, key)
    observed++
    samples += cnt
    weighted += avg * cnt
    peak = Math.max(peak ?? avg, avg * 1.06)
  }
  return { average: samples ? weighted / samples : null, peak, observed, expected: Math.max(0, (end - start) / step), samples, interval_seconds: step }
}

/** GET /reports/routers for the demo: the Lab switch stopped answering `offlineFor` ago, polling of the Gallery access
 *  point is paused (its windows since are not observed, so its coverage falls and its availability does not), and one
 *  five-minute window in 211 is a controller gap (no poll), which lowers coverage and never availability. Availability
 *  counts five-minute windows at either resolution, as the controller does. */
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
        if (device.id === GALLERY && ts + window > demoPausedAt) continue
        observed++
        polls += 5
        if (device.id === LAB && ts + window > demoSeconds - offlineFor) silent++
      }
      return { device_id: device.id, name: device.name, adopted_at: device.adopted_at!, paused_at: device.paused_at ?? null,
        availability: { value: observed ? (observed - silent) / observed : null, observed, expected: Math.max(0, (end - windowsSince) / window),
          interval_seconds: window, polls, answered: polls - silent * 5, silent: step === window ? silent : null },
        poll_round_trip_ms: reportFigure('poll_round_trip_ms', device.id, '', since, to, step),
        memory_pct: reportFigure('sys_mem_pct', device.id, '', from, to, step),
        cpu_pct: reportFigure('sys_cpu_pct', device.id, '', from, to, step),
        interfaces: catalog(device.id).series.iface_rx_bps.map((key) => ({ key,
          rx_bps: reportFigure('iface_rx_bps', device.id, key, from, to, step), tx_bps: reportFigure('iface_tx_bps', device.id, key, from, to, step) })),
      }
    }) }
}

/** Association history in the demo begins 12 days ago, so the 30-day report shows where its history starts. */
const demoAssociationStart = demoSeconds - 12 * day
/** Share of each named wireless client's observed time it was present; the wired ones (5, 6) have no Wi-Fi history. */
const namedPresence: Record<number, number> = { 0: 0.995, 1: 0.62, 2: 0.88, 3: 0.41, 4: 0.97, 7: 0.12 }
/** Share of the observed time a client was present, or undefined when no Wi-Fi association line is kept for it (wired). */
function presence(index: number): number | undefined {
  if (index < 8) return namedPresence[index]
  const client = clients[index]
  if (client.connection !== 'wireless') return undefined
  return client.online ? .55 + frac(index, 9) * .44 : .04 + frac(index, 9) * .3
}
/** The access point a roaming client moves to from each access point. The Gallery's is paused, so nobody roams to it, and
 *  the monitor-only Upstairs access point carries its own hand-set network, so nobody roams between it and the Studio ones. */
const roamNeighbour: Record<number, number> = { 2: 3, 3: 2, [LIBRARY]: GARDEN, [GARDEN]: LIBRARY, [WORKSHOP]: GARDEN, [RECEPTION]: 2 }
const roamers = clients.flatMap((client, index) => {
  // Where the client is now, or was when it left (the archived phone was last on the Lounge): its newest roam ends there.
  const home = client.device_id ?? (index === 7 ? 3 : placeAP.get(client.mac))
  const moves = index < 8 ? index in namedPresence : ['computer', 'phone', 'tablet'].includes(client.inferred_type?.kind ?? '')
  return home != null && roamNeighbour[home] && client.connection === 'wireless' && moves
    ? [{ index, client, home, every: (index < 8 ? 3 + index : 5 + index % 13) * 3600, until: client.online ? demoSeconds : client.last_seen! }] : []
})

/** A client's WLAN interface on its band: guests are on the second WLAN (ap1). The band is the last one read, so a client
 *  whose current read is incomplete keeps the band it had. */
const wlanIface = (client: Client) => `${(client.band ?? lastKnownBand.get(client.mac)) === '2g' ? 'phy1' : 'phy0'}-ap${client.group === 'Guests' ? 1 : 0}`

/** Every demo roam in [from, to): each roaming client moves between its access point and that one's neighbour every few
 *  hours, never before it was first seen, newest first, and its newest roam (before now, or before it left) ends on the
 *  access point it is on. Even-numbered clients use 802.11r, except guests: the guest network has it off. */
function demoRoams(from: number, to: number, client = '') {
  const roams: RoamRow[] = []
  const ap = (id: number) => devices[id - 1]
  for (const { index, client: owner, home, every, until } of roamers) {
    if (client && owner.mac !== client) continue
    const iface = wlanIface(owner)
    const offset = index * 97
    const newest = Math.ceil((until - offset) / every) - 1
    for (let n = newest; n * every + offset >= Math.max(from, demoAssociationStart, owner.first_seen!); n--) {
      const at = n * every + offset
      if (at >= to) continue
      const [a, b] = (newest - n) % 2 === 0 ? [roamNeighbour[home], home] : [home, roamNeighbour[home]]
      roams.push({ at_ms: at * 1000, client_mac: owner.mac, client_name: owner.name, from_device_id: a, from_name: ap(a).name,
        from_iface: iface, to_device_id: b, to_name: ap(b).name, to_iface: iface, fast_transition: index % 2 === 0 && owner.group !== 'Guests' })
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
    const share = presence(index)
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

/** The switch ports with a stored traffic series: the core switch's busy ones. The Annex switch is a swconfig board,
 *  whose ports have no interface of their own, so nothing is recorded per port. */
const portSeries: Record<number, string[]> = { [CORE]: ['lan1', 'lan2', 'lan3', 'lan4', 'lan5', 'lan6', 'lan7', 'lan8'] }
/** Every DSA port each switch has, and the swconfig boards' VLAN devices. */
const switchPorts: Record<number, string[]> = {
  1: ['wan', 'lan1', 'lan2', 'lan3', 'lan4'], [CORE]: Array.from({ length: 16 }, (_, n) => `lan${n + 1}`),
  [ANNEX]: ['eth0', 'eth0.1'], [LAB]: ['eth0', 'eth0.1', 'eth0.2'],
}

/** The Annex switch's swconfig ports: board.json labels and link states, by port number. */
const annexLabels = ['lan1', 'lan2', 'lan3', 'lan4', 'wan']
const annexLinks: SwitchPort['link'][] = ['up', 'down', 'up', 'down', 'up']

/** Every port key a switch has (the ports view's key: the DSA interface, or "<switch>:<number>" on swconfig). */
function demoPortKeys(id: number): string[] {
  if (switchSource[id] === 'dsa') return switchPorts[id] ?? []
  if (id === ANNEX) return annexLabels.map((_, n) => `switch0:${n}`)
  if (id === LAB) return Array.from({ length: 8 }, (_, n) => `switch0:${n}`)
  return []
}

/** A demo port's current link state. The Lab switch stopped answering, so its ports are unknown now. */
function demoPortLink(id: number, key: string): SwitchPort['link'] {
  if (id === LAB) return 'unknown'
  if (id === ANNEX) return annexLinks[Number(key.split(':')[1])] ?? 'unknown'
  const n = key === 'wan' ? 0 : Number(key.slice(3))
  if (id === 1) return key === 'lan4' ? 'disabled' : key === 'lan3' ? 'down' : 'up'
  return n === 16 ? 'disabled' : n <= 8 ? 'up' : 'down'
}

/** Each up port's negotiated speed and duplex: mostly gigabit, one 2.5 G port, a 100 Mb one, a half-duplex 10 Mb
 *  printer port on the gateway, a half-duplex 100 Mb port on the core switch, a DSA link whose speed the router did not
 *  report, and a swconfig link faster than swconfig can name. */
const demoSpeeds: Record<string, Pick<SwitchPort, 'speed_mbps' | 'duplex' | 'speed_reason'>> = {
  '1:lan2': { speed_mbps: 10, duplex: 'half' },
  [`${CORE}:lan5`]: { speed_mbps: 2500, duplex: 'full' },
  [`${CORE}:lan6`]: { speed_mbps: 100, duplex: 'full' },
  [`${CORE}:lan7`]: { speed_mbps: null, duplex: null, speed_reason: 'The router reported a link but not its speed.' },
  [`${CORE}:lan8`]: { speed_mbps: 100, duplex: 'half' },
  [`${ANNEX}:switch0:2`]: { speed_mbps: null, duplex: 'full', speed_reason:
    'swconfig printed no speed for this link: it names only 10, 100 and 1000 Mb/s, and some switch drivers give none.' },
}

function demoPortSpeed(id: number, key: string): Pick<SwitchPort, 'speed_mbps' | 'duplex' | 'speed_reason'> {
  if (demoPortLink(id, key) !== 'up') return { speed_mbps: null, duplex: null }
  return demoSpeeds[`${id}:${key}`] ?? { speed_mbps: 1000, duplex: 'full' }
}

/**
 * The port alerts (Phase 29), on the core switch: lan8 flaps in the last hour, lan6 fell from 1 Gb/s to 100 Mb/s two
 * days ago, lan12 (no link) still holds a device address, lan11 (no link, an address too) is left out of ghost rules,
 * and the owner set lan3's expected speed. All three rules fire; each has an earlier incident that recovered.
 */
const PORT_RULES = { flapping: 12, degraded: 13, ghost: 14 } as const
const demoPortSettingAt = demoSeconds - 3 * day
const demoPortSettings: Record<string, Partial<PortSetting>> = {
  [`${CORE}:lan3`]: { speed_mbps: 1000, revision: 1, changed_at: demoPortSettingAt, changed_by: 'demo-owner' },
  [`${CORE}:lan11`]: { ghost_opt_out: true, revision: 1, changed_at: demoPortSettingAt + 600, changed_by: 'demo-owner' },
}
const demoGhostMAC = '02:00:00:29:00:12'

function demoPortSetting(id: number, key: string): PortSetting {
  return { speed_mbps: null, expect_empty: false, ghost_opt_out: false, revision: 0, changed_at: null, ...demoPortSettings[`${id}:${key}`] }
}

/** The link changes the last hour's stored readings show between consecutive reads, as the controller counts them;
 *  null with no reading in that hour. */
function demoTransitions(id: number, key: string): number | null {
  if (demoPortLink(id, key) === 'unknown') return null
  const points = series('port_carrier', id, key, demoSeconds - 3600, demoSeconds).points
  if (points.length === 0) return null
  let n = 0
  points.forEach((p, i) => {
    if (p.min !== p.max) n++
    const prev = points[i - 1]
    if (prev && p.ts - prev.ts === 300 && prev.min === prev.max && p.min === p.max && prev.min !== p.min) n++
  })
  return n
}

function demoExpected(id: number, key: string): Pick<SwitchPort, 'expected_speed_mbps' | 'expected_speed_source'> {
  const owner = demoPortSetting(id, key).speed_mbps
  if (owner != null) return { expected_speed_mbps: owner, expected_speed_source: 'owner' }
  const speeds = series('port_speed_mbps', id, key, demoSeconds - 7 * day, demoSeconds, true).points
  return speeds.length ? { expected_speed_mbps: Math.max(...speeds.map((p) => p.max)), expected_speed_source: 'history' } : { expected_speed_mbps: null }
}

function demoFaults(id: number, key: string): PortFault[] {
  if (id !== CORE) return []
  if (key === 'lan8') return [{ rule_id: PORT_RULES.flapping, rule_name: 'Core switch flapping', condition: 'port_flapping', rule_state: 'firing',
    text: `lan8: at least ${demoTransitions(id, key)} link changes seen between polls` }]
  if (key === 'lan6') return [{ rule_id: PORT_RULES.degraded, rule_name: 'Core switch degraded links', condition: 'port_degraded', rule_state: 'firing',
    text: 'lan6 at 100 Mb/s, expected 1 Gb/s (the highest in the last 7 days)' }]
  if (key === 'lan12') return [{ rule_id: PORT_RULES.ghost, rule_name: 'Core switch ghosts', condition: 'port_ghost', rule_state: 'firing',
    text: `lan12 (link down): ${demoGhostMAC}` }]
  return []
}

/** What the port alerts add to one demo port. */
function demoPortAlerts(id: number, key: string): Pick<SwitchPort, 'alert_setting' | 'expected_speed_mbps' | 'expected_speed_source' | 'transitions' | 'faults'> {
  return { alert_setting: demoPortSetting(id, key), ...demoExpected(id, key), transitions: demoTransitions(id, key), faults: demoFaults(id, key) }
}

function demoPortRules(id: number): SwitchPortsResult['port_alert_rules'] {
  return id === CORE ? [
    { id: PORT_RULES.flapping, name: 'Core switch flapping', condition: 'port_flapping', enabled: true, state: 'firing' },
    { id: PORT_RULES.degraded, name: 'Core switch degraded links', condition: 'port_degraded', enabled: true, state: 'firing' },
    { id: PORT_RULES.ghost, name: 'Core switch ghosts', condition: 'port_ghost', enabled: true, state: 'firing' },
  ] : []
}

export function catalog(id: number): { series: Record<string, string[]> } {
  const device = devices.find((item) => item.id === id)
  const radio = device != null && isAP(device)
  const ifaces = id === 1 ? ['wan', 'br-lan'] : ['br-lan', ...(portSeries[id] ?? [])]
  return { series: {
    iface_rx_bps: ifaces, iface_tx_bps: ifaces,
    sys_load1: [''], sys_mem_pct: [''],
    // The Lounge access point's access list refuses /proc/stat, so it has never stored a CPU series.
    ...(id === CPU_REFUSED ? {} : { sys_cpu_pct: [''] }),
    // The same older list refuses the thermal zones, and the core switch has none, so neither has a temperature series.
    ...(id === CPU_REFUSED || id === NO_SENSOR ? {} : { sys_temp_c: [''] }),
    ...(id === 1 ? { site_wan_latency_ms: [''], site_wan_loss_pct: [''], site_wan_up: [''] } : {}),
    ...(id === 1 ? { wg_peer_rx_bps: demoWGPeers.map((p) => demoWGSeriesKey(p.key)), wg_peer_tx_bps: demoWGPeers.map((p) => demoWGSeriesKey(p.key)) } : {}),
    ...(radio ? Object.fromEntries(['radio_utilization_pct', 'radio_interference_pct', 'radio_rx_airtime_pct', 'radio_tx_airtime_pct', 'radio_retry_delta_pct', 'radio_tx_fail_delta_pct', 'radio_signal_avg_dbm', 'radio_clients'].map((kind) => [kind, ['radio0', 'radio1']])) : {}),
    // Per-port history: link and speed for every switch port, errors where the switch counts them (DSA).
    ...(demoPortKeys(id).length ? {
      port_carrier: demoPortKeys(id), port_speed_mbps: demoPortKeys(id).filter((key) => demoPortSpeed(id, key).speed_mbps != null),
      ...(switchSource[id] === 'dsa' ? { port_rx_errors: demoPortKeys(id), port_tx_errors: demoPortKeys(id) } : {}),
    } : {}),
  } }
}

/** The site's two WLANs: the studio network with 802.11r/k/v on both bands, and a guest network on the guest subnet
 *  with k and v only (fast transition is off on the guest network so older phones still join). */
const demoWLANs: Site['wlans'] = [
  { id: 1, ssid: 'Studio demo', bands: ['2g', '5g'], security_mode: 'psk2', pmf: '1', network_id: 1, group_id: 1,
    has_key: true, roaming: { ft: true, ft_over_ds: false, kv: true, ft_with_psk2: true }, hidden: false, isolate: false, max_assoc: 64, allow_uplink: true, enabled: true },
  { id: 2, ssid: 'Studio guests', bands: ['2g', '5g'], security_mode: 'psk2', pmf: '1', network_id: 2, group_id: 1,
    has_key: true, roaming: { ft: false, ft_over_ds: false, kv: true, ft_with_psk2: false }, hidden: false, isolate: true, max_assoc: 32, allow_uplink: false, enabled: true },
]

/** A demo BSS's address: the access point, then the WLAN (one per 16) and the radio (0 for 5 GHz, 1 for 2.4 GHz). The
 *  channel analyser's scans, usteer and the neighbour distribution all name the same BSS by it. */
function bssidOf(id: number, wlanIndex: number, radioIndex: number) {
  return `02:00:5e:30:${id.toString(16).padStart(2, '0')}:${(wlanIndex * 16 + radioIndex).toString(16).padStart(2, '0')}`
}

/** The site's WLANs as each managed access point carries them: section, radio and interface. */
function wlanSections(id: number) {
  const device = devices.find((item) => item.id === id)
  if (!device || !isAP(device) || device.management_mode === 'monitor_only') return []
  return demoWLANs.flatMap((wlan, w) => (['radio0', 'radio1'] as const)
    .filter((radio) => wlan.bands.includes(radio === 'radio0' ? '5g' : '2g'))
    .map((radio) => ({ wlan, radio, section: `oowrt_wlan${wlan.id}_${radio}`, iface: `${radio === 'radio0' ? 'phy0' : 'phy1'}-ap${w}` })))
}

export function deviceDetail(id: number): DeviceDetail {
  const device = devices.find((item) => item.id === id)
  if (!device) throw new Error('Unknown demo device.')
  const radio = isAP(device)
  const sections = wlanSections(id)
  // The monitor-only access point broadcasts networks the controller did not write: it only reads them.
  const foreign = device.management_mode === 'monitor_only'
    ? [{ ssid: 'Upstairs (configured on the router)', iface: 'phy0-ap0', origin: 'foreign' as const }, { ssid: 'Upstairs (configured on the router)', iface: 'phy1-ap0', origin: 'foreign' as const }] : []
  return { ...device, capabilities: {
    Board: { Model: `Synthetic ${device.role} reference device`, Target: 'demo/generic', Release: device.firmware?.replace('OpenWrt ', '') ?? '', Kernel: '6.6' },
    Notes: ['Original demonstration fixture; not a hardware compatibility claim.'],
  }, interfaces: switchPorts[id] ? [...switchPorts[id], 'br-lan'] : ['br-lan', ...(demoMeshPoints.includes(id) ? ['phy0-mesh0'] : [])],
  wan_interface: id === 1 ? 'wan' : null,
  radios: radio ? ['radio0', 'radio1'] : [], stations: clients.filter((client) => client.online && client.device_id === id).map((client) => client.mac),
  degraded: [], broadcast_known: true, owned_sections_known: true, owned_sections: sections.map((item) => item.section),
  broadcasting: [...sections.map((item) => ({ ssid: item.wlan.ssid, iface: item.iface, origin: 'ours' as const, section: item.section })), ...foreign],
  }
}

/** The owner put the Annex switch's ports in the order printed on its case, right to left. */
const annexOrder = ['switch0:3', 'switch0:2', 'switch0:1', 'switch0:0', 'switch0:4']
const annexOrderAt = demoSeconds - 44 * 3600

/** GET /devices/{id}/ports for the demo: the gateway and core switch read as DSA user ports, the Annex switch as a
 *  swconfig switch in the owner's order, and the Lab switch, which stopped answering, with every port unknown. */
export function switchPortsReport(id: number): SwitchPortsResult {
  const device = devices.find((item) => item.id === id)
  if (!device) throw new Error('Unknown demo device.')
  const base = { device_id: id, device_name: device.name, device_mac: device.mac, paused: false, interval_seconds: 300, stale_after_seconds: 900,
    order: { custom: false, revision: 0, changed_at: null, missing: [] }, port_alert_rules: demoPortRules(id) }
  const swconfigGhost = 'A swconfig switch port has no interface of its own, so the forwarding table cannot place a MAC on it'
  const source = switchSource[id]
  if (!source) {
    return { ...base, kind: '', ports: [], read_at: null,
      ...(device.functions?.includes('switch')
        ? { state: 'no_switch' as const, reason: 'When this device was last probed it had neither DSA switch ports nor a swconfig switch.' }
        : { state: 'no_switch_function' as const, reason: 'This device is not given the switch function, so the controller does not read its ports.' }) }
  }
  // The core switch's lan11 and lan12 have no link, yet the bridge's forwarding table still places an address on each.
  const held = (port: string) => id === CORE && (port === 'lan11' || port === 'lan12')
    ? [{ node: `client:${port === 'lan12' ? demoGhostMAC : '02:00:00:29:00:11'}`, kind: 'other' as const, label: port === 'lan12' ? demoGhostMAC : '02:00:00:29:00:11',
      mac: port === 'lan12' ? demoGhostMAC : '02:00:00:29:00:11', confidence: 'inferred' }]
    : []
  const children = (port: string) => [...Object.entries(uplinkOf).filter(([, [parent, at]]) => parent === id && at === port)
    .map(([child]) => { const d = devices[Number(child) - 1]; return { node: `device:${d.mac}`, kind: 'device' as const, label: d.name, mac: d.mac, device_id: d.id, confidence: 'measured' } }), ...held(port)]
  const none = { rx_bytes: null, tx_bytes: null, rx_rate: null, tx_rate: null, trend: [], speed_mbps: null, duplex: null }
  if (source === 'dsa') {
    const names = switchPorts[id]
    const ports = names.map((name): SwitchPort => {
      const recorded = (id === 1 && name === 'wan') || portSeries[id]?.includes(name)
      const rx = recorded ? series('iface_rx_bps', id, name, demoSeconds - day, demoSeconds).points : []
      const tx = recorded ? series('iface_tx_bps', id, name, demoSeconds - day, demoSeconds).points : []
      const txAt = new Map(tx.map((point) => [point.ts, point.avg]))
      const last = (points: typeof rx) => points.length && points.at(-1)!.ts >= demoSeconds - 900 ? points.at(-1)!.avg : null
      // fresh_for_seconds: as the controller gives it, the staleness limit less the read's age (900 - 140).
      return { key: name, name, interface: name, link: demoPortLink(id, name), wan: name === 'wan', ...(name === 'wan' ? {} : { bridge: 'br-lan' }),
        fresh_for_seconds: 760,
        ...demoPortSpeed(id, name),
        ...(id === 1 && name === 'wan' ? { upstream: true } : {}),
        rx_bytes: 4_000_000_000 + name.length * 91_234_567, tx_bytes: 1_200_000_000 + name.length * 31_234_567,
        rx_rate: last(rx), tx_rate: last(tx), trend: rx.map((point) => ({ ts: point.ts, rx: point.avg, tx: txAt.get(point.ts) ?? null })),
        ...(recorded ? {} : { rate_reason: name === 'wan'
          ? 'No rate is recorded for this port: the router reports traffic only for the ports its network configuration uses.'
          : 'No rate is recorded for this port: the router has not reported its traffic yet.' }),
        connected_to: children(name), ...demoPortAlerts(id, name) }
    }).sort((a, b) => Number(b.wan) - Number(a.wan) || a.name.localeCompare(b.name, undefined, { numeric: true }))
    return { ...base, kind: 'dsa', state: 'ok', reason: 'Every port\u2019s link state was read.', read_at: demoSeconds - 140, ports }
  }
  const swconfigReason = 'A swconfig switch port has no interface of its own, so the topology cannot say what is behind it.'
  const rateReason = 'swconfig does not report a port\u2019s traffic in a form the controller reads.'
  if (id === LAB) {
    const hours = Math.round(offlineFor / 3600)
    const ports = Array.from({ length: 8 }, (_, n): SwitchPort => ({ key: `switch0:${n}`, name: `lan${n + 1}`, switch: 'switch0', number: n,
      link: 'unknown', link_reason: `Last read ${hours} hours ago; the router has not answered a port read since.`, wan: false, ...none,
      rate_reason: rateReason, connected_to: [], connected_reason: swconfigReason, ...demoPortAlerts(id, `switch0:${n}`) }))
    return { ...base, kind: 'swconfig', state: 'stale', read_at: demoSeconds - offlineFor, ports, ghost_reason: swconfigGhost,
      reason: `The newest port read is ${hours} hours old; the router has not answered a port read since, so no port\u2019s state is shown as known.` }
  }
  const byKey = new Map(annexLabels.map((name, n): [string, SwitchPort] => [`switch0:${n}`, { key: `switch0:${n}`, name, switch: 'switch0', number: n,
    link: annexLinks[n], wan: name === 'wan', ...none, ...demoPortSpeed(id, `switch0:${n}`), rate_reason: rateReason, connected_to: [], connected_reason: swconfigReason,
    ...demoPortAlerts(id, `switch0:${n}`) }]))
  return { ...base, kind: 'swconfig', state: 'ok', reason: 'Every port\u2019s link state was read.', read_at: demoSeconds - 95, ghost_reason: swconfigGhost,
    ports: annexOrder.map((key) => byKey.get(key)!),
    order: { custom: true, revision: 1, changed_at: annexOrderAt, changed_by: 'demo-owner', missing: [] } }
}

type DemoEvent = Pick<EventRow, 'TS' | 'DeviceID' | 'Category' | 'Severity' | 'Event' | 'Detail'> & { ClientMAC?: string }
/** Two days of the log, newest first: the roams the roam report holds, joins and departures, the Lab switch going
 *  silent, the Gallery's polling paused, a brief WAN latency rise, and the audit trail of the owner's changes. */
function demoEvents(): EventRow[] {
  const since = demoSeconds - 2 * day
  const rows: DemoEvent[] = demoRoams(since, demoSeconds).map((roam) => ({
    TS: roam.at_ms / 1000, DeviceID: roam.to_device_id, Category: 'client', Severity: 'info', Event: 'client.roam', ClientMAC: roam.client_mac,
    Detail: { message: `${roam.client_name} roamed from ${roam.from_name} to ${roam.to_name}${roam.fast_transition ? ' with 802.11r' : ''}.`, from: roam.from_name, to: roam.to_name },
  }))
  clients.forEach((client, index) => {
    if (client.connection !== 'wireless') return
    if (!client.online && client.last_seen != null && client.last_seen >= since) {
      rows.push({ TS: client.last_seen, DeviceID: null, Category: 'client', Severity: 'info', Event: 'client.disconnect', ClientMAC: client.mac,
        Detail: { message: `${client.name} left the network.` } })
    } else if (client.online && client.device_id != null && index % 4 === 1) {
      const at = demoSeconds - Math.round((2 + frac(index, 11) * 40) * 3600)
      rows.push({ TS: at, DeviceID: client.device_id, Category: 'client', Severity: 'info', Event: 'client.connect', ClientMAC: client.mac,
        Detail: { message: `${client.name} joined ${devices[client.device_id - 1].name}.` } })
    }
  })
  rows.push(
    { TS: demoSeconds - offlineFor, DeviceID: LAB, Category: 'device', Severity: 'warning', Event: 'device.unreachable',
      Detail: { error: 'no answer in time', tier: 'baseline' } },
    { TS: latencySpike, DeviceID: 1, Category: 'system', Severity: 'warning', Event: 'demo.wan_latency',
      Detail: { message: 'Synthetic: WAN latency reached 86 ms for 15 minutes. The alert fired after its 5-minute hold and cleared when latency came back down.' } },
    { TS: demoPausedAt, DeviceID: GALLERY, Category: 'audit', Severity: 'info', Event: 'device.paused',
      Detail: { actor: 'demo-owner', mac: devices[GALLERY - 1].mac, name: devices[GALLERY - 1].name } },
    { TS: demoSeconds - 30 * 3600, DeviceID: WORKSHOP, Category: 'audit', Severity: 'info', Event: 'device.renamed',
      Detail: { actor: 'demo-owner', from: 'Workshop access point', to: 'Workshop mesh point' } },
    { TS: demoSeconds - 40 * 3600, DeviceID: GARDEN, Category: 'audit', Severity: 'info', Event: 'device.poll_interval_set',
      Detail: { actor: 'demo-owner', summary: 'Poll interval set to 60 seconds.' } },
    { TS: annexOrderAt, DeviceID: ANNEX, Category: 'audit', Severity: 'info', Event: 'device.port_order.update',
      Detail: { actor_username: 'demo-owner', device_name: devices[ANNEX - 1].name, from_order: [], order: annexOrder, router_changed: false } },
  )
  rows.sort((a, b) => b.TS - a.TS)
  return rows.map((row, index) => ({
    ID: 10_000 - index, ...row, ClientMAC: row.ClientMAC ?? '',
    // Ingestion time is Unix milliseconds on the API (store.go: Event.IngestedAt); TS stays in seconds.
    Source: 'demo-fixture', SourceID: `demo-event-${index}`, SourceBoot: 'demo-boot', IngestedAt: row.TS * 1000,
    Action: '', Direction: '', InIface: '', OutIface: '', SrcIP: '', DstIP: '', SrcPort: null, DstPort: null, ZoneIn: '', ZoneOut: '', PolicyID: null,
  }))
}
export const events: EventRow[] = demoEvents()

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
 * series. Most access points have every radio measured. The Lounge access point is null: its 2.4 GHz radio has no retry
 * rate (one client sent no counters in that bucket), and the radio that does have inputs is never scored alone; Meeting
 * display is heard on both of its radios, so its reading is placed on neither. A radio no client used is "no clients"
 * and stays out of the reading. The paused Gallery access point has no bucket in six hours, so it has no reading.
 */
const bandWords: Record<string, string> = { '2g': '2.4 GHz', '5g': '5 GHz' }
const inputWords = { client_experience: 'client experience', utilization: 'utilisation', retry: 'retry rate' } as const
export function wifiQuality(id: number, now = demoNow): WiFiQuality {
  const device = devices.find((item) => item.id === id && isAP(item))
  if (!device) throw new Error('Unknown demo access point.')
  if (id === GALLERY) {
    const reason = 'No five-minute bucket in the last 6 hours had a utilisation or retry rate for any radio of this access point. This radio is from the last radio inventory read, which is not current.'
    return { device_id: id, name: device.name, status: device.status, score: null, freshness: 'unavailable', bucket_start: null, as_of: null,
      reason: 'No reading in the last 6 hours. Radio utilisation, retries and per-client experience are recorded only while someone has this access point\'s panel open.',
      clients_covered: 0, clients_associated: null, clients_unattributed: 0,
      radios: (['radio0', 'radio1'] as const).map((key) => ({ radio_key: key, band: key === 'radio0' ? '5g' : '2g', state: 'unavailable', score: null, reason,
        missing: ['client_experience', 'utilization', 'retry'], client_experience: null, utilization_pct: null, retry_pct: null, clients_covered: 0, clients_associated: null })) }
  }
  const bucket = Math.floor(now / 300_000) * 300_000 - 300_000
  const at = bucket / 1000
  const online = clients.filter((client) => client.online && client.device_id === id)
  const ambiguous = online.filter((client) => client.association_ambiguous)
  const radios: WiFiQualityRadio[] = (['radio0', 'radio1'] as const).map((key) => {
    const band = key === 'radio0' ? '5g' : '2g'
    const associated = online.filter((client) => !client.association_ambiguous && client.band === band)
    const placed = associated.filter((client) => client.signal != null)
    const utilization = metricValue('radio_utilization_pct', at, id, key)
    const retry = metricValue('radio_retry_delta_pct', at, id, key)
    // The Lounge's last poll could not read its station set, so no radio has a client count to score.
    if (id === 3) {
      return { radio_key: key, band, state: 'unavailable', score: null, missing: ['client_experience'], reason: 'The last poll could not read this access point\'s station set, so its clients per radio are not known.',
        client_experience: null, utilization_pct: utilization, retry_pct: retry, clients_covered: 0, clients_associated: null }
    }
    if (associated.length === 0 && ambiguous.length === 0) {
      return { radio_key: key, band, state: 'no_clients', score: null, missing: [], reason: 'Every poll in the bucket counted no client on this radio.',
        client_experience: null, utilization_pct: utilization, retry_pct: retry, clients_covered: 0, clients_associated: 0 }
    }
    const experience = placed.length === 0 ? null
      : placed.reduce((sum, client) => sum + wifiV1(client.signal!, client.tx_retry_pct ?? 0, .3), 0) / placed.length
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
  const unavailable = radios.filter((radio) => radio.state === 'unavailable')
  const measured = radios.filter((radio) => radio.state === 'measured')
  const lowest = measured.length ? Math.min(...measured.map((radio) => radio.score!)) : null
  const reason = unavailable.length > 0
    ? `Not computed: ${unavailable.map((radio) => `${bandWords[radio.band!]} (${radio.radio_key}) has no ${radio.missing.map((input) => inputWords[input]).join(', ')}`).join('; ')}.`
      + (lowest != null ? ' The radios that have every input are not scored alone.' : '')
    : lowest == null ? 'No client was associated with any radio in the bucket, so there is no client experience to score.' : ''
  const score = unavailable.length > 0 ? null : lowest
  return {
    device_id: id, name: device.name, status: device.status, score, freshness: 'fresh',
    bucket_start: bucket, as_of: bucket + 300_000,
    ...(reason ? { reason } : {}),
    clients_covered: radios.reduce((sum, radio) => sum + radio.clients_covered, 0),
    clients_associated: online.length,
    clients_unattributed: ambiguous.filter((client) => client.signal != null).length, radios,
  }
}

/** Each demo access point with the stations the demo clients list puts on it and the busier of its two radios. The paused
 *  access point has nothing in this chart's six hours, so both figures are unavailable rather than its last values. */
const accessPoints: DashboardAccessPoint[] = devices.filter(isAP).map((device) => {
  const from = demoSeconds - 6 * 3600
  const connected = stationCount.get(device.id) ?? 0
  const airtime = ['radio0', 'radio1'].map((key) => series('radio_utilization_pct', device.id, key, from, demoSeconds).points)
  // The same reproducible collection gap as every other demo series: not observed, never zero.
  const stations = airtime[0].filter((point) => !uncounted(device.id, point.ts)).map((point) => ({
    ts: point.ts * 1000,
    value: point.ts > demoSeconds - 3600 ? connected : Math.max(0, connected + Math.round(Math.sin(point.ts / 5400 + device.id) * 1.4)),
  }))
  const busiest = airtime[0].map((point, index) => ({ ts: point.ts * 1000, value: Math.max(point.avg, airtime[1][index].avg) }))
  const paused = device.status === 'paused'
  // Fresh when the newest bucket has a value; else the last value observed (the Lounge's stations an hour ago).
  const metric = (kind: string, unit: string, points: Array<{ ts: number, value: number }>): DashboardMetric => paused
    ? { kind, unit, meaning: syntheticMeaning, status: 'unavailable', value: null, as_of: null, points: [] }
    : points.at(-1)!.ts >= (demoSeconds - 300) * 1000
      ? { kind, unit, meaning: syntheticMeaning, status: 'fresh', value: points.at(-1)?.value ?? null, as_of: demoNow, points }
      : { kind, unit, meaning: syntheticMeaning, status: 'last_observed', value: points.at(-1)!.value, as_of: points.at(-1)!.ts + 300_000, points }
  return {
    device_id: device.id, name: device.name, status: device.status,
    clients: metric('device_clients', 'stations', stations),
    airtime_pct: metric('ap_airtime_pct', '%', busiest),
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
  // The Lounge access point could not report its current station set and the paused Gallery's is not read, so the
  // wireless total is not a fleet total.
  wireless_clients_complete: false, wireless_clients_unknown_on: [devices[GALLERY - 1].name, devices[2].name].sort(),
  known_devices: clients.length, active_devices: clients.filter((client) => client.online).length,
  upstream_devices: 0, unscoped_devices: 0, scoped_counts_known: true, gateway_uplinks: [{ device_id: 1, name: devices[0].name, state: 'up' }],
  focused_devices: 0, quiesced_devices: 0, series_count: devices.reduce((sum, device) => sum + Object.values(catalog(device.id).series).reduce((n, keys) => n + keys.length, 0), 0),
  recent_events: events.filter((event) => event.Category !== 'audit').slice(0, 6), recent_alert_events: events.filter((event) => event.Severity === 'warning'),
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
  const stamp = (metric: DashboardMetric): DashboardMetric => metric.status === 'fresh' ? { ...metric, as_of: now } : metric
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
      const points = series('radio_utilization_pct', device.id, 'radio0', fromS, toS).points.filter((point) => !uncounted(device.id, point.ts)).map((point) => ({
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

/** Device links that are not measured: the Annex switch is seen through the core switch's forwarding table on two
 *  ports at once, and the Upstairs access point's link is inferred from the Annex switch's forwarding table alone. */
const uplinkConfidence: Record<number, [TopologyEdge['confidence'], string[]?]> = {
  [ANNEX]: ['ambiguous', ['Core switch\'s forwarding table places the Annex switch on lan6 and on lan9, so which port it is on is not known.']],
  [UPSTAIRS]: ['inferred'],
}

/** GET /topology/rack for the demo: a rack an operator entered, holding the gateway, the core and Annex switches, the
 *  Upstairs and Reception access points on shelves, and a slot for a switch that has since been removed from the controller. */
export const demoRack: RackLayout = {
  revision: 3, updated_at: (demoSeconds - 5 * day) * 1000, updated_by: 'owner',
  rack: { name: 'Studio rack', height_u: 12, slots: [
    { node_id: 'device:1', label: 'Studio gateway', position_u: 11, height_u: 1 },
    { node_id: `device:${CORE}`, label: 'Core switch', position_u: 8, height_u: 2 },
    { node_id: `device:${ANNEX}`, label: 'Annex switch', position_u: 6, height_u: 1 },
    { node_id: `device:${UPSTAIRS}`, label: 'Upstairs access point', position_u: 4, height_u: 1 },
    { node_id: `device:${RECEPTION}`, label: 'Reception access point', position_u: 3, height_u: 1 },
    { node_id: 'device:13', label: 'Patch switch', position_u: 2, height_u: 1 },
  ] },
}

/** The core switch's configured VLAN membership in the demo, as netifd's status of br-lan would give it: VLAN
 *  filtering off and no bridge-vlans, so every port in br-lan is alike. Any other device's ports are unknown, as on a
 *  router whose status the controller has not read. */
function demoPortVLANs(device: number, iface: string): PortVLANs {
  const n = Number(/^lan(\d+)$/.exec(iface)?.[1])
  if (device !== CORE || !n) return { known: false, reason: 'The port\u2019s VLANs were not read.', unfiltered: false, members: [], pvid: 0 }
  return { known: true, bridge: 'br-lan', unfiltered: true, members: [], pvid: 0 }
}

const sameVLANs = (a: PortVLANs, b: PortVLANs) => a.known && b.known && !!a.bridge && a.bridge === b.bridge && a.unfiltered === b.unfiltered &&
  (a.unfiltered || a.pvid === b.pvid && a.members.length === b.members.length && a.members.every((m, i) => m.id === b.members[i].id && m.tagged === b.members[i].tagged))

/**
 * GET /topology/rack?proposals=1 for the demo: the controller's cable-check rules (internal/api/cabling.go) run over
 * the demo's own map, rack and port reads. The Reception access point's cable on the core switch's lan8 has faults,
 * and lan13 is the one other port that reads as free (every other one has a link, or a link named it in the last 24
 * hours), in br-lan, which filters no VLAN, so a move to lan13 is suggested.
 * The Annex switch's link is ambiguous and the Upstairs access point's is inferred, so neither is judged. The demo
 * holds no LLDP source reads, forwarding-table coverage, admin state or carrier history, so its measured links stand
 * for ones the parent's latest LLDP read confirmed, and its ports read as covered, switched on and never seen with a
 * link.
 */
export function demoCabling({ extraLinks = [], ports = switchPortsReport, map = topology() }: {
  /** Links a test adds to the demo's stored link history. */
  extraLinks?: LinkInterval[]
  /** Each device's port read (the demo's own unless a test gives another). */
  ports?: typeof switchPortsReport
  /** The current map (the demo's own unless a test gives another). */
  map?: TopologySnapshot
} = {}): CablingProposals {
  const at = demoNow
  const out: CablingProposals = { at, valid_until: at, moves: [], left_out: [], not_considered: [], checked: 0, checked_edges: [], incomplete: [] }
  const racked = new Set((demoRack.rack?.slots ?? []).map((slot) => slot.node_id).filter((id) => map.nodes.some((node) => node.id === id && node.kind === 'device')))
  const deviceOf = (node: string) => Number(/^device:(\d+)$/.exec(node)?.[1]) || null
  // Every port a current link or one in the last 24 hours names, in the rack or not, whatever its confidence. An
  // Internet uplink's port is the child's own WAN-side port, so it counts for the device at the child end.
  const dayAgo = at - 24 * 3_600_000
  const portOf = (parent: string, child: string, port: string) => `${parent === 'synthetic:internet' ? child : parent} ${port}`
  const used = new Set([
    ...map.edges.filter((e) => e.parent_port).map((e) => portOf(e.parent_id, e.child_id, e.parent_port!)),
    ...[...linkIntervals, ...extraLinks].filter((l) => l.port && l.start < at && (l.end == null || l.end > dayAgo)).map((l) => portOf(l.parent, l.child, l.port!)),
  ])
  // Destinations already given to a move in this response.
  const taken = new Map<string, string>()
  const seenSince = at - 31 * 60_000
  const cable = (e: TopologyEdge): CablingNotConsidered['why'] | '' =>
    e.confidence !== 'measured' ? e.confidence as CablingNotConsidered['why']
      : e.ambiguities.length > 0 ? 'ambiguous'
        : e.medium !== 'wired' ? 'not_wired'
          : deviceOf(e.parent_id) == null || !e.parent_port ? 'no_port' : ''
  const edges = [...map.edges].sort((a, b) => Number(a.id) - Number(b.id))
  // Every measured peer on a parent port, in the rack or not.
  const peers = new Map<string, Set<string>>()
  for (const e of edges) {
    // Go's rule: a measured cable, or any peer with LLDP evidence from this parent's own LLDP read whatever its
    // confidence, seen after the cutoff.
    const lldpHere = e.evidence.some((x) => x.kind === 'lldp_neighbor' && x.source === 'lldp' && x.device_id != null && x.device_id === deviceOf(e.parent_id))
    if (!e.parent_port || (e.last_seen ?? 0) <= seenSince || (cable(e) !== '' && !lldpHere)) continue
    const key = `${e.parent_id} ${e.parent_port}`
    peers.set(key, (peers.get(key) ?? new Set()).add(e.child_id))
  }
  let valid = 0
  for (const e of edges) {
    if (!racked.has(e.child_id) || !racked.has(e.parent_id)) continue
    const skip = (why: CablingNotConsidered['why']) => out.not_considered.push({ edge_id: Number(e.id), child_id: e.child_id, parent_id: e.parent_id,
      ...(e.parent_port ? { port: e.parent_port } : {}), confidence: e.confidence, why })
    const why = cable(e)
    if (why) { skip(why); continue }
    if ((peers.get(`${e.parent_id} ${e.parent_port}`)?.size ?? 0) > 1) { skip('shared_port'); continue }
    if ((e.last_seen ?? 0) <= seenSince) { skip('not_recent'); continue }
    const res = ports(deviceOf(e.parent_id)!)
    const cur = res.kind === 'dsa' && !res.paused && res.state === 'ok' ? res.ports.find((p) => p.interface === e.parent_port) : undefined
    if (!cur || (cur.fresh_for_seconds ?? 0) <= 0 || cur.link === 'unknown') { skip('ports_unread'); continue }
    out.checked++
    out.checked_edges.push(Number(e.id))
    const missing = [
      ...(cur.link !== 'up' ? [`speed and duplex (the port read ${cur.link})`] : cur.duplex == null ? ['duplex'] : []),
      ...(cur.link === 'up' ? cur.speed_mbps == null ? ['speed'] : cur.expected_speed_mbps == null ? ['expected speed'] : [] : []),
      ...(res.alerts_reason ? ['port rules'] : []),
    ]
    if (missing.length > 0) out.incomplete.push({ edge_id: Number(e.id), child_id: e.child_id, parent_id: e.parent_id, port: e.parent_port!, missing })
    const until = at + cur.fresh_for_seconds! * 1000
    if (valid === 0 || until < valid) valid = until
    // Go's LLDP expiry: the cable's confirming LLDP reading stops being current 31 minutes after it.
    const lldpUntil = (e.last_seen ?? 0) + 31 * 60_000
    if (lldpUntil < valid) valid = lldpUntil
    const reasons: string[] = []
    if (cur.link === 'up' && cur.duplex === 'half') reasons.push(`${cur.interface} negotiated half duplex at the last read.`)
    if (cur.link === 'up' && cur.speed_mbps != null && cur.expected_speed_mbps != null && cur.speed_mbps < cur.expected_speed_mbps) {
      reasons.push(`${cur.interface} negotiated ${mbpsWords(cur.speed_mbps)} at the last read; expected ${mbpsWords(cur.expected_speed_mbps)} (${cur.expected_speed_source === 'owner' ? 'the owner\u2019s setting' : 'the highest in the last 7 days'}).`)
    }
    for (const f of cur.faults ?? []) {
      if (f.condition === 'port_flapping' && f.rule_state === 'firing') reasons.push(`Port rule "${f.rule_name}" is firing: ${f.text.replace(/\.$/, '')}.`)
    }
    if (reasons.length === 0) continue
    const cv = demoPortVLANs(deviceOf(e.parent_id)!, e.parent_port!)
    const leave = (why: CablingLeftOut['why'], detail?: string) => out.left_out.push({ edge_id: Number(e.id), child_id: e.child_id,
      parent_id: e.parent_id, port: e.parent_port!, reasons, why, ...(detail ? { detail } : {}) })
    if (!cv.known) { leave('vlans_unknown', cv.reason); continue }
    if (!cv.unfiltered) {
      leave('vlans_unknown', `${cv.bridge} filters VLANs, and netifd\u2019s status of such a bridge does not show VLANs set on a port\u2019s own device or added while it runs, so two ports cannot be shown to match.`)
      continue
    }
    // The controller's usage vetoes (cabling.go usageUnknown): unread port rules, or a wired link on this parent on a
    // port the map could not name, which may be any port.
    if (res.alerts_reason) {
      leave('usage_unknown', `The port rules could not be judged (${res.alerts_reason}), so a port\u2019s faults are not known.`)
      continue
    }
    // As Go's history read (TopologyPortsUsedBetween), a link in the last 24 hours that named no port counts too,
    // ended or not; a wireless one never names a switch port.
    const unnamedInDay = [...linkIntervals, ...extraLinks].some((l) => l.parent === e.parent_id && !l.port && l.medium !== 'wireless' &&
      l.start < at && (l.end == null || l.end > dayAgo))
    if (unnamedInDay || map.edges.some((x) => x.parent_id === e.parent_id && !x.parent_port && x.medium !== 'wireless' && x.confidence !== 'pinned')) {
      leave('usage_unknown', 'The forwarding table holds, or held in the last 24 hours, an address on a port it could not name, which may be any port.')
      continue
    }
    const free = res.ports.filter((p) => p.interface && p.interface !== cur.interface && !used.has(`${e.parent_id} ${p.interface}`) && (p.fresh_for_seconds ?? 0) > 0 &&
      !p.wan && !p.upstream && !p.connected_reason && (p.connected_to ?? []).length === 0 && p.transitions === 0 && (p.faults ?? []).length === 0 && !p.alert_setting?.expect_empty)
    const fits = (p: SwitchPortsResult['ports'][number]) => p.link === 'down' && p.bridge === cur.bridge && sameVLANs(cv, demoPortVLANs(deviceOf(e.parent_id)!, p.interface!))
    const match = free.find((p) => fits(p) && !taken.has(`${e.parent_id} ${p.interface}`))
    const lent = free.find((p) => fits(p) && taken.has(`${e.parent_id} ${p.interface}`))
    if (match) {
      taken.set(`${e.parent_id} ${match.interface}`, e.parent_port!)
      // Go's expiry: the move lasts no longer than the destination's own port reading.
      const destUntil = at + (match.fresh_for_seconds ?? 0) * 1000
      if (destUntil < valid) valid = destUntil
      out.moves.push({ id: `move:${e.id}`, edge_id: Number(e.id), child_id: e.child_id, parent_id: e.parent_id, parent_device_id: deviceOf(e.parent_id)!,
        from_port: e.parent_port!, to_port: match.interface!, reasons, vlans: cv, port_read_at: res.read_at ?? null, to_port_read_at: res.read_at ?? 0 })
    } else if (lent) {
      leave('no_free_port', `The eligible port ${lent.interface} is already the suggested destination for the cable on ${taken.get(`${e.parent_id} ${lent.interface}`)}.`)
    } else if (free.some((p) => p.link === 'down' && p.bridge === cur.bridge)) leave('vlans_differ')
    else if (free.some((p) => p.link === 'disabled' || p.link === 'down')) leave('needs_setting')
    else leave('no_free_port')
  }
  if (valid > 0) out.valid_until = valid
  return out
}

function mbpsWords(mbps: number) {
  return mbps >= 1000 && mbps % 100 === 0 ? `${String(mbps / 1000).replace(/\.0$/, '')} Gb/s` : `${mbps} Mb/s`
}

/** One link over time: from `start` until `end`, or still present when `end` is null. All in Unix milliseconds. */
export interface LinkInterval { parent: string; child: string; port: string; medium: TopologyEdge['medium']; confidence: TopologyEdge['confidence']; start: number; end: number | null; ambiguities?: string[] }

/** Every link the demo has ever had, as dated intervals: each device's uplink since adoption until it stopped answering,
 *  and each client's associations from its first sighting, split at each roam, until it left. */
const linkIntervals: LinkInterval[] = (() => {
  const intervals: LinkInterval[] = [{ parent: 'synthetic:internet', child: 'device:1', port: 'wan', medium: 'uplink', confidence: 'measured', start: devices[0].adopted_at! * 1000, end: null }]
  const endOf = (id: number) => Number.isFinite(silentFrom(id)) ? silentFrom(id) * 1000 : null
  for (const [child, [parent, port, medium]] of Object.entries(uplinkOf)) {
    const ends = [endOf(Number(child)), endOf(parent)].filter((value): value is number => value != null)
    const [confidence, ambiguities] = uplinkConfidence[Number(child)] ?? ['measured']
    intervals.push({ parent: `device:${parent}`, child: `device:${child}`, port, medium, confidence, ...(ambiguities ? { ambiguities } : {}),
      start: devices[Number(child) - 1].adopted_at! * 1000, end: ends.length ? Math.min(...ends) : null })
  }
  clients.forEach((client, index) => {
    const id = `client:${client.mac}`
    const start = client.first_seen! * 1000
    const end = client.online ? null : client.last_seen! * 1000
    const wired = wiredPort.get(client.mac)
    if (wired) { intervals.push({ parent: `device:${wired[0]}`, child: id, port: wired[1], medium: 'wired', confidence: 'inferred', start, end }); return }
    if (client.connection !== 'wireless') return
    const current = client.device_id ?? (index === 7 ? 3 : placeAP.get(client.mac) ?? roamers.find((roamer) => roamer.client === client)?.home ?? RECEPTION)
    // Oldest first: before the first roam the client was on that roam's source.
    const roams = demoRoams(client.first_seen!, client.online ? demoSeconds : client.last_seen!, client.mac).reverse()
    let at = start
    for (const roam of roams) {
      intervals.push({ parent: `device:${roam.from_device_id}`, child: id, port: roam.from_iface, medium: 'wireless', confidence: 'measured', start: at, end: roam.at_ms })
      at = roam.at_ms
    }
    if (client.association_ambiguous) {
      intervals.push({ parent: `device:${current}`, child: id, port: '', medium: 'wireless', confidence: 'ambiguous', start: at, end,
        ambiguities: [`Heard on two radios of ${devices[current - 1].name} at once, so which one it is on is not known.`] })
    } else {
      intervals.push({ parent: `device:${current}`, child: id, port: client.band || !client.online ? wlanIface(client) : '', medium: 'wireless', confidence: 'measured', start: at, end })
    }
  })
  // No association starts before its access point was adopted: the controller could not have seen it.
  return intervals.flatMap((link) => {
    const adopted = link.parent.startsWith('device:') ? devices[Number(link.parent.slice(7)) - 1].adopted_at! * 1000 : -Infinity
    const start = Math.max(link.start, adopted)
    return link.end != null && link.end <= start ? [] : [{ ...link, start }]
  })
})()

/** The map at `to` (current), or every link that overlapped [from, to) (history). Current: the links present now, and
 *  each ended link as last known. History: an interval that ended inside the window carries its end as valid_to. */
export function topology(from = demoNow - day * 1000, to = demoNow, history = false): TopologySnapshot {
  const nodes: TopologySnapshot['nodes'] = [
    { id: 'synthetic:internet', name: 'Internet', kind: 'synthetic', synthetic: true },
    // A paused device is neither seen online nor known offline: polling it is the operator's choice to stop.
    ...devices.map((device) => ({ id: `device:${device.id}`, name: device.name, kind: 'device' as const, device_id: device.id,
      ...(device.status === 'paused' ? {} : { online: device.status === 'online' }), synthetic: false })),
    ...clients.map((client) => ({ id: `client:${client.mac}`, name: client.name, kind: 'client' as const, mac: client.mac, online: client.online, synthetic: false })),
  ]
  let nextID = 1
  const edge = (link: LinkInterval): TopologyEdge => ({
    id: nextID++, parent_id: link.parent, child_id: link.child, parent_port: link.port, medium: link.medium, confidence: link.confidence,
    valid_from: link.start, last_seen: Math.min(link.end ?? to, to),
    ...(link.end != null && link.end <= to ? { valid_to: link.end } : {}),
    evidence: [{ kind: 'synthetic-example', source: 'demo-fixture', detail: { note: 'Illustrative evidence only; no router was contacted.' } }], ambiguities: link.ambiguities ?? [],
  })
  const begun = linkIntervals.filter((link) => link.start <= to)
  if (history) {
    return { at: to, complete: true, truncated: false, gaps: [], nodes,
      edges: begun.filter((link) => link.start < to && (link.end == null || link.end > from)).map(edge) }
  }
  const present = begun.filter((link) => link.end == null || link.end > to)
  // The newest ended link of each child that has no present link: where it was last seen.
  const presentChildren = new Set(present.map((link) => link.child))
  const lastKnown = new Map<string, LinkInterval>()
  for (const link of begun) {
    if (link.end == null || link.end > to || presentChildren.has(link.child)) continue
    const seen = lastKnown.get(link.child)
    if (!seen || link.end > seen.end!) lastKnown.set(link.child, link)
  }
  return { at: to, complete: true, truncated: false, gaps: [], nodes,
    edges: present.map((link) => ({ ...edge(link), last_seen: to, ...portSpeedOf(link) })),
    last_known_edges: [...lastKnown.values()].map(edge),
    ...(to === demoNow ? demoTunnels() : {}) }
}

/** The current map's parent_port_speed: the ports view's reading of a DSA parent's port, as the controller adds it. */
function portSpeedOf(link: LinkInterval): Pick<TopologyEdge, 'parent_port_speed'> {
  const id = Number(/^device:(\d+)$/.exec(link.parent)?.[1])
  if (!link.port || switchSource[id] !== 'dsa' || !switchPorts[id]?.includes(link.port)) return {}
  const linkState = demoPortLink(id, link.port)
  const speed = demoPortSpeed(id, link.port)
  return { parent_port_speed: { mbps: speed.speed_mbps, duplex: speed.duplex,
    ...(linkState === 'up' ? { fresh_for_seconds: 900 - 140 } : {}),
    ...(linkState === 'up' ? (speed.speed_reason ? { reason: speed.speed_reason } : {}) : { reason: 'The port reports no link.' }) } }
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

/** Each access point's channels, 5 GHz then 2.4 GHz. The three mesh nodes share channel 44: an 802.11s backhaul needs one channel. */
const channelPlan: Record<number, [number, number]> = { 2: [36, 1], 3: [149, 11], [LIBRARY]: [44, 6], [GARDEN]: [44, 6], [WORKSHOP]: [44, 1],
  [GALLERY]: [52, 11], [UPSTAIRS]: [157, 6], [RECEPTION]: [60, 1] }

export const radios: RadiosResponse = {
  generated_at: demoNow, gaps: [], devices: devices.filter(isAP).map((device) => {
    // The paused access point's inventory is the one read before its pause.
    const observed = device.status === 'paused' ? demoPausedAt * 1000 : demoNow
    const stale = device.status === 'paused'
    const sections = wlanSections(device.id)
    return {
      device_id: device.id, name: device.name, status: { observed_at: observed, last_poll_ok: true, consecutive_failures: 0, stale },
      radios: [0, 1].map((index) => {
        const radioKey = `radio${index}`
        const currentChannel = channelPlan[device.id][index]
        const ifaces = sections.length ? sections.filter((item) => item.radio === radioKey).map((item) => ({ name: item.iface, mode: 'ap' })) : [{ name: `phy${index}-ap0`, mode: 'ap' }]
        if (index === 0 && demoMeshPoints.includes(device.id)) ifaces.push({ name: 'phy0-mesh0', mode: 'mesh' })
        return { radio_key: radioKey, up: true, band: index === 0 ? '5g' : '2g', configured_channel: String(currentChannel),
          htmode: index === 0 ? 'VHT80' : 'HT20', current_channel: currentChannel, current_mhz: index === 0 ? 5000 + currentChannel * 5 : 2407 + currentChannel * 5,
          inventory_observed_at: observed, channels_observed_at: observed, stale, interfaces: ifaces, channels_known: true,
          channels: (index === 0 ? [36, 40, 44, 48, 52, 56, 60, 64, 149, 153, 157, 161] : [1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11]).map((channel) => {
            const availability = scanAvailability(device.id, radioKey, channel)
            return { band: index === 0 ? '5g' : '2g', channel, mhz: index === 0 ? 5000 + channel * 5 : 2407 + channel * 5,
              state: channel === currentChannel ? 'in-use' as const : availability, availability, in_use: channel === currentChannel,
              restricted: availability === 'unknown' ? null : availability === 'restricted',
              dfs: index === 0 && channel >= 52 && channel <= 64, excluded: false, flags: [] }
          }), scan_capability: 'absent' as const, latest_observations: [], ...storedScan(device.id, radioKey),
        }
      }),
    }
  }),
}

const policySets: PolicySet[] = [
  { id: 1, name: 'Studio media', members: [clients[4].mac, clients[6].mac] },
  { id: 2, name: 'Shared cameras', members: clients.filter((client) => client.inferred_type?.kind === 'camera').slice(0, 6).map((client) => client.mac) },
]

/** Rows as the controller's policy master builds them (internal/api/policy.go): sorted by order scope, so the stored
 *  records (display_only) come before zone forwarding, each with its server-authored effective scope and saved rule. */
const policyRows: PolicyRow[] = [
  { id: 'policy:1', record_id: 1, origin: 'manual', kind: 'firewall_rule', name: 'Keep studio media off the Internet', enabled: true, order: 0,
    order_scope: 'display_only', mutable: true, renderable: true,
    effective_scope: { source_zone: 'lan', destination_zone: 'wan', source_macs: policySets[0].members, source_set: { id: 1, name: 'Studio media' },
      address_families: ['ipv4'], connection_scope: 'new', existing_connections: 'may_persist_until_conntrack_expiry' },
    rule: { action: 'reject', source_zone: 'lan', destination_zone: 'wan', protocols: ['all'], source_set_id: 1 } },
  { id: 'policy:2', record_id: 2, origin: 'manual', kind: 'firewall_rule', name: 'Cameras stay on the local network', enabled: true, order: 1,
    order_scope: 'display_only', mutable: true, renderable: true,
    effective_scope: { source_zone: 'lan', destination_zone: 'wan', source_macs: policySets[1].members, source_set: { id: 2, name: 'Shared cameras' },
      address_families: ['ipv4'], connection_scope: 'new', existing_connections: 'may_persist_until_conntrack_expiry' },
    rule: { action: 'reject', source_zone: 'lan', destination_zone: 'wan', protocols: ['all'], source_set_id: 2 } },
  { id: 'policy:3', record_id: 3, origin: 'manual', kind: 'port_forward', name: 'Prototype lab console', enabled: true, order: 2,
    order_scope: 'display_only', mutable: true, renderable: true,
    effective_scope: { source_zone: 'wan', destination_zone: 'lan', destination_ip: clients[2].ipv4,
      address_families: ['ipv4'], connection_scope: 'new', existing_connections: 'retain_their_original_conntrack_mapping_until_expiry' },
    rule: { source_zone: 'wan', destination_zone: 'lan', protocols: ['tcp'], external_port: 8443, destination_ip: clients[2].ipv4, destination_port: 443,
      source_cidr: '203.0.113.64/26' } },
  { id: 'policy:4', record_id: 4, origin: 'manual', kind: 'static_route', name: 'Bench network', enabled: false, order: 3,
    order_scope: 'display_only', mutable: true, renderable: true,
    effective_scope: { target: '198.51.100.128/25', via: 'lan', gateway: '192.0.2.250', address_families: ['ipv4'] },
    rule: { network_id: 1, target: '198.51.100.128/25', gateway: '192.0.2.250', metric: 10 } },
  { id: 'zone:lan', origin: 'zone_matrix', kind: 'zone_forward', name: 'Forward from lan', enabled: true, order: 0,
    order_scope: 'zone_forwarding', mutable: true, renderable: true,
    effective_scope: { source_zone: 'lan', destination_zones: ['wan'], connection_scope: 'new', existing_connections: 'may_persist_until_conntrack_expiry' },
    rule: { forward_to: ['wan'], explicit: true } },
  { id: 'zone:guest', origin: 'zone_matrix', kind: 'zone_forward', name: 'Forward from guest', enabled: true, order: 1,
    order_scope: 'zone_forwarding', mutable: true, renderable: true,
    effective_scope: { source_zone: 'guest', destination_zones: ['wan'], connection_scope: 'new', existing_connections: 'may_persist_until_conntrack_expiry' },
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
  wlans: demoWLANs,
  // One 802.11s backhaul for the mesh group: the Library access point is wired and carries it to the two mesh points.
  meshes: [{ id: 1, mesh_id: 'studio-backhaul', network_id: 1, group_id: 2, band: '5g', has_key: true, enabled: true }], uplinks: [],
  groups: [{ id: 1, name: 'Studio access points', device_ids: [2, 3, LIBRARY, GARDEN, WORKSHOP, GALLERY, RECEPTION] },
    { id: 2, name: 'Mesh backhaul', device_ids: demoMeshPoints }],
  networks: [
    { id: 1, name: 'studio', vlan: 1, cidr: '192.0.2.1/24', zone: 'lan', ipv6: { mode: 'preserve', assignment_length: 64 }, enabled: true,
      dhcp: { enabled: true, start: 40, limit: 160, leasetime: '12h' } },
    { id: 2, name: 'guests', vlan: 20, cidr: '198.51.100.1/25', zone: 'guest', ipv6: { mode: 'preserve', assignment_length: 64 }, enabled: true,
      dhcp: { enabled: true, start: 20, limit: 100, leasetime: '2h' } },
  ],
  zones: [{ name: 'lan', forward_to: ['wan'], explicit: true }, { name: 'guest', forward_to: ['wan'], explicit: true }],
  policies: policyRows, policy_sets: policySets, policy_capabilities: policyCapabilities, problems: [], overrides: [], overridable: [], override_note: 'Isolated demonstration: configuration writes are disabled.',
}

/** 802.11r/k/v for each demo WLAN on every radio of every managed access point that carries it. The Lounge's 2.4 GHz
 *  configuration of the main network has k and v off where the site settings want them on, so it drifts; three 5 GHz BSSes
 *  showed their neighbour report counter rise, so their runtime k is on. Everything else at runtime is unknown, as it is
 *  on stock OpenWrt. The monitor-only access point has no desired configuration and is listed as skipped. The wording is
 *  the controller's. */
const roamingRuntimeRV = 'hostapd reports no field that says whether 802.11r or 802.11v is on.'
const kStill = 'k is unknown: the neighbour report counter has not risen between two polls. It stays still when k is off and also when no client asks. '
const kRose = 'k was observed on: hostapd\'s neighbour report counter rose between two polls, and hostapd counts a report only while rrm_neighbor_report is on. '
const onOff = (on: boolean): RoamingFlag => on ? 'on' : 'off'
/** The SSID's row from its radios: one value where every radio agrees, else mixed; at runtime "on" wherever any radio showed it. */
function foldRoaming(aps: RoamingAP[], pick: (ap: RoamingAP) => RoamingFlags, runtime = false): [RoamingFlags, RoamingTally] {
  const flags = {} as RoamingFlags
  const tally = { of: aps.length } as RoamingTally
  for (const letter of ['r', 'k', 'v'] as const) {
    const values = aps.map((ap) => pick(ap)[letter])
    const on = values.filter((value) => value === 'on').length
    if (runtime) [flags[letter], tally[letter]] = on > 0 ? ['on', on] : ['unknown', values.length]
    else [flags[letter], tally[letter]] = values.every((value) => value === values[0]) ? [values[0], values.length] : ['mixed', 0]
  }
  return [flags, tally]
}
const kRoseOn = new Set([`2:1:radio0`, `${LIBRARY}:1:radio0`, `${RECEPTION}:1:radio0`])
export const roamingStatus: RoamingStatusResult = {
  ssids: demoWLANs.map((wlan) => {
    const desired: RoamingFlags = { r: onOff(wlan.roaming.ft), k: onOff(wlan.roaming.kv), v: onOff(wlan.roaming.kv) }
    const aps: RoamingAP[] = devices.filter((device) => device.management_mode !== 'monitor_only').flatMap((device) => wlanSections(device.id)
      .filter((item) => item.wlan.id === wlan.id).map((item): RoamingAP => {
        const rose = kRoseOn.has(`${device.id}:${wlan.id}:${item.radio}`)
        const drifts = device.id === 3 && wlan.id === 1 && item.radio === 'radio1'
        const polled = device.status === 'paused' ? demoPausedAt : demoSeconds
        return {
          device_id: device.id, device_name: device.name, section: item.section, radio: item.radio, band: item.radio === 'radio0' ? '5g' : '2g', iface: item.iface,
          desired, read_back: drifts ? { ...desired, k: 'off', v: 'off' } : desired, read_back_at: polled - 9 * 60,
          runtime: { r: 'unknown', k: rose ? 'on' : 'unknown', v: 'unknown' }, runtime_at: polled - 40,
          runtime_note: (rose ? kRose : kStill) + roamingRuntimeRV,
          neighbour_reports_counted: rose ? 12 + device.id * 5 : 0,
          neighbour_report_rose_from: rose ? demoSeconds - 7 * 60 : null, neighbour_report_rose_at: rose ? demoSeconds - 6 * 60 : null,
          transition: rose ? { queries_received: device.id, requests_sent: 2, responses_received: 2 } : { queries_received: 0, requests_sent: 0, responses_received: 0 },
          drift: drifts ? 'yes' : 'no', ...(drifts ? { drift_reason: 'Read back has k off and v off; desired has k on and v on.' } : {}),
        }
      }))
    const [readBack, readBackTally] = foldRoaming(aps, (ap) => ap.read_back)
    const [runtime, runtimeTally] = foldRoaming(aps, (ap) => ap.runtime, true)
    const driftCount = aps.filter((ap) => ap.drift === 'yes').length
    return { wlan_id: wlan.id, ssid: wlan.ssid, desired, desired_tally: foldRoaming(aps, () => desired)[1],
      read_back: readBack, read_back_tally: readBackTally, runtime, runtime_tally: runtimeTally,
      drift: driftCount > 0 ? 'yes' : 'no', drift_count: driftCount, aps }
  }),
  skipped: [{ device_id: UPSTAIRS, device_name: devices[UPSTAIRS - 1].name,
    reason: 'monitor-only: the controller writes nothing to it, so there is no desired configuration' }],
}

// usteer's node dump shape (usteer 7532e12, ubus.c usteer_dump_node). usteer runs on six access points that hear one
// another; the Workshop mesh point has none, and the Garden's list of peers did not answer in time.
const usteerAPs = [2, 3, LIBRARY, GARDEN, GALLERY, RECEPTION]
function usteerNodes(id: number): SteeringNode[] {
  const online = clients.filter((client) => client.online && client.device_id === id)
  return demoWLANs.slice(0, 2).flatMap((wlan, w) => [0, 1].map((index) => {
    const band = index === 0 ? '5g' : '2g'
    const channel = channelPlan[id][index]
    const iface = `phy${index}-ap${w}`
    // hostapd lists every associated station, including those whose band the last poll could not read (counted on 5 GHz here).
    const count = id === GALLERY ? 0 : online.filter((client) => (client.band ?? '5g') === band && (client.group === 'Guests') === (w === 1)).length
    return { name: `hostapd.${iface}`, iface, bssid: bssidOf(id, w, index),
      ssid: wlan.ssid, freq_mhz: index === 0 ? 5000 + channel * 5 : 2407 + channel * 5, band, clients: count, max_clients: null,
      noise_dbm: index === 0 ? -92 : -89, load_pct: Math.round(10 + count * 3 + (id % 4) * 4), roams_in: null, roams_out: null }
  }))
}
const usteerPeers = (id: number): SteeringNode[] => usteerAPs.filter((peer) => peer !== id).flatMap((peer) => usteerNodes(peer).map((node, n) => ({
  ...node, name: `${devices[peer - 1].host}#${node.name}`, peer: devices[peer - 1].host, noise_dbm: null,
  roams_in: (id * 3 + peer * 5 + n) % 13, roams_out: (id * 5 + peer * 3 + n) % 11,
})))
const steeringRow = (id: number): SteeringStatusResult['devices'][number] => {
  const device = devices[id - 1]
  const base = { device_id: id, device_name: device.name, stale: false, paused: false, read_at: demoSeconds - (60 + id * 37), local: null, remote: null }
  switch (id) {
    case GARDEN: return { ...base, state: 'partial', local: usteerNodes(id), remote_note: 'no answer in time',
      reason: 'usteer listed this router\'s access points, but its list of peer access points could not be read (no answer in time). Roam counts are kept on peers, so none can be shown.' }
    case WORKSHOP: return { ...base, state: 'not_running',
      reason: 'usteer is not running on this router: it has no usteer service to ask. It may not be installed, or it is installed and stopped. The controller does not install or start it.' }
    case GALLERY: return { ...base, state: 'running', stale: true, paused: true, read_at: demoPausedAt - 200, local: usteerNodes(id), remote: usteerPeers(id),
      reason: 'usteer answered both reads. Polling of this router is paused, so this is the last reading taken.' }
    case UPSTAIRS: return { ...base, state: 'monitor_only', read_at: null,
      reason: 'Monitor-only devices are excluded: their read-only access does not include usteer.' }
    default: return { ...base, state: 'running', reason: 'usteer answered both reads.', local: usteerNodes(id), remote: usteerPeers(id) }
  }
}
export const steeringStatus: SteeringStatusResult = {
  interval_s: 900,
  // Sorted by name, as the controller lists them.
  devices: devices.filter(isAP).map((device) => steeringRow(device.id)).sort((a, b) => a.device_name.localeCompare(b.device_name)),
}

/** 802.11s backhaul health (internal/meshlink): the wired Library access point peers with the Garden mesh point, which
 *  also carries the Workshop mesh point, whose one link is the weakest. */
const meshMAC = (id: number) => `02:00:5e:20:00:${id.toString(16).padStart(2, '0')}`
const meshPeers: Record<number, Array<[number, number]>> = { [LIBRARY]: [[GARDEN, -58]], [GARDEN]: [[LIBRARY, -59], [WORKSHOP, -70]], [WORKSHOP]: [[GARDEN, -71]] }
export const meshHealth: MeshHealthResult = {
  links: demoMeshPoints.map((id) => {
    const peers = meshPeers[id].map(([peer, signal]) => ({ mac: meshMAC(peer), plink: 'ESTAB', signal_dbm: signal, inactive_ms: 40 + peer * 30 }))
    return { device_id: id, device_name: devices[id - 1].name, mesh_id: 1, name: 'studio-backhaul', iface: 'phy0-mesh0', state: 'peered', tone: 'ok',
      reason: `${peers.length === 1 ? '1 peer' : `${peers.length} peers`} established on phy0-mesh0`, peers, established: peers.length, actionable: false }
  }),
}

/** The latest automatic 802.11k neighbour distribution, as GET /site/neighbours/last returns it. Every managed access
 *  point that answers takes part; each BSS is told about every other BSS of the same SSID, its own access point's other
 *  band included (internal/roaming Distribute). The paused access point is not asked, and the monitor-only one is never
 *  written to. Two access points' lists changed since the run before; updated and unchanged count BSSes, as the API does. */
const distributing = devices.filter((device) => isAP(device) && device.management_mode !== 'monitor_only' && device.status !== 'paused')
const neighbourDevices: NeighbourDevice[] = distributing.map((device, index) => {
  const bsses: NeighbourBSS[] = wlanSections(device.id).filter((item) => item.wlan.roaming.kv).map((item) => ({
    iface: item.iface, ssid: item.wlan.ssid, bssid: bssidOf(device.id, demoWLANs.indexOf(item.wlan), item.radio === 'radio0' ? 0 : 1),
    // Two bands on each participating access point, less itself.
    neighbours: distributing.length * 2 - 1, ...(index < 2 ? { changed: true } : {}) }))
  return { device_id: device.id, name: device.name, updated: index < 2 ? bsses.length : 0, unchanged: index < 2 ? 0 : bsses.length, bsses }
})
export const lastNeighbours: { ran: boolean; at: number; result: NeighbourResult } = { ran: true, at: demoSeconds - 23 * 60, result: {
  ssids: demoWLANs.filter((wlan) => wlan.roaming.kv).map((wlan) => wlan.ssid),
  updated: neighbourDevices.reduce((sum, device) => sum + device.updated, 0), unchanged: neighbourDevices.reduce((sum, device) => sum + device.unchanged, 0),
  devices: [...neighbourDevices,
    { device_id: GALLERY, name: devices[GALLERY - 1].name, updated: 0, unchanged: 0, skipped: 'Polling is paused, so it was not asked.' },
    { device_id: UPSTAIRS, name: devices[UPSTAIRS - 1].name, updated: 0, unchanged: 0, skipped: 'Monitor-only: the controller writes nothing to it.' }],
} }

const clearReason = 'Latest observation is within the rule threshold'
export const alerts: AlertResponse = {
  // The demo's rules are evaluated as the page is read; a load-time stamp would go stale after three minutes.
  get evaluated_at() { return Math.floor(Date.now() / 1000) },
  rules: [
    { id: 1, name: 'Gateway reachability', condition: 'device_offline', category: 'device', urgency: 'critical', device_id: 1, threshold: 0, hold_seconds: 300, cooldown_seconds: 3600, enabled: true,
      state: 'clear', since: null, value: 0, observed_at: demoSeconds, reason: clearReason },
    // The Lab switch stopped answering three hours ago: the one open incident.
    { id: 7, name: 'Lab switch offline', condition: 'device_offline', category: 'device', urgency: 'critical', device_id: LAB, threshold: 0, hold_seconds: 300, cooldown_seconds: 3600, enabled: true,
      state: 'firing', since: demoSeconds - offlineFor + 300, value: 1, observed_at: demoSeconds - 30, reason: 'Condition remains past the threshold', open_incident_id: 2 },
    { id: 8, name: 'Mesh point offline', condition: 'device_offline', category: 'device', urgency: 'critical', device_id: GARDEN, threshold: 0, hold_seconds: 600, cooldown_seconds: 3600, enabled: true,
      state: 'clear', since: null, value: 0, observed_at: demoSeconds - 20, reason: clearReason },
    { id: 2, name: 'Sustained WAN latency', condition: 'wan_latency', category: 'internet', urgency: 'warning', device_id: 1, threshold: 80, hold_seconds: 300, cooldown_seconds: 3600, enabled: true,
      state: 'clear', since: null, value: Math.round(metricValue('site_wan_latency_ms', demoSeconds - 300, 1) * 10) / 10, observed_at: demoSeconds, reason: clearReason },
    { id: 3, name: 'WAN packet loss', condition: 'wan_loss', category: 'internet', urgency: 'warning', device_id: 1, threshold: 3, hold_seconds: 300, cooldown_seconds: 3600, enabled: true,
      state: 'clear', since: null, value: 0, observed_at: demoSeconds, reason: clearReason },
    // The demo's newest completed Cloudflare test finished more than 24 hours ago: stale, so the rule awaits evidence rather than reading as clear.
    { id: 4, name: 'Speed test below plan', condition: 'speed_below_plan', category: 'internet', urgency: 'warning', device_id: 0, threshold: 80, hold_seconds: 0, cooldown_seconds: 86400, enabled: true,
      state: 'unknown', since: null, value: null, observed_at: null,
      reason: 'The latest completed Cloudflare speed test is more than 24 hours old; a stale test is never evidence, and nothing runs tests on a schedule. Run a new test against Cloudflare' },
    { id: 5, name: 'Gateway memory', condition: 'memory_use', category: 'system', urgency: 'info', device_id: 1, threshold: 90, hold_seconds: 900, cooldown_seconds: 3600, enabled: true,
      state: 'clear', since: null, value: Math.round(metricValue('sys_mem_pct', demoSeconds - 300, 1) * 10) / 10, observed_at: demoSeconds, reason: clearReason },
    { id: 9, name: 'Workshop memory', condition: 'memory_use', category: 'system', urgency: 'warning', device_id: WORKSHOP, threshold: 85, hold_seconds: 900, cooldown_seconds: 3600, enabled: false,
      state: 'disabled', since: null, value: null, observed_at: null, reason: 'Rule is disabled' },
    { id: 10, name: 'Gateway CPU', condition: 'cpu_use', category: 'system', urgency: 'warning', device_id: 1, threshold: 85, hold_seconds: 900, cooldown_seconds: 3600, enabled: true,
      state: 'clear', since: null, value: Math.round(metricValue('sys_cpu_pct', demoSeconds - 300, 1) * 10) / 10, observed_at: demoSeconds, reason: clearReason },
    // A refused /proc/stat read stores nothing, so the rule waits: never a 0 % that reads as clear.
    { id: 11, name: 'Lounge CPU', condition: 'cpu_use', category: 'system', urgency: 'warning', device_id: CPU_REFUSED, threshold: 85, hold_seconds: 900, cooldown_seconds: 3600, enabled: true,
      state: 'unknown', since: null, value: null, observed_at: null,
      reason: 'No fresh, valid five-minute CPU reading is stored for this device (the router may not allow the read, or has just restarted); existing incidents are not resolved' },
    // Phase 32: the Workshop access point is past its temperature limit; the Lounge's older access list refuses the read,
    // so its rule waits rather than reading 0 °C.
    { id: 15, name: 'Workshop temperature', condition: 'temperature_high', category: 'system', urgency: 'warning', device_id: WORKSHOP, threshold: 80, hold_seconds: 900, cooldown_seconds: 3600, enabled: true,
      state: 'firing', since: demoSeconds - 2400, value: Math.round(demoTemp(demoSeconds - 300, WORKSHOP) * 10) / 10, observed_at: demoSeconds, reason: 'Condition remains past the threshold', open_incident_id: 9 },
    { id: 16, name: 'Lounge temperature', condition: 'temperature_high', category: 'system', urgency: 'warning', device_id: CPU_REFUSED, threshold: 80, hold_seconds: 900, cooldown_seconds: 3600, enabled: true,
      state: 'unknown', since: null, value: null, observed_at: null,
      reason: 'No fresh, valid five-minute temperature reading is stored for this device (it may have no sensor, or the router may not allow the read); existing incidents are not resolved' },
    { id: 6, name: 'Lounge roaming', condition: 'roam_rate', category: 'wifi', urgency: 'warning', device_id: 3, threshold: 30, hold_seconds: 300, cooldown_seconds: 3600, enabled: true,
      state: 'clear', since: null, value: 2, observed_at: demoSeconds, reason: clearReason },
    // The port alerts (Phase 29), on the core switch: each fires now, and each had an earlier incident that recovered.
    { id: PORT_RULES.flapping, name: 'Core switch flapping', condition: 'port_flapping', category: 'port', urgency: 'warning', device_id: CORE, threshold: 4, hold_seconds: 300, cooldown_seconds: 3600, enabled: true,
      state: 'firing', since: demoSeconds - 1500, get value() { return demoTransitions(CORE, 'lan8') }, observed_at: demoSeconds - 140, open_incident_id: 8,
      get reason() { return `lan8: at least ${demoTransitions(CORE, 'lan8')} link changes seen between polls in the last hour (changes between two polls are not seen)` } },
    { id: PORT_RULES.degraded, name: 'Core switch degraded links', condition: 'port_degraded', category: 'port', urgency: 'warning', device_id: CORE, threshold: 50, hold_seconds: 300, cooldown_seconds: 3600, enabled: true,
      state: 'firing', since: demoSeconds - 2 * day + 300, value: 1, observed_at: demoSeconds - 140, open_incident_id: 7,
      reason: 'lan6 at 100 Mb/s, expected 1 Gb/s (the highest in the last 7 days)' },
    { id: PORT_RULES.ghost, name: 'Core switch ghosts', condition: 'port_ghost', category: 'port', urgency: 'warning', device_id: CORE, threshold: 0, hold_seconds: 900, cooldown_seconds: 3600, enabled: true,
      state: 'firing', since: demoSeconds - 4 * 3600, value: 1, observed_at: demoSeconds - 140, open_incident_id: 6,
      reason: `lan12 (link down): ${demoGhostMAC}; lan11 is left out of ghost rules` },
    // Phase 33: the gateway's remote-site peer stopped handshaking; the idle phone has no threshold and is never counted.
    { id: 17, name: 'Gateway WireGuard peers', condition: 'wireguard_stale', category: 'device', urgency: 'warning', device_id: 1, threshold: 0, hold_seconds: 900, cooldown_seconds: 3600, enabled: true,
      state: 'firing', since: demoSeconds - 95 * 60, value: 1, observed_at: demoSeconds, open_incident_id: 10,
      reason: `Handshake older than its threshold, which is not proof the tunnel is down: wg0 ${demoWGKey(2).slice(0, 8)}… (handshake 2 hours 10 minutes old, threshold 15 minutes)` },
  ],
  incidents: [
    { id: 9, rule_id: 15, rule_name: 'Workshop temperature', device_id: WORKSHOP, device_name: devices[WORKSHOP - 1].name, condition: 'temperature_high', category: 'system', urgency: 'warning',
      state: 'firing', started_at: demoSeconds - 2400, resolved_at: null, value: Math.round(demoTemp(demoSeconds - 2400, WORKSHOP) * 10) / 10, delivery_state: 'not_configured', delivery_error: '',
      channels: [{ channel: 1, state: 'sent' }] },
    // The handshake is 2 h 10 min old. A peer counts once its handshake is older than 15 min, so on the five-minute
    // reads the first that qualified found it 20 min old (1 h 50 min ago); every read since kept it past for the
    // 15-minute hold, so the incident opened 1 h 35 min ago with the handshake 35 minutes old.
    { id: 10, rule_id: 17, rule_name: 'Gateway WireGuard peers', device_id: 1, device_name: devices[0].name, condition: 'wireguard_stale', category: 'device', urgency: 'warning',
      state: 'firing', started_at: demoSeconds - 95 * 60, resolved_at: null, value: 1, delivery_state: 'not_configured', delivery_error: '',
      detail: `wg0 ${demoWGKey(2).slice(0, 8)}… (handshake 35 minutes old, threshold 15 minutes)`, channels: [{ channel: 1, state: 'sent' }] },
    { id: 2, rule_id: 7, rule_name: 'Lab switch offline', device_id: LAB, device_name: devices[LAB - 1].name, condition: 'device_offline', category: 'device', urgency: 'critical',
      state: 'firing', started_at: demoSeconds - offlineFor + 300, resolved_at: null, value: 1, delivery_state: 'not_configured', delivery_error: '',
      channels: [{ channel: 1, state: 'sent' }] },
    { id: 8, rule_id: PORT_RULES.flapping, rule_name: 'Core switch flapping', device_id: CORE, device_name: devices[CORE - 1].name, condition: 'port_flapping', category: 'port', urgency: 'warning',
      state: 'firing', started_at: demoSeconds - 1500, resolved_at: null, value: 6, delivery_state: 'not_configured', delivery_error: '',
      detail: 'lan8: at least 6 link changes seen between polls in the last hour', channels: [{ channel: 1, state: 'sent' }] },
    { id: 7, rule_id: PORT_RULES.degraded, rule_name: 'Core switch degraded links', device_id: CORE, device_name: devices[CORE - 1].name, condition: 'port_degraded', category: 'port', urgency: 'warning',
      state: 'firing', started_at: demoSeconds - 2 * day + 300, resolved_at: null, value: 1, delivery_state: 'not_configured', delivery_error: '',
      detail: 'lan6 at 100 Mb/s, expected 1 Gb/s (the highest in the last 7 days)', channels: [{ channel: 1, state: 'sent' }] },
    { id: 6, rule_id: PORT_RULES.ghost, rule_name: 'Core switch ghosts', device_id: CORE, device_name: devices[CORE - 1].name, condition: 'port_ghost', category: 'port', urgency: 'warning',
      state: 'firing', started_at: demoSeconds - 4 * 3600, resolved_at: null, value: 1, delivery_state: 'not_configured', delivery_error: '',
      detail: `lan12 (link down): ${demoGhostMAC}`, channels: [{ channel: 1, state: 'sent' }] },
    { id: 1, rule_id: 2, rule_name: 'Sustained WAN latency', device_id: 1, device_name: devices[0].name, condition: 'wan_latency', category: 'internet', urgency: 'warning',
      // Buckets are judged when complete: the second breached bucket ends the 300 s hold, the first recovered one ends it.
      state: 'resolved', started_at: latencySpike + 600, resolved_at: latencySpikeEnd + 300, value: Math.round(metricValue('site_wan_latency_ms', latencySpikeEnd, 1) * 10) / 10, delivery_state: 'not_configured', delivery_error: '',
      channels: [{ channel: 1, state: 'sent' }] },
    { id: 5, rule_id: PORT_RULES.flapping, rule_name: 'Core switch flapping', device_id: CORE, device_name: devices[CORE - 1].name, condition: 'port_flapping', category: 'port', urgency: 'warning',
      state: 'resolved', started_at: demoSeconds - 3 * day, resolved_at: demoSeconds - 3 * day + 2400, value: 1, delivery_state: 'not_configured', delivery_error: '',
      detail: 'lan8: at least 5 link changes seen between polls in the last hour', channels: [{ channel: 1, state: 'sent' }] },
    { id: 4, rule_id: PORT_RULES.degraded, rule_name: 'Core switch degraded links', device_id: CORE, device_name: devices[CORE - 1].name, condition: 'port_degraded', category: 'port', urgency: 'warning',
      state: 'resolved', started_at: demoSeconds - 5 * day, resolved_at: demoSeconds - 5 * day + 3600, value: 0, delivery_state: 'not_configured', delivery_error: '',
      detail: 'lan8: 212 errors in the last hour', channels: [{ channel: 1, state: 'sent' }] },
    { id: 3, rule_id: PORT_RULES.ghost, rule_name: 'Core switch ghosts', device_id: CORE, device_name: devices[CORE - 1].name, condition: 'port_ghost', category: 'port', urgency: 'warning',
      state: 'resolved', started_at: demoSeconds - 6 * day, resolved_at: demoSeconds - 6 * day + 1800, value: 0, delivery_state: 'not_configured', delivery_error: '',
      detail: 'lan9 (link down): 02:00:00:29:00:09', channels: [{ channel: 1, state: 'sent' }] },
  ],
  delivery: { configured: false, host: '', enabled: false, last_attempt_at: null, last_success_at: null, last_error: '' },
  channels: [{ id: 1, kind: 'ntfy', name: 'Studio alerts', host: 'ntfy.example.net', revision: 'demo-1', enabled: true, queued: 0,
    last_attempt_at: demoSeconds - offlineFor + 302, last_success_at: demoSeconds - offlineFor + 302, last_error: '' }],
  private_ntfy: { allowed: false, changed_at: null, changed_by: '' }, push: { removed: [] },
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
/** The Owner switched the provider to their own LibreSpeed server a day ago, after the newest Cloudflare test, and has run it
 *  twice since. Those two runs measure the path to that server, so they are never read against the plan; the alert still
 *  waits for Cloudflare. */
const providerChangedAt = demoSeconds - day
const libreSpeed = [[3, 941, 936], [20, 938, 931]] as const
const cloudflareJobs = demoSpeed.map(([daysAgo, down, up], index) => {
  const failed = down === 0
  // An hour apart per row, starting an hour back, so even the newest finished more than 24 hours before demoNow.
  const created = demoNow - daysAgo * day * 1000 - (index + 1) * 3_600_000
  return { id: `demo-speed-${index}`, plan_id: 'demo-read-only', state: failed ? 'failed' as const : 'completed' as const, phase: failed ? 'failed' as const : 'complete' as const,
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
})
const libreJobs = libreSpeed.map(([hoursAgo, down, up], index) => {
  const created = demoNow - hoursAgo * 3_600_000
  return { ...cloudflareJobs[0], id: `demo-libre-${index}`, state: 'completed' as const, phase: 'complete' as const, progress_percent: 100,
    provider: 'LibreSpeed', endpoint: 'https://speed.example.net/', created_at: created, finished_at: created + 25_000,
    download_mbps: down, upload_mbps: up, idle_latency_ms: 1.4, idle_jitter_ms: .3, error: null,
    contracted_download_mbps: 1000, contracted_upload_mbps: 200, contracted_plan_revision: demoPlanRevision }
})
export const speedTests: SpeedTestCollection = {
  jobs: [...libreJobs, ...cloudflareJobs].sort((a, b) => b.created_at - a.created_at), active: null,
  test: { plan_id: 'demo-read-only', provider: 'LibreSpeed', method: 'illustrative result', provenance: 'controller-host', endpoint: 'https://speed.example.net/',
    download_endpoint: '', upload_endpoint: '', estimated_bytes: 0, max_duration_seconds: 0 }, limits: { max_history: 500 },
  disclosure: { vantage_point: 'demo', router_management_calls: false, router_changes: false, saturation_warning: 'Speed tests cannot run in the isolated demo.', privacy: 'All results are generated locally; nothing is sent to a provider.',
    provider_note: 'This is the Owner\'s own LibreSpeed server. The test measures the path from the controller host to it: a server on this network measures the local network, not the internet connection, so its results are never compared with the internet plan or with Cloudflare\'s.' },
  provider: { provider: 'librespeed', server_url: 'https://speed.example.net/', revision: 2, changed_at: providerChangedAt, changed_by: 'demo-owner' },
  contracted_plan: { download_mbps: 1000, upload_mbps: 200, updated_at: demoPlanRevision, updated_by: 'demo-owner' },
  // The newest completed Cloudflare test (index 0) is the one the decision judged; LibreSpeed runs are never evidence.
  below_plan_evidence: { usable: false, job_id: 'demo-speed-0',
    reason: 'The latest completed Cloudflare speed test is more than 24 hours old; a stale test is never evidence, and nothing runs tests on a schedule. Run a new test against Cloudflare' },
}

/** One SNMP switch: a PoE port linked at 100 Mbps, an uplink, an empty port and one its owner turned off. */
const snmpPort = (index: number, values: Partial<SNMPPort>): SNMPPort => ({ index, name: `Port ${index}`, physical: true, admin: 'up', oper: 'up', speed_mbps: 1000, duplex: 'full',
  rx_bps: 0, tx_bps: 0, rx_errors: 0, tx_errors: 0, poe: { enabled: true, state: 'searching', class: null }, ...values })
export const snmpTargets: SNMPTargets = { max_targets: 16, interval_s: 60, targets: [{ id: 1, name: 'Rack switch', host: 'switch.example.net', port: 161, enabled: true, readable: true,
  revision: 1, changed_at: demoNow - 9 * day * 1000, changed_by: 'demo-owner', state: 'ok', attempted_at: demoNow - 20_000, reading: { read_at: demoNow - 20_000, sys_name: 'rack-switch',
    sys_descr: 'Example 4-port PoE switch', uptime_s: 41 * day, cpu_percent: null, memory_used_bytes: null, memory_total_bytes: null, poe_budget_w: 60, poe_used_w: 11, notes: [],
    ports: [snmpPort(1, { speed_mbps: 100, rx_bps: 1_900_000, tx_bps: 240_000, poe: { enabled: true, state: 'delivering', class: 4 } }),
      snmpPort(2, { rx_bps: 420_000, tx_bps: 38_000_000 }), snmpPort(3, { oper: 'down', speed_mbps: null, duplex: undefined }),
      snmpPort(4, { admin: 'down', oper: 'down', speed_mbps: null, duplex: undefined, poe: { enabled: false, state: 'disabled', class: null } })] } }] }

/** A saved AdGuard Home connection on an example host. The demo never checks it. */
export const adguardConfig: AdGuardConfig = { configured: true, url: 'https://dns.example.net', username: 'demo-reader', has_password: true, tls_fingerprint: '', revision: 4 }

/** Hourly AdGuard Home totals since the Owner turned history on 41 days ago, polled every hour. Nine days ago 29 hours
 *  passed between good polls (AdGuard Home's password had been changed and not yet updated here); the first poll after
 *  the fix read back AdGuard Home's last 23 completed hours, so the six oldest could not be recovered: missing, not zero. */
const adguardSince = Math.floor(demoNow / 3_600_000) * 3_600_000 - 41 * day * 1000
const adguardGap = [demoNow - 9 * day * 1000, demoNow - 9 * day * 1000 + 6 * 3_600_000]
export function adguardHistory(range: AdGuardHistoryRange, now = Date.now()): AdGuardHistory {
  const to = Math.floor(now / 3_600_000) * 3_600_000
  const from = to - { '24h': 24, '7d': 168, '30d': 720, '90d': 2160 }[range] * 3_600_000
  const points: AdGuardHour[] = []
  for (let hour = Math.max(from, adguardSince); hour < to; hour += 3_600_000) {
    if (hour >= adguardGap[0] && hour < adguardGap[1]) continue
    const n = hour / 3_600_000
    const daylight = Math.max(0, Math.sin(((n % 24) - 6) / 24 * 2 * Math.PI))
    const queries = Math.round(260 + daylight * 2400 + frac(n, 31) * 380)
    points.push({ hour, queries, blocked: Math.round(queries * (.11 + frac(n, 37) * .07)) })
  }
  // Polled four minutes past each hour: the newest poll is this hour's if that has happened, else the last hour's.
  const polled = to + 240_000 <= now ? to + 240_000 : to - 3_360_000
  return { enabled: true, interval_s: 3600, revision: adguardConfig.revision, changed_at: adguardSince - 600_000, changed_by: 'demo-owner',
    last_attempt_at: polled, last_success_at: polled, last_outcome: 'ok', bucket_s: 3600, retention_days: 90, range, from, to, points }
}

/** MQTT publishing to an example broker with Home Assistant discovery on. The disclosure and caveats are the controller's
 *  words (internal/api/mqtt.go). */
const mqttPrefix = 'oonfeewrt'
export const mqttSetting: MQTTSetting = {
  configured: true, host: 'mqtt.example.net', port: 8883, tls: true, tls_fingerprint: '', username: 'demo-publisher', has_password: true,
  topic_prefix: mqttPrefix, client_id: 'oonfeewrt-demo-0001', enabled: true, revision: 6, changed_at: demoSeconds - 12 * day, changed_by: 'demo-owner',
  topics: { status: `${mqttPrefix}/status`, devices: `${mqttPrefix}/devices/+/state`, wan: `${mqttPrefix}/wan/state`, alerts: `${mqttPrefix}/alerts`, test: `${mqttPrefix}/test` },
  status: { state: 'connected', last_error: '', last_error_at: null, connected_at: demoSeconds - 2 * day, last_publish_at: demoSeconds - 40,
    published: 18_342, queued_alerts: 0, dropped_alerts: 0 },
  disclosure: [
    'Each adopted router by number, never by name: its role, functions, status (online, offline, paused or unknown), OpenWrt release number (such as 24.10.0, nothing else the router reports), last-seen time, management mode and the number of wireless clients on it.',
    'The internet connection as the dashboard shows it: the gateway router\'s number, whether the gateway\'s probe gets an answer, latency, loss, download and upload rates, and when each was measured.',
    'Each alert as it opens and resolves, by number: the incident, the rule, the router it concerns, its condition, category and urgency, when it started and resolved, the measured value, and when the controller queued it. Rule names are not sent. A client alert says only "client", never which client.',
    'To connect, the broker gets the controller\'s client identifier, the saved username and password, and an "offline" message it keeps for the status topic and sends when the connection ends. Test connection logs in with the same username and password under a second identifier and no "offline" message; while publishing is off it sends no message, and while it is on it sends one to the test topic saying when it was sent.',
    'No client MAC address, client name or client address is ever sent, and no router name, MAC address or IP address.',
  ],
  caveats: [
    'Anyone the broker allows to subscribe to these topics can read every message described above. The username and password go to the broker only, to log in.',
    'Router and internet states are kept on the broker. A removed router\'s state is cleared at a later sweep while connected, with no deadline; a new broker or topic prefix leaves the old one\'s kept states for you to clear there.',
    'Messages are sent at most once: the broker confirms none of them. Nothing is published until you turn publishing on (only Test connection logs in before that); then every router\'s current state is sent at once, including when each was last seen.',
  ],
  default_topic_prefix: mqttPrefix,
  discovery: { enabled: true, prefix: 'homeassistant', default_prefix: 'homeassistant', topic: 'homeassistant/+/+/config', retained_prefix: 'homeassistant',
    disclosure: [
      'One kept message for the controller, describing six Home Assistant entities: five read the internet topic (internet reachable, latency, loss, download and upload, each shown as unknown once its measurement is no longer fresh), and Alerts reads the alerts topic as alerts open and resolve.',
      'One kept message for each adopted router, describing its state topic as three entities: status, number of wireless clients and OpenWrt release. A router is named "oonfeeWRT router" and its number, never by the name you gave it, and keeps its entities when you rename it. A router removed and later replaced under the same number gets new entities.',
      'Each message carries a random identifier for this controller, made when discovery is first turned on, a router\'s message also a random identifier made when that router was adopted, and the topic names above. No client MAC address, client name or client address is ever sent, and no router name, MAC address or IP address.',
    ],
    caveats: [
      'Anyone the broker allows to subscribe to the discovery topic can read these messages. Home Assistant can add these devices when its MQTT discovery is enabled and listening on this prefix.',
      'Discovery messages are kept on the broker, under the discovery prefix, while discovery is on. Removing a router from the fleet, turning discovery off or changing the prefix clears them at a later sweep while publishing is on and connected; while publishing is off they are cleared when it is next turned on. A new broker, or removing the broker connection, leaves them for you to clear on the old broker, as it leaves the router states.',
    ] },
}

/** A standalone binary install one release behind. The versions are numbered as the controller's checker requires (the
 *  installed one carries build metadata saying it is a demo); the release source is an example host. It cannot update
 *  from the demo: the plan is never ready, so the Update now button stays disabled and says why. The last update is synthetic. */
export const controllerUpdate: ControllerUpdateStatus = {
  state: 'available', current_version: 'v0.9.0+demo', install_kind: 'binary', latest_version: '0.9.1', latest_tag: 'v0.9.1',
  release_url: 'https://releases.example.org/oonfeewrt/v0.9.1', update_available: true,
  checked_at: new Date(demoNow - 3 * 3_600_000).toISOString(), next_check_at: new Date(demoNow + 9 * 3_600_000).toISOString(),
  message: 'Synthetic release status: this demonstration never contacts a release server, and no controller is running behind it.',
  install: { ready: false, reason_code: 'demo', reason: 'The demo cannot update a controller: there is none behind this page. Nothing is downloaded or installed.',
    source: 'https://releases.example.org/oonfeewrt/', source_overridden: false,
    key_fingerprint: 'SHA256:3q2+7wAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA', executable: '/opt/oonfeewrt/bin/oonfeewrt',
    health_timeout_seconds: 120, min_export_passphrase_characters: 12,
    // Unix milliseconds, as the controller's update record keeps them.
    last: { id: 'demo-update-1', state: 'completed', from_version: 'v0.8.4+demo', to_tag: 'v0.9.0', started_at: demoNow - 19 * day * 1000,
      finished_at: demoNow - 19 * day * 1000 + 95_000, previous: '/opt/oonfeewrt/bin/oonfeewrt.previous', backup_file: '/var/lib/oonfeewrt/backups/before-v0.9.0.oowrtbak' } },
}

const minutesText = (s: number) => { const m = Math.floor(s / 60); return m === 1 ? '1 minute' : `${m} minutes` }

/**
 * The signal matrix and sticky verdicts as GET /clients/signal answers them (Phase 31), with the owner's threshold at
 * -72 dBm for 20 minutes. As on a real fleet, almost every client is reported by one access point only: hostapd lists
 * associated stations, so a client is heard elsewhere only by having roamed there in the last day. A handful did. Of the
 * weak clients, Studio phone 4 and Reception laptop are inferred sticky, Library laptop 2 and Library phone were weak
 * with nowhere better, the monitor-only Upstairs access point's network has no neighbour list, and the rest were weak
 * for less than the 20 minutes.
 */
export function signalMatrix(): SignalMatrix {
  const threshold = -72
  const dwellS = 20 * 60
  const at = (minutesAgo: number) => demoNow - minutesAgo * 60_000
  const aps = devices.filter((device) => device.functions?.includes('ap'))
  const name = (id: number) => devices[id - 1].name
  const cells = new Map<string, SignalCell[]>()
  const add = (mac: string, cell: SignalCell) => cells.set(mac, [...(cells.get(mac) ?? []), cell])
  const live = (id: number, dBm: number | null): SignalCell => ({ device_id: id, live: true, live_dbm: dBm, live_partial: id === 3 || id === GALLERY, last_dbm: dBm, last_at: dBm == null ? null : at(5), buckets: dBm == null ? 0 : 288 })
  const earlier = (id: number, dBm: number, minutesAgo: number, buckets: number): SignalCell => ({ device_id: id, live: false, live_dbm: null, live_partial: false, last_dbm: dBm, last_at: at(minutesAgo), buckets })
  clients.forEach((client, index) => {
    if (client.online && client.device_id != null) {
      add(client.mac, live(client.device_id, client.association_ambiguous ? null : client.signal ?? null))
      // One online client in fourteen roamed here from another access point earlier in the day.
      if (!client.association_ambiguous && frac(index, 9) < .07) {
        const other = aps[(aps.findIndex((ap) => ap.id === client.device_id) + 1) % aps.length].id
        add(client.mac, earlier(other, Math.round(-55 - frac(index, 10) * 20), 60 + Math.round(frac(index, 11) * 600), 6 + Math.round(frac(index, 12) * 40)))
      }
    } else if (!client.online && placeAP.has(client.mac) && client.last_seen != null && demoSeconds - client.last_seen < day) {
      add(client.mac, earlier(placeAP.get(client.mac)!, Math.round(-50 - frac(index, 13) * 25), Math.ceil((demoSeconds - client.last_seen) / 300) * 5, 12))
    }
  })
  const byName = (n: string) => clients.find((client) => client.name === n)!
  const roamed: Array<[client: string, ap: number, dBm: number, minutesAgo: number]> = [
    ['Studio phone 4', 3, -61, 70], ['Library laptop 2', 7, -79, 40], ['Library laptop 2', 2, -77, 300], ['Library phone', 7, -80, 55],
    ['Design laptop', 3, -58, 400], ['Design laptop', 6, -66, 900], ['Design laptop', 12, -63, 1200],
  ]
  for (const [n, ap, dBm, ago] of roamed) add(byName(n).mac, earlier(ap, dBm, ago, 8))

  const bssOf = (id: number, client: Client) => bssidOf(id, client.group === 'Guests' ? 1 : 0, client.band === '2g' ? 1 : 0)
  const ssidOf = (client: Client) => client.group === 'Guests' ? 'Studio guests' : 'Studio demo'
  const reading = (mac: string, id: number) => cells.get(mac)?.find((cell) => cell.device_id === id && !cell.live)
  const candidate = (client: Client, id: number, noReading = 'this access point stored no signal for the client in the last 24 hours'): StickyCandidate => {
    const r = reading(client.mac, id)
    return { bssid: bssOf(id, client), ssid: ssidOf(client), device_id: id, device_name: name(id), iface: client.band === '2g' ? 'phy1-ap0' : 'phy0-ap0', counted: true,
      reading_dbm: r?.last_dbm ?? null, reading_at: r?.last_at ?? null, ...(r ? {} : { reading_why: noReading }), ruled_out: r?.last_dbm != null && r.last_dbm < threshold }
  }
  // The client's own access point's other radio, which the neighbour list names but is not another access point.
  const ownRadio = (client: Client, id: number): StickyCandidate => ({ bssid: bssOf(id, client).replace(/.$/, client.band === '2g' ? '0' : '1'), ssid: ssidOf(client),
    device_id: id, device_name: name(id), iface: client.band === '2g' ? 'phy0-ap0' : 'phy1-ap0', counted: false,
    not_counted_why: 'another radio of the same access point, not another access point', reading_dbm: null, reading_at: null, ruled_out: false })
  const special: Record<string, { state: StickyView['state']; dwellMin: number; candidates: number[]; why?: string }> = {
    'Studio phone 4': { state: 'sticky', dwellMin: 45, candidates: [3, LIBRARY] },
    'Reception laptop': { state: 'sticky', dwellMin: 35, candidates: [GALLERY, WORKSHOP] },
    'Library laptop 2': { state: 'weak_no_alternative', dwellMin: 60, candidates: [GARDEN, 2] },
    'Library phone': { state: 'weak_no_alternative', dwellMin: 25, candidates: [GARDEN] },
    'Annex thermostat': { state: 'bss_not_listed', dwellMin: 90, candidates: [] },
  }
  const verdict = (client: Client): StickyView => {
    const id = client.device_id ?? null
    const base: StickyView['inputs'] = { device_id: null, device_name: '', iface: '', bssid: '', ssid: '', threshold_dbm: threshold, min_dwell_s: dwellS,
      latest_dbm: null, latest_at: null, weak_since: null, dwell_s: 0, dwell_capped: false, elsewhere_at: null, neighbour_run_at: lastNeighbours.at, candidates: [] }
    if (!client.online || id == null) return { state: 'not_associated', inferred: true, inputs: base,
      reason: 'No access point that answered recently listed this client as associated at its last poll, so it is not judged. No association report is not proof it left.' }
    if (client.association_ambiguous) return { state: 'ambiguous', inferred: true, inputs: base,
      reason: 'More than one access point or Wi-Fi network listed this client at the last poll, so there is no single access point to judge it on.' }
    const upstairs = id === UPSTAIRS
    const inputs = { ...base, device_id: id, device_name: name(id), iface: client.band === '2g' ? 'phy1-ap0' : 'phy0-ap0',
      bssid: upstairs ? `02:00:5e:30:0a:0${client.band === '2g' ? 1 : 0}` : bssOf(id, client), ssid: upstairs ? 'Upstairs (configured on the router)' : ssidOf(client),
      latest_dbm: client.signal ?? null, latest_at: client.signal == null ? null : at(5) }
    if (client.signal == null) return { state: 'no_recent_reading', inferred: true, inputs,
      reason: 'No stored signal for this client from its access point in the last two complete five-minute periods, so it is not judged. The signal is stored only while a screen is watching the access point; a gap is unknown, not weak.' }
    if (client.signal >= threshold) return { state: 'not_weak', inferred: true, inputs, reason: 'Its latest stored signal is at or above the threshold.' }
    const s = special[client.name] ?? { state: 'weak_short' as const, dwellMin: 5 + (client.signal % 3 === 0 ? 5 : 10), candidates: [] }
    const elsewhere = cells.get(client.mac)?.filter((cell) => !cell.live && cell.device_id !== id).reduce<number | null>((m, cell) => Math.max(m ?? 0, cell.last_at ?? 0), null) ?? null
    const weak = { ...inputs, weak_since: at(s.dwellMin), dwell_s: s.dwellMin * 60, elsewhere_at: elsewhere,
      candidates: [...s.candidates.map((c) => candidate(client, c)), ...(s.state === 'sticky' ? [ownRadio(client, id)] : [])] }
    const dwell = minutesText(weak.dwell_s)
    switch (s.state) {
      case 'sticky': return { state: 'sticky', inferred: true, inputs: weak, reason: `Inferred sticky: below the threshold on ${name(id)} for ${dwell} while the neighbour lists named another access point of ${weak.ssid} on the same band. Whether it would have heard the client better is not measured; a reading shown is from an earlier stay.` }
      case 'weak_no_alternative': return { state: 'weak_no_alternative', inferred: true, inputs: weak, reason: `Weak for ${dwell}. Each other access point of ${weak.ssid} that could be checked last stored a reading of it below the threshold, from an earlier stay, so no qualifying alternative was observed.` }
      case 'bss_not_listed': return { state: 'bss_not_listed', inferred: true, inputs: weak, reason: `Weak for ${dwell}, but the last 802.11k neighbour cycle did not read the network this client is on, so there is no list of where it could go.` }
      default: return { state: 'weak_short', inferred: true, inputs: weak, reason: `Below the threshold for ${dwell} of stored five-minute averages, less than the 20 minutes the threshold asks for.` }
    }
  }
  return {
    from: demoNow - day * 1000, to: demoNow, bucket_s: 300,
    setting: { rssi_dbm: threshold, dwell_min: 20, revision: 2, changed_at: demoSeconds - 3 * day, changed_by: 'owner' },
    access_points: aps.map((ap) => ({ device_id: ap.id, name: ap.name, live_read: ap.id !== 3 && ap.id !== GALLERY })),
    clients: clients.filter((client) => cells.has(client.mac)).map((client) => ({ mac: client.mac, cells: cells.get(client.mac)!, sticky: verdict(client) }))
      .sort((a, b) => a.mac.localeCompare(b.mac)),
    sources: [
      { name: 'hostapd', used: true, covers: 'On every poll, each access point lists the clients associated to it, with their signal. Shown as "at last poll"; not stored. An access point a client is not associated to sends no report of it.' },
      { name: 'iwinfo', used: true, covers: 'The stored five-minute signal, and the only input to the sticky verdict\'s time below the threshold. It is read only while a screen is watching that access point, so the stored history has gaps whenever nobody was, and a gap is never counted as weak. Like hostapd, it lists associated clients only.' },
      { name: 'usteer', used: false, covers: 'The controller reads usteer\'s lists of access points only. Those lists carry no client and no signal, so usteer does not say which access points hear a client. Its per-client lists need access the controller does not have.' },
    ],
  }
}

/** GET /devices/{id}/wireguard for the demo: every state the tab can show, each on its own device. */
export function wireGuardReport(id: number): WireGuardPeersResult {
  const device = devices.find((item) => item.id === id)!
  const base = { device_id: id, device_name: device.name, device_mac: device.mac, paused: id === GALLERY, interval_s: 300, stale_after_s: 900,
    fresh_for_s: 0,
    rule_active: id === 1, interfaces: [] }
  const read = { ...base, read_at: demoSeconds, fresh_for_s: 900 }
  switch (id) {
    case 1: return { ...read, state: 'peers', interfaces: [{ name: 'wg0', peers: demoWGPeers.map((p): WireGuardPeer => {
      const judgement = p.threshold == null ? 'off' : p.handshakeAge > p.threshold * 60 ? 'past' : 'within'
      return {
        public_key: p.key, handshake_state: 'observed', last_handshake: demoSeconds - p.handshakeAge, handshake_age_s: p.handshakeAge,
        rx_bytes: p.rx, tx_bytes: p.tx, series_key: demoWGSeriesKey(p.key), stale_after_min: p.threshold,
        setting_revision: p.threshold == null ? 0 : 1, setting_changed_at: p.threshold == null ? null : demoSeconds - 6 * day,
        ...(p.threshold == null ? {} : { setting_changed_by: 'demo-owner' }), judgement,
        judgement_reason: judgement === 'off'
          ? 'No stale threshold is set, so this peer is never judged: a peer with no traffic does not handshake, and an old handshake can mean the tunnel is simply idle'
          : `The latest handshake was ${judgement === 'past' ? 'older than' : 'within'} its threshold of 15 minutes when last read`,
      }
    }) }] }
    case CORE: return { ...read, state: 'no_peers', interfaces: [{ name: 'wg0', peers: [] }] }
    // The far end of the gateway's first peer (Phase 34): one peer, pointing back at the gateway, never judged.
    case UPSTAIRS: return { ...read, state: 'peers', interfaces: [{ name: 'wg0', peers: [{
      public_key: demoWGGatewayKey, handshake_state: 'observed', last_handshake: demoSeconds - 70, handshake_age_s: 70,
      rx_bytes: 421_000_000, tx_bytes: 1_843_000_000, series_key: demoWGSeriesKey(demoWGGatewayKey), stale_after_min: null,
      setting_revision: 0, setting_changed_at: null, judgement: 'off',
      judgement_reason: 'No stale threshold is set, so this peer is never judged: a peer with no traffic does not handshake, and an old handshake can mean the tunnel is simply idle',
    }] }] }
    // The controller's own sentences for each case (internal/daemon/wireguard.go, internal/collector/wireguard.go).
    case CPU_REFUSED: return { ...base, state: 'unavailable', read_at: null,
      reason: 'The router’s access list does not let the controller run the wg reads; refreshing controller access on this device installs the current list, which grants exactly them.' }
    case ANNEX: return { ...base, state: 'unavailable', read_at: null,
      reason: 'The router has no /usr/bin/wg (OpenWrt package wireguard-tools), so WireGuard cannot be read.' }
    case LAB: return { ...base, state: 'unavailable', read_at: demoSeconds - offlineFor, reason: 'The router did not answer the last poll, so the last WireGuard read is not current.' }
    case GALLERY: return { ...base, state: 'not_read', read_at: null, reason: 'Polling of this device is paused, so WireGuard is not read.' }
    default: return { ...read, state: 'absent' }
  }
}

/** The gateway's own public key, as the Upstairs access point's peer names it. */
const demoWGGatewayKey = demoWGKey(9)

/** The current map's tunnels (Phases 34 and 41), as the controller would infer them from the reads above: the
 *  gateway's first peer is the Upstairs access point (its key is Upstairs's own wg0 key; endpoint, allowed IP and the
 *  key listed back agree), its second is a client its neighbour table confirms at its LAN endpoint, its third's
 *  endpoint is Upstairs's address but its key is not Upstairs's own (a host behind it), so it stays unresolved, and
 *  the core switch is still on the Phase 34 access list, so its own keys are not read. */
function demoTunnels(): { tunnels: TopologyTunnel[]; wireguard: TopologyWireGuardState[] } {
  const at = demoSeconds * 1000
  const client = clients.find((item) => item.online && wiredPort.has(item.mac)) ?? clients[0]
  const peer = (device: number, key: string, endpoint: string, allowed: string[], handshake: number): TopologyEvidence => ({
    kind: 'wireguard_peer', source: 'wg.show', device_id: device,
    detail: { interface: 'wg0', public_key: key, endpoint, allowed_ips: allowed, latest_handshake: handshake },
  })
  const clue = (device: number, kind: string, summary: string, source = 'wg.show'): TopologyEvidence => ({ kind, source, device_id: device, detail: { summary } })
  const gw = devices[0].name, up = devices[UPSTAIRS - 1].name
  const ref = (device: number, key: string) => `${device}:wg0:${key.replace(/=+$/, '').replace(/\+/g, '-').replace(/\//g, '_')}`
  const base = { parent_port: 'wg0', medium: 'tunnel' as const, last_seen: at, ambiguities: [] as string[] }
  const [first, second, third, fourth] = demoWGPeers
  // As Go counts them (infer.go): every other router, its own keys read when its WireGuard read is current and the
  // core switch's access list did not refuse the key read.
  const others = devices.filter((device) => device.id !== 1)
  const keysChecked = others.filter((device) => device.id !== CORE && ['peers', 'no_peers', 'absent'].includes(wireGuardReport(device.id).state)).length
  const keysUnread = others.length - keysChecked
  const tunnels: TopologyTunnel[] = [
    { ...base, id: `wg:${ref(1, first.key)}`, parent_id: 'device:1', parent_device_id: 1, child_id: `device:${UPSTAIRS}`, child_name: up,
      confidence: 'inferred', resolved: true, evidence: [
        peer(1, first.key, '203.0.113.40:51820', ['10.44.0.2/32', '192.168.20.0/24'], demoSeconds - first.handshakeAge),
        clue(UPSTAIRS, 'tunnel_public_key', `${up}'s own-key read gives its WireGuard interface wg0 the public key ${first.key}, and ${gw} lists that key as a peer on wg0.`),
        clue(1, 'tunnel_allowed_ip', `${gw}'s WireGuard read gives the peer the allowed IP 10.44.0.2/32, and netifd on ${up} reports that address on its WireGuard interface wg0.`),
        clue(1, 'tunnel_endpoint_address', `${gw}'s WireGuard read gives the peer the endpoint 203.0.113.40, which is ${up}'s address on wan.`),
        clue(UPSTAIRS, 'tunnel_reverse_peer', `${up} lists ${gw}'s own wg0 key as a peer on wg0: each configuration names the other.`),
      ] },
    { ...base, id: `wg:${ref(1, fourth.key)}`, parent_id: 'device:1', parent_device_id: 1, child_id: `tunnel:${ref(1, fourth.key)}`, child_name: 'Unresolved peer',
      confidence: 'ambiguous', resolved: false,
      reason: `the endpoint ${client.ipv4} is held by ${client.name} in ${gw}'s neighbour table, but no read binds the peer's public key to a host, so the far end is not named`,
      ambiguities: [`the far end of this tunnel is unresolved: the endpoint ${client.ipv4} is held by ${client.name} in ${gw}'s neighbour table, but no read binds the peer's public key to a host, so the far end is not named`],
      evidence: [
        peer(1, fourth.key, `${client.ipv4}:41222`, ['10.44.0.3/32'], demoSeconds - fourth.handshakeAge),
        clue(1, 'tunnel_client_address', `The peer's endpoint ${client.ipv4} is in ${gw}'s own subnet 192.0.2.0/24 (lan), the peer completed a handshake within 5 minutes of the read, and ${gw}'s neighbour table, read recently, has exactly one confirmed entry there: ${client.name} (REACHABLE) on br-lan. The peer's key is not the own key of any of the ${keysChecked} other routers whose keys were read (${keysUnread} not read). The entry names the LAN host seen at the endpoint address; the owner of the peer key is unknown.`,
          'ip-4-neigh'),
      ] },
    { ...base, id: `wg:${ref(1, second.key)}`, parent_id: 'device:1', parent_device_id: 1, child_id: `tunnel:${ref(1, second.key)}`, child_name: 'Unresolved peer',
      confidence: 'ambiguous', resolved: false,
      reason: `the endpoint 192.0.2.211 is in ${gw}'s subnet 192.0.2.0/24, but no recent, confirmed entry of ${gw}'s neighbour table on br-lan gives it a MAC address`,
      ambiguities: [`the far end of this tunnel is unresolved: the endpoint 192.0.2.211 is in ${gw}'s subnet 192.0.2.0/24, but no recent, confirmed entry of ${gw}'s neighbour table on br-lan gives it a MAC address`],
      evidence: [peer(1, second.key, '192.0.2.211:51820', ['10.44.0.4/32'], demoSeconds - second.handshakeAge)] },
    { ...base, id: `wg:${ref(1, third.key)}`, parent_id: 'device:1', parent_device_id: 1, child_id: `tunnel:${ref(1, third.key)}`, child_name: 'Unresolved peer',
      confidence: 'ambiguous', resolved: false,
      reason: `the endpoint 203.0.113.40 is ${up}'s address, but the peer's public key matches none of the WireGuard keys read from ${up} at its last read (it may be a host behind it, or an old configuration)`,
      ambiguities: [`the far end of this tunnel is unresolved: the endpoint 203.0.113.40 is ${up}'s address, but the peer's public key matches none of the WireGuard keys read from ${up} at its last read (it may be a host behind it, or an old configuration)`],
      evidence: [
        peer(1, third.key, '203.0.113.40:40112', ['10.44.0.9/32'], demoSeconds - third.handshakeAge),
        clue(1, 'tunnel_endpoint_address', `${gw}'s WireGuard read gives the peer the endpoint 203.0.113.40, which is ${up}'s address on wan.`),
      ] },
    { ...base, id: `wg:${ref(UPSTAIRS, demoWGGatewayKey)}`, parent_id: `device:${UPSTAIRS}`, parent_device_id: UPSTAIRS, child_id: 'device:1', child_name: gw,
      confidence: 'inferred', resolved: true, evidence: [
        peer(UPSTAIRS, demoWGGatewayKey, '198.51.100.7:51820', ['10.44.0.1/32'], demoSeconds - 70),
        clue(1, 'tunnel_public_key', `${gw}'s own-key read gives its WireGuard interface wg0 the public key ${demoWGGatewayKey}, and ${up} lists that key as a peer on wg0.`),
        clue(UPSTAIRS, 'tunnel_allowed_ip', `${up}'s WireGuard read gives the peer the allowed IP 10.44.0.1/32, and netifd on ${gw} reports that address on its WireGuard interface wg0.`),
        clue(UPSTAIRS, 'tunnel_endpoint_address', `${up}'s WireGuard read gives the peer the endpoint 198.51.100.7, which is ${gw}'s address on wan.`),
        clue(1, 'tunnel_reverse_peer', `${gw} lists ${up}'s own wg0 key as a peer on wg0: each configuration names the other.`),
      ] },
  ]
  // Each router's state is its WireGuard tab's, so the map and the tab never disagree.
  const wireguard = devices.map((device): TopologyWireGuardState => {
    const report = wireGuardReport(device.id)
    return { device_id: device.id, state: report.state, ...(report.reason ? { reason: report.reason } : {}),
      ...(report.read_at != null ? { read_at: report.read_at } : {}),
      ...(device.id === CORE ? { keys_reason: 'The router’s access list does not let the controller read its WireGuard interfaces’ own public keys; refreshing controller access on this device installs the current list, which adds exactly that wg read.' } : {}) }
  })
  return { tunnels, wireguard }
}
