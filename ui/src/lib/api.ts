// The API client.
//
// One place that knows about credentials, CSRF and error shapes, so no screen
// has to. Two rules it enforces on every call:
//
//  - Mutations carry the CSRF header. The token comes from a cookie the page is
//    allowed to read; the session cookie itself is HttpOnly and never touched
//    by this code.
//  - A 401 is not an error to display, it is a state change. It clears the
//    session and lets the app fall back to the sign-in screen rather than
//    leaving a logged-out page showing stale data.

import type { AlertChannel, AlertChannelInput, AlertDelivery, AlertResponse, AlertRule, AlertRuleInput, PrivateNtfy, PushSubscriptionInput } from './alerts'
import type { FirmwareInventory, FirmwareResult } from './firmware'
import type { AdGuardConfig, AdGuardHistory, AdGuardHistoryRange, AdGuardResult, MQTTBrokerInput, MQTTSetting, MQTTTestResult, WireGuardResult } from './integrations'
import { notifyInvalidated, notifyStaged } from './stagedChanges'

export class ApiError extends Error {
  status: number
	  writeState?: 'none' | 'possible'
  /** The decoded response body.
   *
   *  Kept because some non-2xx responses ARE the answer rather than a failure:
   *  un-adopt returns 409 with the full report when phase 2 needs a credential
   *  the controller deliberately does not hold, and the residue list in that
   *  body is the whole point of the reply. */
  body: unknown
  constructor(status: number, message: string, body?: unknown) {
    super(message)
    this.status = status
    this.body = body
    if (body && typeof body === 'object' && 'write_state' in body) {
      const state = (body as { write_state?: unknown }).write_state
      if (state === 'none' || state === 'possible') this.writeState = state
    }
  }
}

/** Fires when the server says we are not signed in. */
export const onUnauthorized = new Set<() => void>()

/** Fires when an API response comes from a different daemon process. */
export const onControllerRestart = new Set<() => void>()
let controllerInstance = ''

/** The controller instance that answered the last API response ('' before any). */
export function currentControllerInstance() { return controllerInstance }

function csrfToken(): string {
  const m = document.cookie.match(/(?:^|;\s*)oonfee_csrf=([^;]*)/)
  return m ? decodeURIComponent(m[1]) : ''
}

async function request<T>(
  path: string,
  init: RequestInit = {},
): Promise<T> {
  const method = (init.method ?? 'GET').toUpperCase()
  const headers = new Headers(init.headers)
  if (init.body !== undefined && !headers.has('Content-Type')) {
    headers.set('Content-Type', 'application/json')
  }
  if (method !== 'GET' && method !== 'HEAD') {
    headers.set('X-Oonfee-CSRF', csrfToken())
  }

  const resp = await fetch(`/api/v1${path}`, {
    ...init,
    headers,
    // Cookies are the session. Without this the browser omits them on
    // same-origin fetch in some configurations and every call 401s.
    credentials: 'same-origin',
  })

  const nextInstance = resp.headers.get('X-OonfeeWRT-Instance') ?? ''
  if (nextInstance) {
    if (controllerInstance && controllerInstance !== nextInstance) {
      controllerInstance = nextInstance
      onControllerRestart.forEach((fn) => fn())
      throw new ApiError(409, 'controller restarted')
    }
    controllerInstance = nextInstance
  }

  const credentialCheck = path === '/login' || path === '/session/password' || path === '/session/reauth'
  if (resp.status === 401 && !credentialCheck) {
    onUnauthorized.forEach((fn) => fn())
  }
  const text = await resp.text()
  let body: unknown
  try {
    body = text ? JSON.parse(text) : undefined
  } catch {
    // Reverse proxies and upstream failures commonly return text or HTML. Keep
    // their HTTP status, but do not leak a JSON SyntaxError past this boundary.
    throw new ApiError(
      resp.status,
      resp.ok
        ? `server returned an invalid response (${resp.status})`
        : `request failed (${resp.status})`,
    )
  }
  if (resp.status === 401 && credentialCheck) {
    const code = body && typeof body === 'object' && 'code' in body
      ? (body as { code?: unknown }).code
      : undefined
    const message = body && typeof body === 'object' && 'error' in body
      ? (body as { error?: unknown }).error
      : undefined
    const credentialWasRejected = path === '/login' || code === 'incorrect_password' ||
      message === 'current password is incorrect'
    if (!credentialWasRejected) onUnauthorized.forEach((fn) => fn())
  }
  if (!resp.ok) {
    const message = body && typeof body === 'object' && 'error' in body &&
      typeof (body as { error?: unknown }).error === 'string'
      ? (body as { error: string }).error
      : `request failed (${resp.status})`
    throw new ApiError(resp.status, message, body)
  }
  if (body === undefined) {
    throw new ApiError(resp.status, `server returned an empty response (${resp.status})`)
  }
  return body as T
}

const get = <T>(path: string, init?: RequestInit) => request<T>(path, init)
const post = <T>(path: string, body?: unknown) =>
  request<T>(path, { method: 'POST', body: body ? JSON.stringify(body) : undefined })
const postRaw = <T>(path: string, body: BodyInit, contentType: string) =>
  request<T>(path, { method: 'POST', body, headers: { 'Content-Type': contentType } })
const patch = <T>(path: string, body: unknown) =>
  request<T>(path, { method: 'PATCH', body: JSON.stringify(body) })
const put = <T>(path: string, body: unknown) =>
  request<T>(path, { method: 'PUT', body: JSON.stringify(body) })
const del = <T>(path: string) => request<T>(path, { method: 'DELETE' })

async function download(
  path: string,
  maxBytes: number,
  expectedBytes: number,
): Promise<{ blob: Blob; filename: string }> {
  if (!Number.isSafeInteger(maxBytes) || maxBytes <= 0 ||
    !Number.isSafeInteger(expectedBytes) || expectedBytes <= 0 || expectedBytes > maxBytes) {
    throw new ApiError(0, 'invalid diagnostic download bounds')
  }
  const resp = await fetch(`/api/v1${path}`, { credentials: 'same-origin' })
  const nextInstance = resp.headers.get('X-OonfeeWRT-Instance') ?? ''
  if (nextInstance) {
    if (controllerInstance && controllerInstance !== nextInstance) {
      controllerInstance = nextInstance
      onControllerRestart.forEach((fn) => fn())
      throw new ApiError(409, 'controller restarted')
    }
    controllerInstance = nextInstance
  }
  if (resp.status === 401) onUnauthorized.forEach((fn) => fn())
  if (!resp.ok) {
    let body: unknown
    try {
      body = JSON.parse(await resp.text())
    } catch {
      body = undefined
    }
    const message = body && typeof body === 'object' && 'error' in body &&
      typeof (body as { error?: unknown }).error === 'string'
      ? (body as { error: string }).error
      : `request failed (${resp.status})`
    throw new ApiError(resp.status, message, body)
  }
  if ((resp.headers.get('Content-Type') ?? '').split(';')[0].trim() !== 'application/zip') {
    throw new ApiError(resp.status, 'server returned a non-ZIP diagnostic download')
  }
  const contentLength = resp.headers.get('Content-Length') ?? ''
  const announcedBytes = /^\d+$/.test(contentLength) ? Number(contentLength) : NaN
  if (!Number.isSafeInteger(announcedBytes) || announcedBytes <= 0 ||
    announcedBytes > maxBytes || announcedBytes !== expectedBytes) {
    throw new ApiError(resp.status, 'server returned an invalid diagnostic download size')
  }
  const disposition = resp.headers.get('Content-Disposition') ?? ''
  const filename = /filename="([^"\r\n]+)"/.exec(disposition)?.[1] ?? 'oonfeewrt-diagnostics.zip'
  const blob = await resp.blob()
  if (blob.size > maxBytes || blob.size !== expectedBytes) {
    throw new ApiError(resp.status, 'server returned an invalid diagnostic download size')
  }
  return { blob, filename }
}

// ---- types, mirroring the Go response structs ----

export interface Device {
  id: number
  mac: string
  name: string
  host: string
  role: string
  /** Independently managed device functions. Older servers and rows may omit
   *  this; `role` remains the compatibility fallback. */
  functions?: DeviceFunction[]
  /** Whether the controller may include this device in desired-state writes.
   *  Absent on older servers and rows, where managed is the historical mode. */
  management_mode?: ManagementMode
  /** Non-empty when the controller cannot prove or enforce the stored
   *  management boundary. Treat as fail-closed operator action, not a warning. */
  management_mode_error?: string
  adopted: boolean
  adopted_at: number | null
  class: string | null
  firmware: string
  /** null means never polled — NOT the epoch. */
  last_seen: number | null
  poll_state: string
  /** 'paused' is an operator's choice, not an observation: the controller holds
   *  no poller for the device, so it is neither online nor offline. */
  status: 'online' | 'offline' | 'pending' | 'paused' | 'unknown'
  /** Unix seconds when an operator paused polling; null when it is polled.
   *  Absent on older servers. */
  paused_at?: number | null
  /** Whether the device has a Ports view and how its ports are read: 'dsa', 'swconfig', or 'unknown' when the
   *  capability probe could not tell. Absent when the device is not given the switch function or the probe found no
   *  switch: such a device has no Ports tab. */
  switch_ports?: 'dsa' | 'swconfig' | 'unknown'
  tier?: string
  quiesced?: boolean
  /** What the device's newest SUCCESSFUL poll measured, held in controller
   *  memory. `null` means no poll has succeeded since the controller started.
   *  Absent on older servers. A failed poll does not clear it: `as_of` says
   *  how old it is, and an offline device keeps its last values. */
  vitals?: DeviceVitals | null
}

export interface DeviceVitals {
  /** Unix SECONDS of the poll these values come from. */
  as_of: number
  /** `null` when system.info gave no uptime: unknown, never 0. A real 0 is a number. */
  uptime_s: number | null
  /** 1-minute load average, already unscaled. No core count is known. `null`
   *  when system.info gave no 1-minute load: unknown, never 0. */
  load1: number | null
  /** `null` when the device reported no memory total: unknown, not 0. */
  mem_pct: number | null
  /** CPU busy over total between this poll's /proc/stat reading and the
   *  previous one, in percent. Set only when `cpu_state` is 'measured'. */
  cpu_pct?: number | null
  /** 'settling' after a first reading (start, restart, counter reset, gap);
   *  'unavailable' when the read was refused, missing or unreadable. Absent
   *  when this controller or poll did not read CPU: the load average stands in. */
  cpu_state?: CPUState
  /** Why there is no figure, for 'settling' and 'unavailable'. */
  cpu_reason?: string
  /** The hottest valid thermal zone of this poll, in °C. Set only when
   *  `temp_state` is 'measured'; never 0 for "no sensor". */
  temp_c?: number | null
  /** The zone's type name (for example "cpu-thermal") the figure came from. */
  temp_sensor?: string
  /** 'waiting' when the zones were listed on this poll and the first reading
   *  follows on the next; 'unavailable' for no sensor, a refused or failed
   *  read, or no usable value. Absent when this poll or controller did not
   *  read temperature. */
  temp_state?: TempState
  /** Why there is no figure, for 'waiting' and 'unavailable'. */
  temp_reason?: string
  /** `null` when the poll could not count associated stations: unknown, never
   *  0. A device with no wireless interfaces answers a known 0. */
  clients: number | null
  /** Stations per radio under the stable UCI radio key, all or nothing: `null`
   *  when the poll could not attribute every station to a radio, `[]` for a
   *  device with no BSS. Absent from controllers older than Phase 27. */
  radio_clients?: RadioClientCount[] | null
}

/** One radio's station count at the last poll. `band` is absent when it could not be established. */
export interface RadioClientCount {
  radio_key: string
  band?: '2g' | '5g' | '6g'
  clients: number
}

export type CPUState = 'measured' | 'settling' | 'unavailable'
export type TempState = 'measured' | 'waiting' | 'unavailable'

/** One device's 24 h series for the Devices table. A device with no suitable
 *  series has `kind: null`, no values and a `reason` to show instead. */
export interface DeviceTrend {
  device_id: number
  /** `iface_rx_bps` (gateway, on its proven WAN interface) or `device_clients`
   *  (access point: its station total, recorded only when every BSS was counted). */
  kind: 'iface_rx_bps' | 'device_clients' | null
  /** The interface a gateway trend is keyed by; `null` for a device-wide series. */
  key: string | null
  unit?: string
  meaning?: string
  /** Present when `kind` is null: why there is nothing to draw. */
  reason?: string
  /** One value per 5-minute bucket from `DeviceTrends.from`; `null` is a gap
   *  (nothing stored): break the line, never interpolate or draw 0. Empty when
   *  `kind` is null. */
  values: Array<number | null>
  /** Unix MILLISECONDS at the end of the newest bucket holding a value. */
  as_of: number | null
  /** An access point's stations per radio over the same buckets, one line per
   *  stable UCI radio key. History is by radio, not band: a radio retuned to
   *  another band keeps one line. Absent without a radio series. */
  radios?: RadioTrend[]
}

/** One radio's mean associated-station count per 5-minute bucket. */
export interface RadioTrend {
  radio_key: string
  values: Array<number | null>
  as_of: number | null
}

export interface DeviceTrends {
  /** Unix milliseconds; `values[i]` starts at `from + i * bucket_ms`. */
  from: number
  to: number
  bucket_ms: number
  resolution: '5m'
  devices: DeviceTrend[]
}

/** One call the last poll could not use, its failure domain, and what that
 *  costs. This carries both standing ACL/driver limits and current exchange
 *  failures; `cause` and `permanent` tell the UI which is which. */
export interface Degradation {
  call: string
  error: string
  /** Failure domain supplied by the collector; never inferred from `error`. */
  cause: 'permission' | 'unsupported' | 'device' | 'transport' | 'protocol' | 'decode' | 'unknown'
  /** Present only when the device returned a ubus status code. */
  status?: { code: number; name: string }
  /** Whether retrying the same exchange can help. `cause` determines whether
   *  a non-retryable result is a device limit or a controller/protocol fault. */
  permanent: boolean
  costs?: string
}

/** One BSS on the air, whether or not this controller put it there. */
export interface Broadcast {
  ssid: string
  iface: string
  bssid?: string
  /** The wifi-iface section that created it, when the device said. */
  section?: string
  /** Who wrote the section — decided from the SECTION, never the SSID.
   *  "ours": in owned_sections, so un-adopt can put it back.
   *  "foreign": a section this controller did not write.
   *  "unknown": the device did not say, or no poll has read the list. Not
   *  foreign — a check that could not run must not return a verdict. */
  origin: 'ours' | 'foreign' | 'unknown'
  /** Present only for foreign sections: what it would take to bring this SSID
   *  under management, and what it would cost. The controller runs none of it. */
  brief?: TakeoverBrief
}

/** What it would take to manage an SSID oonfeeWRT did not create.
 *
 *  There is no passphrase field, and no field saying whether one exists. The
 *  controller does not read key material it did not set. */
export interface TakeoverBrief {
  section: string
  ssid: string
  iface: string
  mode?: string
  /** False for anything that is not a plain access point, including an
   *  interface whose mode was never read. It may be the device's only path to
   *  the network, and no instructions are offered for that. */
  safe_to_disable: boolean
  refusal?: string
  /** The OTHER devices that would start transmitting this SSID if it were
   *  recreated here — oonfeeWRT has no per-device WLANs. */
  would_start_broadcasting?: string[]
  recipe?: string[]
  cost?: string[]
  note?: string
  decided_by?: string
  decided_at?: number
}

export interface DeviceDetail extends Device {
  capabilities: Registry | null
  interfaces: string[]
  /** Current kernel L3 device carrying the proved IPv4 default route. Null is
   * an explicit absence; undefined means an older controller response. */
  wan_interface?: string | null
  radios: string[]
  stations: string[]
  degraded?: Degradation[]
  /** Every SSID the device is actually putting on the air. */
  broadcasting?: Broadcast[]
  /** Distinguishes "the last poll saw no BSS" from "no poll has looked". An
   *  empty list with this false is not a claim that the radios are silent. */
  broadcast_known: boolean
  /** The UCI sections this controller wrote, which un-adopt would revert.
   *  Named rather than counted, because un-adopt is not rollback-armed. */
  owned_sections?: string[]
  /** False means the ownership ledger could not be read. An absent/empty
   *  owned_sections list is safe to interpret as empty only when this is true.
   *  Optional solely for compatibility with older controller responses. */
  owned_sections_known?: boolean
}

export interface Registry {
  Board?: { Model?: string; Target?: string; Release?: string; Kernel?: string }
  Class?: number
  Features?: Record<string, number>
  Quirks?: { Source: string; Field: string; Reason: string }[]
  Radios?: { Device: string; Channel: number; Hardware: string; NoiseStable?: number }[]
  Notes?: string[]
}

export interface Client {
  mac: string
  name: string
  ipv4?: string
  /** Desired-state grouping used by Object Manager. Polling never rewrites it. */
  group?: string
  /** Desired static lease. Empty/absent means dynamic addressing. */
  fixed_ip?: string
  first_seen: number | null
  last_seen: number | null
  blocked: boolean
  /** "wireless" when a managed AP reports it in a baseline hostapd read;
   *  never "wired" by inference. */
  connection: 'wireless' | 'unknown'
  online: boolean
  /** Absent, not zero, when no managed AP reports this client or RSSI. */
  signal?: number
  tx_retry_pct?: number
  device_id?: number
  /** Current evidence contains competing managed devices or BSSes, so AP/RF
   *  fields are withheld rather than selected by response order. */
  association_ambiguous?: boolean
  /** The radio band of the client's one current association: the reporting
   *  BSS's interface joined to its radio in the inventory. Absent when the
   *  association is ambiguous, when only a rollup says the client is wireless,
   *  or when the join could not establish a band. Never guessed. */
  band?: '2g' | '5g' | '6g'
  /** Why an online client has no band, from the controller's evidence: no
   *  current association, more than one, one that could not be tied to a
   *  radio band, or a band whose radio details have expired. Absent when
   *  `band` is present or the client is offline. */
  band_unknown?: 'no_live_association' | 'incomplete_read' | 'ambiguous' | 'unjoined' | 'expired'
  /** Which side of the router: a client of this network, a neighbour on its
   *  uplink, or not established. "unknown" is a real answer — a host with no
   *  observed address has not been shown to be either. */
  scope: 'local' | 'upstream' | 'unknown'
  /** A guess at what kind of device this is, with its evidence; never identity.
   *  Absent from controllers older than Phase 11. */
  inferred_type?: InferredType
}

export type ClientKind = 'phone' | 'tablet' | 'computer' | 'tv' | 'speaker' | 'printer' | 'camera' | 'console' | 'smart_home'

/** The controller's guess at a client's type (internal/clienttype). Every
 *  guess names its evidence: a hostname rule, or the vendor its MAC prefix is
 *  registered to. "unknown" is an answer with a reason, not a missing guess. */
export interface InferredType {
  kind: ClientKind | 'unknown'
  evidence: 'hostname_rule' | 'oui_vendor' | 'none'
  /** The hostname rule that matched, in words: `name contains "iphone"`. */
  rule?: string
  /** Why the reported name was not used although rules matched it: `name has the accessory word "charger"`. */
  name_ignored?: string
  /** The vendor match: prefix "AA:BB:CC", the IEEE organisation, and why it suggests the kind. */
  oui?: string
  vendor?: string
  vendor_note?: string
  unknown_reason?: 'locally_administered' | 'no_match' | 'unreadable_mac' | 'conflict'
  /** Set only for a conflict: what each source suggested. */
  rule_kind?: ClientKind
  vendor_kind?: ClientKind
}

export interface Point {
  ts: number
  avg: number
  min: number
  max: number
  cnt: number
}

export interface Series {
  device_id: number
  kind: string
  key: string
  resolution: '5m' | '1h'
  points: Point[]
}

/** One stored series over a report period (GET /reports/routers). Average and peak are null, never 0, when no
 *  interval was observed; observed and expected count intervals of `interval_seconds`, the report's resolution. */
export interface ReportFigure {
  average: number | null
  peak: number | null
  observed: number
  expected: number
  samples: number
  interval_seconds: number
}

/** The router's availability: the mean, five-minute window by window, of the share of that window's polls the router
 *  answered, over the windows the controller polled it in. A window with no poll is not expected-and-missed downtime: it
 *  lowers `observed` and leaves `value` alone. Observed and expected count five-minute windows at either resolution. */
export interface ReportAvailability {
  /** 0..1, each observed window weighted once; null when none was observed. */
  value: number | null
  observed: number
  expected: number
  interval_seconds: number
  /** The raw tally beside it. */
  polls: number
  answered: number
  /** Observed windows in which no poll was answered; null at the hourly resolution. */
  silent: number | null
}

export interface RouterReportRow {
  device_id: number
  name: string
  adopted_at: number
  paused_at: number | null
  availability: ReportAvailability
  /** The controller-to-router poll round trip, in milliseconds. Never called latency. */
  poll_round_trip_ms: ReportFigure
  memory_pct: ReportFigure
  /** Absent from controllers older than Phase 26. */
  cpu_pct?: ReportFigure
  /** One entry per interface with retained history, never summed (a bridge and its members carry the same bytes). */
  interfaces: Array<{ key: string; rx_bps: ReportFigure; tx_bps: ReportFigure }>
}

export interface RouterReport {
  from: number
  to: number
  resolution: '5m' | '1h'
  bucket_seconds: number
  /** Start of the earliest poll record still stored, the day recording began on a controller that has kept its
   *  routers: availability and round trip begin here. Null when none is stored. */
  history_start: number | null
  routers: RouterReportRow[]
}

/** A client's presence over a report period (GET /reports/clients), in milliseconds of router-log time. Present is
 *  associated to any access point, a roam included; absent is time after a disconnect while some access point's log was
 *  read without a break; every other moment is a gap, counted in neither. `value` is present / observed, null when
 *  nothing was observed. */
export interface ClientAvailability {
  value: number | null
  present_ms: number
  absent_ms: number
  observed_ms: number
  expected_ms: number
}

export interface ClientReportRow {
  mac: string
  name: string
  /** "unknown" for a client with no retained Wi-Fi association line (wired, or behind a router whose log is not read):
   *  never read as absent. */
  state: 'measured' | 'unknown'
  reason?: string
  availability: ClientAvailability
  roams: number
  fast_roams: number
  disconnects: number
}

export interface ClientReport {
  from: number
  to: number
  /** Start of the earliest retained router-log coverage, null when none is stored; time before it is not expected. */
  history_start_ms: number | null
  /** The newest router time retention has deleted an association row from, null when it has deleted none. */
  pruned_through_ms: number | null
  /** Retention reaches into the period: time up to `pruned_through_ms` is a gap. */
  truncated: boolean
  /** More clients than one report holds; those with association history come first. */
  clients_truncated: boolean
  clients: ClientReportRow[]
}

export interface RoamRow {
  at_ms: number
  client_mac: string
  client_name: string
  from_device_id: number
  from_name: string
  from_iface: string
  to_device_id: number
  to_name: string
  to_iface: string
  fast_transition: boolean
}

export interface RoamPair {
  from_device_id: number
  from_name: string
  to_device_id: number
  to_name: string
  roams: number
  fast: number
}

/** GET /reports/roams: `roams` holds the newest `limit` of `total`; `pairs` counts every one of them. */
export interface RoamReport {
  from: number
  to: number
  history_start_ms: number | null
  pruned_through_ms: number | null
  truncated: boolean
  total: number
  limit: number
  roams: RoamRow[]
  pairs: RoamPair[]
}

export interface EventRow {
  /** Stable database identity used by keyset paging and detail lookup. */
  ID: number
  TS: number
  DeviceID: number | null
  Category: string
  Severity: string
  Event: string
  Detail: unknown
  Source: string
  SourceID: string
  SourceBoot: string
  IngestedAt: number
  ClientMAC: string
  Action: string
  Direction: string
  InIface: string
  OutIface: string
  SrcIP: string
  DstIP: string
  SrcPort: number | null
  DstPort: number | null
  ZoneIn: string
  ZoneOut: string
  PolicyID: number | null
}

export interface EventCursor {
  /** Event time remains Unix seconds; id breaks timestamp ties. */
  ts: number
  id: number
}

export interface EventConditionStatus {
  event_id: number
  device_id: number
  state: 'recent' | 'historical' | 'unknown'
  occurrences: number
  last_observed_at: number
}

export interface RouterClockStatus {
  device_id: number
  observed_at: number
  offset_seconds: number
}

/** One filter option and how many rows would match it. */
export interface Facet {
  value: string
  count: number
}

/** A page of the event log, plus counts taken over the whole table.
 *
 *  `facets` is the reason this is not just an array: UI-SPEC §5 requires filter
 *  counts from an aggregate query, and counting the returned page would report
 *  "3 errors" from a page of 100 while the table holds three hundred. */
export interface EventPage {
  events: EventRow[] | null
  total: number
  limit: number
  /** Present only on the legacy offset endpoint. */
  offset?: number
  scope?: 'general' | 'audit'
  next_before?: EventCursor | null
  facets: { category: Facet[]; severity: Facet[] }
  /** Live condition state is independent of the current event page and filters. */
  conditions?: EventConditionStatus[]
  /** Fresh live UTC measurements; absent on controllers/devices without the read grant. */
  router_clocks?: RouterClockStatus[]
  generated_at?: number
  coverage: {
    complete: boolean
    expected_devices: number
    observed_devices: number
    gaps: string[]
  }
}

export interface TopologyNode {
  id: string
  kind: 'device' | 'client' | 'synthetic'
  name: string
  device_id?: number
  mac?: string
  online?: boolean
  synthetic: boolean
}

export interface TopologyEvidence {
  kind: string
  source: string
  device_id?: number
  /** Sanitized fields selected by the server, never a raw router payload. */
  detail: Record<string, unknown>
}

export interface TopologyEdge {
  id: string | number
  child_id: string
  parent_id: string
  parent_device_id?: number
  parent_port?: string
  medium: 'wired' | 'wireless' | 'mesh' | 'uplink' | 'unknown'
  /** 'pinned' is an operator's statement (evidence kind 'manual'), never an observation. */
  confidence: 'measured' | 'inferred' | 'ambiguous' | 'pinned'
  valid_from: number
  valid_to?: number
  /** Absent on a pinned link: a pin is stated, never seen. */
  last_seen?: number
  evidence: TopologyEvidence[]
  ambiguities: string[]
  /** Current map only: the ports view's reading of parent_port, when the parent's switch ports are read and
   *  parent_port is one of them. */
  parent_port_speed?: PortSpeed
}

export interface PortSpeed {
  mbps: number | null
  duplex: 'full' | 'half' | null
  reason?: string
  fresh_for_seconds?: number
}

export interface TopologySnapshot {
  /** Unix milliseconds represented by this graph. */
  at: number
  complete: boolean
  /** Older intervals were omitted by retention or the bounded API response. */
  truncated: boolean
  nodes: TopologyNode[]
  edges: TopologyEdge[]
  /** Latest closed placement for currently unplaced devices; never current evidence. */
  last_known_edges?: TopologyEdge[]
  /** Sorted sources the controller could not observe. */
  gaps: string[]
  /** Operator pins, on the current map only. Each pinned child is drawn by its pin's edge alone. */
  pins?: TopologyPin[]
  /** Current map only: one per WireGuard peer of a router whose read is current. Never part of the tree, never
   *  placement evidence: a peer relationship is configuration and runtime state, not a measured connection. */
  tunnels?: TopologyTunnel[]
  /** Current map only: each adopted router's WireGuard state, so a router whose tunnels cannot be drawn says why. */
  wireguard?: TopologyWireGuardState[]
}

/** A WireGuard peer of one router (Phase 34). child_id is a device or client node when the far end was resolved by
 *  evidence, else `tunnel:…`, a leaf no other part of the map names. */
export interface TopologyTunnel {
  id: string
  child_id: string
  child_name: string
  parent_id: string
  parent_device_id?: number
  /** The router's WireGuard interface. */
  parent_port: string
  medium: 'tunnel'
  /** 'inferred' for a resolved far end, 'ambiguous' for an unresolved leaf; never 'measured'. */
  confidence: 'inferred' | 'ambiguous'
  resolved: boolean
  /** Why an unresolved far end is unresolved. */
  reason?: string
  /** Unix milliseconds of the WireGuard read. */
  last_seen: number
  evidence: TopologyEvidence[]
  ambiguities: string[]
}

export interface TopologyWireGuardState {
  device_id: number
  /** As the device's WireGuard tab: peers | no_peers | absent | unavailable | not_read. */
  state: string
  reason?: string
  /** Why the endpoints and allowed IPs are missing from an otherwise current read; its peers are then not drawn. */
  routes_reason?: string
  /** Why the interfaces' own public keys are missing from an otherwise current read; no other router's peer can then
   *  be named as this router. */
  keys_reason?: string
  read_at?: number
}

/** 'agrees': the routers currently report the same parent (and port where both name one). 'contradicted': at least
 *  one current observation names another parent or port, or would put the child above its pinned parent.
 *  'unobserved': no router currently reports where the child is. */
export type TopologyPinState = 'agrees' | 'contradicted' | 'unobserved'

export interface TopologyPin {
  id: number
  child_id: string
  parent_id: string
  parent_port?: string
  created_at: number
  created_by: string
  state: TopologyPinState
  /** The pin names a port; the routers report the pinned parent but no port. */
  port_unverified: boolean
  /** The drawn link: confidence 'pinned', a negative id. */
  edge_id: number
  /** The child's current observed links the pin set aside, unchanged, split by whether they match it. */
  agreeing: TopologyEdge[]
  contradicting: TopologyEdge[]
  /** Placements whose sources stopped answering: last reported, not current. */
  stale: TopologyEdge[]
  /** Observed links set aside because, with the pin, they would put the child beneath itself. */
  loop: TopologyEdge[]
}

/** A pin as the write routes return it. */
export type TopologyPinRecord = Pick<TopologyPin, 'id' | 'child_id' | 'parent_id' | 'parent_port' | 'created_at' | 'created_by'>

export type TopologyLayoutMode = 'current' | 'history'

/** The one shared arrangement of a mode for this site. Revision 0: never saved. */
export interface TopologyLayout {
  mode: TopologyLayoutMode
  revision: number
  positions: Record<string, { x: number; y: number }>
  updated_at: number
  updated_by: string
}

/** The 409 body of a layout save made over a revision someone else replaced. */
export interface TopologyLayoutConflict {
  code: 'layout_changed'
  error: string
  layout: TopologyLayout
}

/** One slot of the site's rack, as an operator entered it (Phase 39). `position_u` is the lowest U it takes (U1 is
 *  the bottom of the rack). `label` is the device's name when the rack was last saved while it was adopted. */
export interface RackSlot {
  node_id: string
  label: string
  position_u: number
  height_u: number
}

/** The rack an operator entered: nothing in it was read from a router. */
export interface Rack {
  name: string
  height_u: number
  slots: RackSlot[]
}

/** The site's one rack record. `rack` is null when none is entered; revision 0: never saved. */
export interface RackLayout {
  revision: number
  rack: Rack | null
  updated_at: number
  updated_by: string
}

/** A slot as the editor sends it: the label is never sent, the controller takes it from the device. */
export type RackSlotInput = Omit<RackSlot, 'label'>

/** The 409 body of a rack save or removal made over a revision someone else replaced. */
export interface RackLayoutConflict {
  code: 'rack_changed'
  error: string
  layout: RackLayout
}

/** A port's VLAN membership as netifd is configured to apply it (network.device status), not an observed reading of
 *  the switch. `unfiltered`: the bridge filters no VLAN, so all its ports carry the same traffic. */
export interface PortVLANs {
  known: boolean
  reason?: string
  bridge?: string
  unfiltered: boolean
  members: Array<{ id: number; tagged: boolean }>
  /** The untagged VLAN (0: none). */
  pvid: number
}

/** A suggested move of a faulty measured cable to another port of the same parent, with exactly the same configured
 *  VLANs (Phase 41). Advice to try, never an observation: an empty-looking socket can hold a cable to a switched-off
 *  device. */
export interface CablingMove {
  id: string
  edge_id: number
  child_id: string
  parent_id: string
  parent_device_id: number
  from_port: string
  to_port: string
  reasons: string[]
  /** The configured membership both ports share. */
  vlans: PortVLANs
  /** The parent's newest port read, Unix seconds. */
  port_read_at: number | null
  /** The read behind the destination port's link state, Unix seconds (0: not known). */
  to_port_read_at: number
}

/** A measured cable in the rack with a port fault and no move, with why: its port's configured VLANs are not known,
 *  whether the other ports are in use cannot be told, no free-looking port has the same VLANs, the only free-looking
 *  ports would need a setting, or none looks free. `detail` says what could not be read. */
export interface CablingLeftOut {
  edge_id: number
  child_id: string
  parent_id: string
  port: string
  reasons: string[]
  why: 'vlans_unknown' | 'usage_unknown' | 'vlans_differ' | 'needs_setting' | 'no_free_port'
  detail?: string
}

/** A link between two racked devices that is not judged. */
export interface CablingNotConsidered {
  edge_id: number
  child_id: string
  parent_id: string
  port?: string
  confidence: string
  why: 'inferred' | 'ambiguous' | 'pinned' | 'not_wired' | 'no_port' | 'shared_port' | 'not_recent' | 'lldp_unconfirmed' | 'ports_unread'
}

/** The cable check (Phase 40, off by default; moves since Phase 41), worked out by the controller only when the rack
 *  is read with proposals, from measured links between racked devices and the held port reads. */
export interface CablingProposals {
  /** Unix milliseconds. */
  at: number
  /** When the oldest reading behind it stops being current, Unix milliseconds; equal to `at` when no cable was checked. */
  valid_until: number
  moves: CablingMove[]
  left_out: CablingLeftOut[]
  not_considered: CablingNotConsidered[]
  /** Measured cables in the rack whose parent port was read and judged. */
  checked: number
  /** The link ids of those cables, faulty or not. */
  checked_edges: number[]
  /** Judged cables whose reading lacked some checks ("duplex", "speed", "expected speed", "port rules"). */
  incomplete: Array<{ edge_id: number; child_id: string; parent_id: string; port: string; missing: string[] }>
}

export type RackLayoutWithProposals = RackLayout & { proposals: CablingProposals }

export type ChannelPlanState = 'in-use' | 'enabled' | 'restricted' | 'unknown'

export interface RadioChannel {
  band?: string
  channel: number
  mhz: number
  state: ChannelPlanState
  availability: Exclude<ChannelPlanState, 'in-use'>
  in_use: boolean
  /** null means iwinfo did not report it. */
  restricted: boolean | null
  /** Always null until a regulatory source proves DFS independently. */
  dfs: boolean | null
  /** Always null until a persisted exclusion model exists. */
  excluded: boolean | null
  flags: string[]
}

export interface RadioScanBSS {
  scan_id: number
  bssid: string
  ssid: string
  mhz: number
  channel: number
  signal?: number
  width?: number
  /** For a 40 MHz network: true when its second 20 MHz is above the primary, false when below. Absent when the scan did
   *  not record it (every scan stored before the side was kept). */
  secondary_above?: boolean
  /** The span the scan-v2 score gives this network (internal/radio/score.go OccupiedSpan); a chart draws exactly what was scored. */
  span_from_mhz: number
  span_to_mhz: number
  /** The width drawn and scored: the reported one, or 40 MHz when the scan does not report it. */
  span_width_mhz: number
  span_width_known: boolean
  /** The scan does not establish where the span lies: an unknown width (40 MHz assumed), a 2.4 GHz 40 MHz network
   *  whose secondary side was not recorded, a 6 GHz 320 MHz network in both channelisations, or a width no standard block
   *  allows on that primary. The span is then centred on the primary. */
  span_placement_estimated?: boolean
}

/** One channel of the radio's list against the latest completed scan. */
export interface RadioChannelRollup {
  band?: string
  channel: number
  mhz: number
  availability: 'enabled' | 'restricted' | 'unknown'
  /** Networks whose primary channel is this one. */
  networks: number
  /** Networks whose span covers any of this channel's 20 MHz, those on it included. */
  overlapping: number
  strongest_dbm?: number
  unknown_signal: number
  widths: { mhz: number; networks: number }[]
  unknown_width: number
  /** Scan congestion, 0–100, higher is busier. Only for an enabled channel; null otherwise. Not airtime, not a percentage. */
  congestion: number | null
}

/** The per-channel roll-up of one stored scan: a snapshot dated `observed_at`, whatever its age. */
export interface RadioChannelAnalysis {
  basis: string
  channels: RadioChannelRollup[]
  /** Networks whose primary channel is not in the radio's channel list. */
  unlisted: number
  scan_id: number
  observed_at: number
}

export interface RadioScan {
  id: number
  radio: { device_id: number; radio_key: string }
  started_at: number
  finished_at?: number
  status: 'pending' | 'running' | 'completed' | 'failed'
  detail: Record<string, unknown>
}

export interface RadioSuggestion {
  channel: number
  mhz: number
  score: number
  basis: string
  scan_id: number
  observed_at: number
}

export interface RadioView {
  radio_key: string
  up?: boolean
  disabled?: boolean
  pending?: boolean
  band?: string
  configured_channel?: string
  htmode?: string
  current_mhz?: number
  current_channel?: number
  current_ambiguous?: boolean
  inventory_observed_at?: number
  channels_observed_at?: number
  stale: boolean
  interfaces: { name: string; mode?: string }[]
  channels: RadioChannel[]
  channels_known: boolean
  scan_capability: 'present' | 'absent' | 'not-observable' | 'unknown'
  latest_scan?: RadioScan
  latest_observations: RadioScanBSS[]
  /** Present when the latest scan completed. */
  analysis?: RadioChannelAnalysis
  suggested?: RadioSuggestion
}

export interface RadioCollectionStatus {
  observed_at?: number
  last_poll_at?: number
  last_poll_ok: boolean
  consecutive_failures: number
  last_source_attempt_at?: number
  last_source_attempt_ok?: boolean
  stale: boolean
}

export interface RadiosResponse {
  generated_at: number
  devices: { device_id: number; name: string; status?: RadioCollectionStatus; radios: RadioView[] }[]
  gaps: string[]
}

export interface ObservabilityGap {
  from: number
  to: number
}

export interface MetricAvailability {
  state: 'available' | 'partial' | 'unavailable'
  /** `rollup_5m`, `rollup_1h`, or the fixed formula derived from one. */
  source: string
  observed_points: number
  expected_points: number
  gaps: ObservabilityGap[]
  reason?: string
}

export interface ClientObservabilityMetric {
  id: string
  scope: 'client' | 'ap' | 'site'
  kind: string
  label: string
  unit: string
  device_id?: number
  device_name?: string
  key?: string
  /** Index-aligned with ClientObservability.timestamps. Null is unavailable. */
  values: (number | null)[]
  /** Stored rollup envelope and source-sample count, aligned with values.
   *  Optional only so the UI remains honest during a rolling controller/UI upgrade. */
  mins?: (number | null)[]
  maxs?: (number | null)[]
  counts?: (number | null)[]
  availability: MetricAvailability
}

export interface ClientObservabilityEvent {
  id: number
  /** Unix milliseconds; data_contract names its source resolution. */
  ts: number
  device_id?: number
  category: string
  severity: string
  event: string
  detail: Record<string, unknown>
  source: string
  source_id?: string
  source_boot?: string
  ingested_at: number
  client_mac: string
  action?: string
  direction?: string
  in_iface?: string
  out_iface?: string
  src_ip?: string
  dst_ip?: string
  src_port?: number
  dst_port?: number
  zone_in?: string
  zone_out?: string
  policy_id?: number
}

export interface ClientObservabilityPath {
  node_ids: string[]
  labels: string[]
  mediums: string[]
  confidence: string
}

export interface ClientObservabilityPathInterval {
  from: number
  to: number
  complete: boolean
  paths: ClientObservabilityPath[]
  gaps: string[]
}

export interface ClientObservability {
  client_mac: string
  from: number
  to: number
  resolution: '5m' | '1h'
  bucket_ms: number
  timestamps: number[]
  /** AP provenance at each timestamp, aligned with timestamps. */
  ap_device_at: (number | null)[]
  metrics: ClientObservabilityMetric[]
  events: ClientObservabilityEvent[]
  paths: ClientObservabilityPathInterval[]
  gaps: string[]
  experience_formula: {
    name: 'wifi-v1'
    weights: { rssi: number; retry_delta: number; tx_fail_delta: number }
    missing_policy: string
  }
  data_contract: {
    metric_source: string
    raw_samples_persisted: false
    event_time_resolution_ms: number
    events_truncated: boolean
    topology_source: string
  }
}

/** What a capability change licenses a reader to conclude.
 *
 *  The two "observable" values are the load-bearing ones: they mean the
 *  controller's view changed, NOT the device. Rendering them the same as
 *  gained/lost would report a narrowed ACL as missing hardware. */
export type CapEffect =
  | 'gained'
  | 'lost'
  | 'now-observable'
  | 'no-longer-observable'
  | 'first-observation'
  | 'changed'

export interface CapChange {
  kind: string
  name: string
  from: string
  to: string
  effect: CapEffect
  detail: string
}

export interface ReprobeResult {
  device_id: number
  name: string
  summary: string
  unchanged: boolean
  changes: CapChange[] | null
  /** How many changes alter what may be rendered or sent. Visibility changes
   *  are excluded — the device is the same device. */
  actionable: number
  capabilities: Registry | null
  /** Where this device's role and its hardware disagree, as the probe just
   *  found it. A device that loses a radio has not only lost a radio, it has
   *  stopped matching the role it was adopted under. */
  role_fit?: string[]
  note: string
}

export interface RefreshACLResult {
  device_id: number
  name: string
  acl_updated: boolean
  controller_verified: boolean
  features: string[]
  unobservable?: string[]
}

export interface LLDPCapabilityResult {
  device_id: number
  name: string
  state: 'not_installed' | 'install_planned' | 'installing' | 'installed' | 'configure_planned' | 'remove_planned' | 'removing' | 'error'
  package_manager?: 'apk' | 'opkg'
  requested_packages: string[]
  // Older controllers may return null or omit this field; current responses always use an array.
  added_packages?: string[] | null
  plan?: string
  plan_hash?: string
  diagnostics?: string
  configuration_state?: 'package_default' | 'planned' | 'configured' | 'incomplete'
  configured_interfaces?: string[]
  service_enabled?: boolean
  service_running?: boolean
  detail?: string
}

/** One page of the client grid. Same shape as EventPage and for the same
 *  reason: filters, paging and facet counts are all server-side, so the rail
 *  counts the whole filtered table rather than the rows that arrived. */
export interface ClientPage {
  clients: Client[] | null
  total: number
  limit: number
  offset: number
  /** `band` is absent from controllers older than Phase 27, `type` from those older than Phase 11. */
  facets: { presence: Facet[]; connection: Facet[]; band?: Facet[]; scope: Facet[]; type?: Facet[] }
  note: string
  scope_note: string
}

export interface Dashboard {
  devices: {
    total: number
    online: number
    offline: number
    pending: number
    paused: number
    unknown: number
  }
  /** Online, local Client Devices rows whose current hostapd state or recent
   *  station telemetry identifies them as wireless. This is the same count as
   *  Client Devices with Network=this network, Presence=online and
   *  Connection=wireless. It is safe to present as the full total only when
   *  wireless_clients_complete is true. */
  wireless_clients: number
  /** False when at least one adopted device could not report its current
   *  station set. In that state wireless_clients is still the exact number of
   *  matching rows identified by available evidence, but not a fleet total. */
  wireless_clients_complete: boolean
  wireless_clients_unknown_on?: string[]
  /** Hosts on THIS network — a different question from wireless_clients, and
   *  scoped to `local`: a gateway's neighbour tables also cover its uplink.
   *  upstream_devices and unscoped_devices are the excluded remainder, so the
   *  headline can say what it left out. */
  known_devices: number
  active_devices: number
  upstream_devices: number
  unscoped_devices: number
  /** False when the controller could not read the four counts above; they are then zeros standing in for unknown,
   *  not a count of nothing. */
  scoped_counts_known: boolean
  /** Current default-route truth for each adopted gateway. `missing` is used
   * only after a fresh successful interface observation on an online device. */
  gateway_uplinks: Array<{
    device_id: number
    name: string
    state: 'up' | 'missing' | 'unknown'
    /** Present on controllers that distinguish managed and observation-only routers. */
    management_mode?: ManagementMode
    /** Non-empty when this row's stored management boundary is invalid. */
    management_mode_error?: string
    /** Non-empty when the stored device-function set is invalid. */
    function_error?: string
  }>
  focused_devices: number
  quiesced_devices: number
  /** Legacy general activity retained for older Dashboard consumers. */
  recent_events: EventRow[] | null
  /** Newest retained general warning/error rows. Empty means confirmed none;
   * null or absent means unavailable or an older controller. */
  recent_alert_events?: EventRow[] | null
  series_count: number
  /** Server-selected WAN evidence. Interface throughput is only present when
   * the observed default-route interface exactly matches a stored series key. */
  wan: DashboardWAN
  /** Every adopted device with the access-point function, in device-list
   * order, with its latest client count and airtime from stored series. */
  access_points: DashboardAccessPoint[]
}

export interface DashboardAccessPoint {
  device_id: number
  /** The same name as the device list. */
  name: string
  /** Device status as in the device list. */
  status: string
  /** kind 'device_clients', unit 'stations': the total, recorded only when every BSS was counted. */
  clients: DashboardMetric
  /** kind 'ap_airtime_pct', unit '%': the busiest radio. */
  airtime_pct: DashboardMetric
  /** The same reading as GET /wifi-quality; absent on a controller from before it. */
  wifi_quality?: WiFiQuality
}

/** A radio's part in its access point's reading. Only 'measured' carries a score; 'no_clients' and 'off' are
 *  known states left out of the access point's reading; 'unavailable' is a missing input and makes it null. */
export type WiFiRadioState = 'measured' | 'no_clients' | 'off' | 'unavailable'
export type WiFiQualityInput = 'client_experience' | 'utilization' | 'retry'

export interface WiFiQualityRadio {
  /** The stable UCI radio key. */
  radio_key: string
  band?: string
  state: WiFiRadioState
  /** ap-wifi-v1, 0–100; null unless every input is present. */
  score: number | null
  missing: WiFiQualityInput[]
  reason?: string
  /** Mean wifi-v1 score of the clients placed on this radio in the bucket. */
  client_experience: number | null
  utilization_pct: number | null
  retry_pct: number | null
  /** Distinct clients with a wifi-v1 reading placed on this radio in the bucket. */
  clients_covered: number
  /** Distinct clients the stored associations place on this radio in the bucket; null when they cannot be placed. */
  clients_associated: number | null
}

export interface WiFiQuality {
  device_id: number
  name: string
  status: string
  /** The lowest measured radio; null when any radio is missing an input, none has clients, or the inventory is unknown. */
  score: number | null
  freshness: DashboardMetricStatus
  /** Start of the 5-minute bucket the reading was looked for in, Unix ms; null when no bucket in 6 hours qualifies. */
  bucket_start: number | null
  /** End of that bucket, Unix ms. Freshness describes the bucket, not the score: a null score keeps its bucket. */
  as_of: number | null
  /** Why the score is null. */
  reason?: string
  clients_covered: number
  /** Distinct clients the stored associations show on the access point in the bucket; null when not read in full. */
  clients_associated: number | null
  /** Clients with a reading that could not be placed on one radio. */
  clients_unattributed: number
  radios: WiFiQualityRadio[]
}

/** The owner's sticky-client threshold (Phase 31). `rssi_dbm` null: detection off. */
export interface StickySetting {
  rssi_dbm: number | null
  dwell_min: number
  revision: number
  changed_at: number | null
  changed_by: string
}

export type StickyState =
  | 'sticky' | 'weak_no_alternative' | 'weak_short' | 'not_weak' | 'no_recent_reading'
  | 'off' | 'not_associated' | 'ambiguous' | 'incomplete_read' | 'no_neighbour_list' | 'bss_not_listed'

export interface StickyCandidate {
  bssid: string
  ssid: string
  device_id: number | null
  device_name: string
  iface: string
  /** False: in the list, but not verified as another access point of the client's network that broadcasts now. */
  counted: boolean
  not_counted_why?: string
  /** The newest stored reading from an earlier stay on that access point. */
  reading_dbm: number | null
  /** Bucket start, Unix ms. */
  reading_at: number | null
  reading_why?: string
  ruled_out: boolean
}

/** One client's inferred verdict. `inferred` is always true. Times are Unix ms except `neighbour_run_at` (s). */
export interface StickyView {
  state: StickyState
  inferred: boolean
  reason: string
  inputs: {
    device_id: number | null
    device_name: string
    iface: string
    bssid: string
    ssid: string
    threshold_dbm: number | null
    min_dwell_s: number
    latest_dbm: number | null
    latest_at: number | null
    weak_since: number | null
    dwell_s: number
    /** The run reaches back to the start of what was read, so it is at least `dwell_s`. */
    dwell_capped: boolean
    /** Bucket start (Unix ms) of the newest stored reading on any other access point; the run starts after it. */
    elsewhere_at: number | null
    neighbour_run_at: number | null
    candidates: StickyCandidate[]
  }
}

/** What one access point reported about one client. Only APs that reported it have a cell: a missing cell is unknown. */
export interface SignalCell {
  device_id: number
  /** Listed as associated at the AP's last poll (hostapd). `live_partial`: that poll did not read the AP whole. */
  live: boolean
  live_dbm: number | null
  live_partial: boolean
  /** Newest stored five-minute average (iwinfo, focused polls only). */
  last_dbm: number | null
  /** Bucket start, Unix ms. */
  last_at: number | null
  buckets: number
}

export interface SignalMatrix {
  from: number
  to: number
  bucket_s: number
  setting: StickySetting
  access_points: { device_id: number; name: string; live_read: boolean }[]
  clients: { mac: string; cells: SignalCell[]; sticky: StickyView }[]
  sources: { name: string; used: boolean; covers: string }[]
}

export interface WiFiQualityResponse {
  generated_at: number
  resolution: string
  bucket_ms: number
  from: number
  to: number
  formula: { name: string; client_formula: string; weights: Record<string, number>; missing_policy: string; aggregate: string; coverage: string }
  access_points: WiFiQuality[]
}

export type DashboardWANFreshness = 'fresh' | 'last_observed' | 'unavailable'
export type DashboardMetricStatus = 'fresh' | 'last_observed' | 'unavailable'

export interface DashboardMetricPoint {
  ts: number
  value: number | null
}

export interface DashboardMetric {
  kind: string
  unit: string
  meaning: string
  status: DashboardMetricStatus
  value: number | null
  as_of: number | null
  points: DashboardMetricPoint[]
}

export interface DashboardWAN {
  target: string
  probe: 'icmp'
  freshness: DashboardWANFreshness
  as_of: number | null
  gateway: {
    device_id: number
    name: string
    route_interface: string
    series_key: string | null
  } | null
  resolution: '5m'
  bucket_ms: number
  from: number
  to: number
  metrics: {
    download_bps: DashboardMetric
    upload_bps: DashboardMetric
    latency_ms: DashboardMetric
    loss_pct: DashboardMetric
    reachable: DashboardMetric
  }
}

export type SpeedTestState = 'queued' | 'running' | 'cancelling' | 'completed' | 'failed'

export interface SpeedTestJob {
  id: string
  plan_id: string
  state: SpeedTestState
  phase: string
  progress_percent: number
  provider: string
  method: string
  provenance: string
  endpoint: string
  estimated_bytes: number
  created_at: number
  started_at?: number | null
  finished_at?: number | null
  /** The finish as the controller clock read it; finished_at is lifted to created_at after a clock step back. */
  measured_finished_at?: number | null
  download_mbps?: number | null
  upload_mbps?: number | null
  idle_latency_ms?: number | null
  idle_jitter_ms?: number | null
  loaded_latency_ms?: number | null
  loaded_jitter_ms?: number | null
  bytes_downloaded: number
  bytes_uploaded: number
  error?: string | null
  /** The contracted plan in force when this test was created; null where no rate was set. */
  contracted_download_mbps?: number | null
  contracted_upload_mbps?: number | null
  /** The plan's updated_at when this test was created, 0 where no rate was set. A different updated_at on the plan
   *  in force means the plan changed since, even back to the same rates; the below-plan alert then waits for a new test. */
  contracted_plan_revision?: number
}

/** The owner's internet plan in Mbit/s. Controller data only; never sent to a router. */
export interface ContractedPlan {
  download_mbps: number | null
  upload_mbps: number | null
  /** Unix milliseconds; 0 when the plan was never set. */
  updated_at: number
  updated_by: string
}

/** cloudflare: the default, at fixed endpoints. librespeed: a LibreSpeed server the Owner runs (Phase 23). */
export type SpeedTestProviderID = 'cloudflare' | 'librespeed'

/** The Owner's speed-test provider. No saved choice is Cloudflare with revision 0. */
export interface SpeedTestProviderSetting {
  provider: SpeedTestProviderID
  /** The Owner's LibreSpeed server, normalised with a trailing slash; empty for Cloudflare. */
  server_url: string
  revision: number
  /** Unix seconds; null until an Owner first chooses. */
  changed_at: number | null
  changed_by: string
  /** Set when the saved choice cannot be used; no test can start until an Owner chooses again. */
  error?: string
}

export interface SpeedTestCollection {
  jobs: SpeedTestJob[]
  active: SpeedTestJob | null
  test: {
    plan_id: string
    provider: string
    method: string
    provenance: string
    endpoint: string
    download_endpoint: string
    upload_endpoint: string
    estimated_bytes: number
    max_duration_seconds: number
  }
  limits: {
    max_history: number
  }
  disclosure: {
    vantage_point: string
    router_management_calls: boolean
    router_changes: boolean
    saturation_warning: string
    privacy: string
    /** What to know about the chosen provider before a run; empty for Cloudflare. */
    provider_note?: string
  }
  /** The Owner's provider setting, which `test` describes. */
  provider?: SpeedTestProviderSetting
  /** The plan in force now. Each job carries the plan it ran under. */
  contracted_plan: ContractedPlan
  /** What the below-plan alert decides now, by the controller's clock and rules: whether the latest completed test is usable, and why not. */
  below_plan_evidence: BelowPlanEvidence
}

export interface BelowPlanEvidence {
  usable: boolean
  /** The completed test the decision is about, usable or not; null when there is none. */
  job_id: string | null
  /** Why no test is usable; empty when one is. */
  reason: string
}

/** What a device is for. A closed vocabulary — the API refuses anything else
 *  rather than storing it, because the role decides what gets sent to the
 *  device and a typo used to mean "silently an access point". */
export type DeviceFunction = 'gateway' | 'ap' | 'switch'
export type DeviceRole = DeviceFunction
export type ManagementMode = 'managed' | 'monitor_only'

export interface AdoptResult {
  device_id: number
  mac: string
  name: string
  model: string
  class: string
  firmware: string
  /** The functions accepted at adoption. Absent on a legacy server. */
  functions?: DeviceFunction[]
  /** Absent on a legacy server, where every adopted device was managed. */
  management_mode?: ManagementMode
  cert_fp?: string
  features?: string[]
  /** Checks that were REFUSED, not features the hardware lacks. */
  unobservable?: string[]
  quirks?: string[]
  notes?: string[]
  /** Facts about the DEVICE worth knowing — not controller problems. */
  warnings?: string[]
}

/** Credentialed, read-only adoption preflight. It creates no controller
 *  account and writes no configuration to the device. */
export interface InspectResult {
  mac: string
  model: string
  class: string
  firmware: string
  radio_count: number | null
  /** Board-declared LAN device. A no-switch router may expose only this. */
  lan_device?: string
  /** Independently addressable switch members, not a direct LAN device. */
  lan_ports: string[]
  wan_port?: string
  /** What inspection can safely claim about the switch. DSA support remains
   *  conditional on an already VLAN-aware bridge; observe-only is telemetry. */
  switch_mode: 'dsa-conditional' | 'observe-only' | 'unknown' | 'none'
  functions_supported: DeviceFunction[]
  functions_recommended: DeviceFunction[]
  /** Evidence that could not be read is not the same as absent hardware. */
  functions_unknown?: DeviceFunction[]
  /** Null means the read-only check was unavailable, not that the fact is false. */
  gateway_evidence: {
    active_wan_default_route: boolean | null
    lan_dhcp_enabled: boolean | null
  }
  notes?: string[]
  unobservable?: string[]
  /** Server-built strict allowlist for sharing hardware compatibility evidence.
   *  Absent only when an older server responds or evidence fails safety bounds. */
  compatibility_report?: CompatibilityReport
}

export interface CompatibilityReport {
  format: 'oonfeewrt-compatibility-report'
  format_version: 1
  controller_version: string
  evidence: {
    source: 'read-only-inspection'
    router_changes: false
    persisted: false
  }
  privacy: {
    sanitized: true
    excluded: string[]
  }
  hardware: {
    board: {
      model: string
      board_name: string
      system: string
      kernel: string
      target: string
      release: string
      rootfs_type: string
    }
    class: string
    radio_inventory_state: 'unknown' | 'present' | 'absent' | 'not-observable'
    radio_count: number | null
    radios: {
      band: string
      hardware: string
      hw_modes: string[]
      survey_state: 'unknown' | 'present' | 'absent' | 'not-observable'
      noise_stability: 'unknown' | 'present' | 'absent' | 'not-observable'
    }[]
    ports: {
      lan_device?: string
      lan_ports: string[]
      wan_device?: string
      switch_mode: InspectResult['switch_mode']
    }
  }
  features: {
    name: string
    state: 'unknown' | 'present' | 'absent' | 'not-observable'
  }[]
  functions: {
    supported: DeviceFunction[]
    unknown: DeviceFunction[]
  }
}

export interface UnadoptResult {
  removed_from_inventory: boolean
  reverted_sections: number
  /** True only when every owned UCI section was proved deleted and committed.
   *  Optional for compatibility with older controller responses. */
  config_revert_complete?: boolean
  /** Exact owned sections not proved gone. These survive in the response even
   *  after a forced inventory deletion, when the ledger no longer exists. */
  config_remains?: string[]
  login_removed: boolean
  acl_removed: boolean
  footprint_remains: boolean
  residue?: string[]
  /** Exact stock-OpenWrt commands for residue left on the device. */
  cleanup_commands?: string[]
  notes?: string[]
  errors?: string[]
  needs_operator_credential: boolean
  /** The call's overall failure, when there was one. Present on a non-2xx that
   *  still carries the whole report — a phase-2 failure, or a forced removal
   *  that connected and then could not commit. */
  error?: string
  access?: UnadoptAccess[]
  ports?: string[]
}

export interface UnadoptAccess {
  ipaddr: string
  interface: string
  device: string
  ports: string[]
  firewall_allows: boolean
}

export interface UnadoptPreview {
  surviving: UnadoptAccess[]
  lost: UnadoptAccess[]
  ports: string[]
  form_required: boolean
  lan_device: string
}

/** What a scan would cover, before running one. */
export interface ScanPlan {
  networks: string[]
  /** How many addresses would be probed. Shown before scanning, because a
   *  sweep is unsolicited traffic on the operator's own network. */
  hosts: number
  /** Why a network is NOT in the list. Without this, a controller that
   *  declined to look at the operator's subnet reports "nothing found", which
   *  reads as a fact about their network rather than about itself. */
  skipped?: string[]
}

export interface Discovered {
  host: string
  port: number
  scheme: string
  verdict: 'openwrt' | 'reachable' | 'silent'
  signals: {
    objects: number
    /** Distinct hostapd PHYs with a running BSS — configured radios, not
     *  installed silicon. */
    radios: number
    /** Compatibility name: true means a WAN-named rpcd interface object was
     *  published, not that a default route or forwarding was observed. */
    gateway: boolean
    /** Compatibility name: true means a dnsmasq/dhcp rpcd object was
     *  published, not that an enabled LAN pool was observed. */
    dhcp: boolean
    wireless: boolean
  }
  note?: string
  /** Set when an adopted device currently has this address. Matched on address,
   *  which is a hint: identity is the MAC, and the MAC cannot be read before
   *  authenticating. */
  known_device_id?: number
  known_name?: string
}

export interface ScanResult {
  found: Discovered[]
  /** swept/answered make an empty `found` legible. */
  swept: number
  answered: number
  networks: string[]
  skipped?: string[]
  /** Networks the controller attempted but could not test. `unreachable`
   *  means every dial returned EHOSTUNREACH or ENETUNREACH, so an empty
   *  `found` is not evidence that the subnet has no devices. */
  failures?: Array<{
    network: string
    reason: 'unreachable'
    attempts: number
  }>
  elapsed_ms: number
}

// ---- the site model (Phase 2) ----
//
// Editing any of this changes nothing on any device. It is desired state; it
// reaches hardware only when someone previews and applies.

export interface WLAN {
  id: number
  ssid: string
  network_id: number
  group_id: number
  bands: string[]
  security_mode: 'sae' | 'sae-mixed' | 'psk2' | 'owe' | 'none'
  pmf: '0' | '1' | '2'
  /** Whether a passphrase is set. The passphrase is write-only and is never
   *  returned; omit key on an edit to preserve the existing value. */
  has_key: boolean
  key?: string
  roaming: { ft: boolean; ft_over_ds: boolean; kv: boolean; ft_with_psk2: boolean }
  hidden: boolean
  isolate: boolean
  max_assoc: number
  /** Lets devices join this network as a 4-address bridge rather than as a
   *  client. Off unless asked for: it changes what the access points accept
   *  from the air, which is a security posture and not a convenience. */
  allow_uplink: boolean
  enabled: boolean
}

export interface APGroup {
  id: number
  name: string
  device_ids: number[]
}

export interface SiteNetwork {
  id: number
  name: string
  vlan: number
  cidr: string
  zone: string
  /** Missing only when talking to a controller version from before DHCP became
   * editable; the UI supplies the historical defaults in that case. */
  dhcp?: {
    enabled: boolean
    start: number
    limit: number
    leasetime: string
    /** True only for an upgraded dhcp_json={} row. An explicit save clears it. */
    legacy_default?: boolean
  }
  /** Desired LAN-side IPv6 policy. `preserve` is the upgrade-safe default:
   *  oonfeeWRT leaves the router's existing IPv6 configuration untouched. */
  ipv6: {
    mode: 'preserve' | 'prefix_delegation' | 'disabled'
    assignment_length: number
  }
  enabled: boolean
  /** False, including when an older response omits it, keeps zone input REJECT.
   *  True lets clients on this network reach the router. Apply writes the
   *  value onto the shared zone Input policy. */
  allow_router_access?: boolean
}

/** One LAN port's wired role. Absence from port_roles means trunk, which does
 *  not edit VLAN 1. WAN is never listed. */
export interface PortRole {
  device_id: number
  port: string
  mode: 'trunk' | 'access'
  /** Set only for access. The network's VLAN must be greater than 1. */
  network_id?: number
}

/** LAN switch ports the device reported. WAN is already omitted. */
export interface LANPortList {
  device_id: number
  ports: string[]
}

/** Effective forwarding policy for one managed routed zone.
 *
 * `explicit: false` is the inherited legacy default, not a missing policy:
 * that zone may initiate to `wan` and nowhere else. An explicit empty list is
 * different and means the zone may initiate nowhere. */
export interface SiteZonePolicy {
  name: string
  forward_to: string[]
  explicit: boolean
}

export type PolicyKind = 'firewall_rule' | 'port_forward' | 'static_route'
export type PolicyOrigin = 'manual' | 'object_manager'

export interface FirewallRule {
  /** This release renders explicit firewall rules as OpenWrt family=ipv4.
   *  There is no selectable family field yet; IPv6 traffic is unaffected. */
  action: 'accept' | 'drop' | 'reject'
  source_zone: string
  /** Empty means traffic to the router itself. */
  destination_zone?: string
  protocols: Array<'all' | 'tcp' | 'udp' | 'icmp'>
  source_cidr?: string
  destination_cidr?: string
  source_port?: string
  destination_port?: string
  /** Stable reusable source membership. Mutually exclusive with source_macs. */
  source_set_id?: number
  source_macs?: string[]
}

/** A reusable exact-MAC source selected from controller-observed clients. */
export interface PolicySet {
  id: number
  name: string
  members: string[]
}

export interface PortForward {
  /** Port forwards are IPv4 DNAT in this release. */
  source_zone: 'wan'
  destination_zone: string
  protocols: Array<'tcp' | 'udp'>
  external_port: number
  destination_ip: string
  destination_port: number
  source_cidr?: string
}

export interface StaticRoute {
  /** Static routes are IPv4 routes in this release. */
  /** 0 means the device's WAN; a positive value names a managed network. */
  network_id: number
  target: string
  gateway: string
  metric: number
}

/** One persisted policy record. Drafts returned by Object Manager have id 0. */
export interface Policy {
  id: number
  order: number
  name: string
  kind: PolicyKind
  origin: PolicyOrigin
  enabled: boolean
  firewall?: FirewallRule
  port_forward?: PortForward
  static_route?: StaticRoute
}

export type PolicyRowKind =
  | 'zone_forward'
  | PolicyKind
  | 'client_block'
  | 'fixed_ip'

export interface PolicyRow {
  id: string
  record_id?: number
  origin: 'legacy_default' | 'zone_matrix' | PolicyOrigin | 'client'
  kind: PolicyRowKind
  name: string
  enabled: boolean
  order: number
  order_scope: 'zone_forwarding' | 'firewall' | 'network_route' | 'dhcp' | string
  /** Server-authored scope, including `address_families`. Explicit firewall,
   *  NAT and route rows report only `ipv4`; Client Block reports ipv4+ipv6. */
  effective_scope: Record<string, unknown>
  mutable: boolean
  renderable: boolean
  gated_reason?: string
  rule?: unknown
}

export interface PolicyCapability {
  kind: 'firewall' | 'nat' | 'route' | 'fixed_ip' | 'policy_set' | 'connection_state' | 'qos' | 'rate_limit' | 'application' | 'priority'
  available: boolean
  reason?: string
}

export interface PolicyMaster {
  rows: PolicyRow[]
  capabilities: PolicyCapability[]
}

export interface PolicyClient {
  mac: string
  group?: string
  blocked: boolean
  fixed_ip?: string
}

export interface PolicyObjectTarget {
  kind: 'device' | 'group' | 'policy_set' | 'network'
  /** Device MAC, exact group name, numeric policy-set/network ID, or `wan`. */
  id: string
}

export interface PolicyObjectOutcome {
  /** `secure` compiles an IPv4-only firewall draft in this release. */
  kind: 'secure' | 'route' | 'qos' | 'application'
  destination_zone?: string
  target?: string
  gateway?: string
  metric?: number
  rate_kbps?: number
}

export interface ObjectCompileResult {
  drafts: Policy[]
  gates: Array<{
    object: PolicyObjectTarget
    outcome: PolicyObjectOutcome['kind']
    reason: string
  }>
  persisted: false
  applied: false
  note: string
}

/** One device's deviation from the site model. */
export interface SiteOverride {
  device_id: number
  wlan_id: number
  key: string
  value: string
  /** The sentence to show. Built server-side so a deviation reads the same
   *  everywhere it appears. */
  describe: string
}

/** An 802.11s mesh backhaul.
 *
 *  Not a WLAN with a flag: a mesh point is a different interface mode. It has a
 *  mesh ID rather than an SSID (it is not beaconed for clients), and exactly ONE
 *  band rather than a list — nodes peer only with nodes on the same band, so
 *  "one mesh" on two bands would be two disjoint backhauls. */
/** One BSS's part in a neighbour-distribution cycle. */
export interface NeighbourBSS {
  iface: string
  ssid: string
  bssid: string
  neighbours: number
  changed?: boolean
  failed?: string
}

export interface NeighbourDevice {
  device_id: number
  name: string
  error?: string
  /** Why this device took no part, when that is a standing property rather
   *  than a failure. Separate from error because an operator responds to the
   *  two differently, and a screen that renders both as red teaches people to
   *  ignore red. */
  skipped?: string
  updated: number
  unchanged: number
  bsses?: NeighbourBSS[]
}

/** What one 802.11k distribution cycle did.
 *
 *  An AP cannot learn its neighbours by itself — it knows its own BSS and
 *  nothing about the AP down the hall. This is the controller telling each one
 *  about the others, which is the whole reason 802.11k is worth enabling. */
export interface NeighbourResult {
  ssids: string[]
  updated: number
  unchanged: number
  devices: NeighbourDevice[]
  /** Explains an empty run. All zeroes with no sentence is indistinguishable
   *  from a broken feature. */
  note?: string
}

/** One 802.11s backhaul on one device.
 *
 *  `state` is a closed vocabulary decided once in the controller. Switch on it;
 *  never re-derive health from the other fields — a screen that decides for
 *  itself what a null peer count means is a second implementation of that
 *  logic, and the two drift. */
/** One device's wireless uplink: how it reaches the network when there is no
 *  cable to it.
 *
 *  Carries no credentials and has none to omit — it references a WLAN, so the
 *  SSID, passphrase and security mode live in one place. Two copies of a
 *  passphrase drift, and a bridge whose key stops matching fails the way a
 *  client with a stale password fails. */
export interface Uplink {
  id: number
  device_id: number
  wlan_id: number
  band: '2g' | '5g' | '6g'
  enabled: boolean
}

export interface MeshLink {
  device_id: number
  device_name: string
  mesh_id: number
  name: string
  iface?: string
  state: string
  tone: 'ok' | 'normal' | 'muted' | 'warning' | 'critical'
  /** Always present. A state with no sentence is a code nobody looks up. */
  reason: string
  /** null when peers were not counted — a real state, not an omission. Never
   *  an empty array: "none" and "not counted" are different answers. */
  peers: MeshPeer[] | null
  established: number | null
  /** Something to go and fix, as opposed to something the controller could not
   *  see. Sent rather than inferred: rendering the second as the first is the
   *  collapse the capability model exists to prevent. */
  actionable: boolean
}

export interface MeshPeer {
  mac: string
  plink?: string
  signal_dbm: number | null
  inactive_ms: number | null
}

export interface MeshHealthResult {
  links: MeshLink[]
  note?: string
}

/** "on", "off" or "unknown"; an SSID's aggregate adds "mixed" where some radios
 *  are on and others off. */
export type RoamingFlag = 'on' | 'off' | 'unknown' | 'mixed'

/** 802.11r, k and v. */
export interface RoamingFlags {
  r: RoamingFlag
  k: RoamingFlag
  v: RoamingFlag
}

/** Per letter, the radios showing the value the SSID row shows, out of `of`. An "on" short of `of` leaves the rest
 *  unknown, not off. Zero for "mixed". */
export interface RoamingTally {
  r: number
  k: number
  v: number
  of: number
}

/** Desired against read back only; runtime never takes part. */
export type RoamingDrift = 'yes' | 'no' | 'unknown'

/** One SSID on one radio of one access point. */
export interface RoamingAP {
  device_id: number
  device_name: string
  section: string
  radio: string
  band?: string
  iface?: string
  /** A section the controller recorded writing, still on the device, that the site settings no longer want on this
   *  radio. Desired is all unknown. Drift is yes when the read back shows the ownership marker (an apply removes it)
   *  and unknown when it does not. */
  pending_removal?: boolean
  /** What the site settings ask for. Whether an apply would write it is not checked here. */
  desired: RoamingFlags
  /** What the device's configuration holds: configuration evidence, not what
   *  a running access point advertises. */
  read_back: RoamingFlags
  read_back_at: number | null
  read_back_note?: string
  /** What the running hostapd showed. Never "off": no runtime field proves it. */
  runtime: RoamingFlags
  /** Always present: what the runtime column rests on. */
  runtime_note: string
  runtime_at: number | null
  /** hostapd's rrm.neighbor_report_tx, counted before the driver sends; null when the device does not report it. */
  neighbour_reports_counted: number | null
  /** The last observed rise of that counter: the poll before it and the poll that saw it; null when none was seen. */
  neighbour_report_rose_from: number | null
  neighbour_report_rose_at: number | null
  /** Activity only: hostapd counts these whether or not v is on. */
  transition: { queries_received: number; requests_sent: number; responses_received: number } | null
  drift: RoamingDrift
  drift_reason?: string
}

export interface RoamingSSID {
  wlan_id: number
  ssid: string
  /** Folds the radios the settings want the SSID on; a radio pending removal takes no part. */
  desired: RoamingFlags
  desired_tally: RoamingTally
  read_back: RoamingFlags
  read_back_tally: RoamingTally
  /** Never "off"; an "on" short of the tally's `of` leaves the rest unknown. */
  runtime: RoamingFlags
  runtime_tally: RoamingTally
  desired_note?: string
  /** Access points meant to carry, or still carrying, the SSID that took no part in the comparison, with why. */
  not_compared?: RoamingSkip[]
  drift: RoamingDrift
  /** Radios that drift. */
  drift_count: number
  aps: RoamingAP[]
}

/** An access point the report could not cover, and why. */
export interface RoamingSkip {
  device_id: number
  device_name: string
  reason: string
}

export interface RoamingStatusResult {
  ssids: RoamingSSID[]
  skipped: RoamingSkip[]
  note?: string
}

/** One access point as usteer reported it; values are usteer's, unconverted. */
export interface SteeringNode {
  /** usteer's node name: "hostapd.<iface>" locally, "<peer>#hostapd.<iface>" for a peer's. */
  name: string
  peer?: string
  iface?: string
  bssid: string
  ssid: string
  freq_mhz: number
  /** "2g", "5g", "6g", or "" outside those bands. */
  band: string
  clients: number
  /** Null when usteer reports 0: no limit configured. */
  max_clients: number | null
  /** Null when usteer reports 0: no survey yet. */
  noise_dbm: number | null
  /** Channel busy, percent; 0 until usteer has two surveys. */
  load_pct: number
  /** Peer nodes only (null locally): clients that came from that peer, and that left for it. usteer keeps them per
   *  peer and frees them when it forgets the peer, so they cover only the peers it currently knows. */
  roams_in: number | null
  roams_out: number | null
}

export type SteeringState =
  | 'running' | 'partial' | 'not_running' | 'unreadable' | 'waiting'
  | 'access_needed' | 'monitor_only' | 'paused' | 'unknown'

export interface SteeringDevice {
  device_id: number
  device_name: string
  state: SteeringState
  /** Always present: the controller's words for the state. */
  reason: string
  /** When the controller last checked; set for an answer and for a check that found no usteer. */
  read_at: number | null
  stale: boolean
  /** Polling of this router is paused: any reading is the last one before the pause. */
  paused: boolean
  /** Null when that read did not answer; an empty list is an answer with no node. */
  local: SteeringNode[] | null
  remote: SteeringNode[] | null
  /** Why that read has no answer ("no answer in time", "access denied", ...). */
  local_note?: string
  remote_note?: string
}

/** One switch port as the controller knows it (GET /devices/{id}/ports). */
export interface SwitchPort {
  /** The port in the owner's order: the interface on DSA, "<switch>:<number>" on swconfig. */
  key: string
  /** The label under the port. */
  name: string
  interface?: string
  switch?: string
  number?: number
  /** 'disabled' is administratively down; 'unknown' is not reported, with link_reason saying why. */
  link: 'up' | 'down' | 'disabled' | 'unknown'
  link_reason?: string
  /** For a known link: seconds it stays fresh as of this answer. Past that the screen shows the port as unknown. */
  fresh_for_seconds?: number
  /** Negotiated speed in Mb/s and duplex, from the reading behind an 'up' link; null when that reading lacked them
   *  (speed_reason says which and why) and always null beside any other link state. They share fresh_for_seconds. */
  speed_mbps: number | null
  duplex: 'full' | 'half' | null
  speed_reason?: string
  wan: boolean
  bridge?: string
  rx_bytes: number | null
  tx_bytes: number | null
  /** Bytes per second, the newest five-minute average in the last fifteen minutes. */
  rx_rate: number | null
  tx_rate: number | null
  /** 24 h of five-minute averages in bytes per second; empty when none is recorded. */
  trend: Array<{ ts: number; rx: number | null; tx: number | null }>
  rate_reason?: string
  connected_to: Array<{ node: string; kind: 'device' | 'client' | 'other'; label: string; mac?: string; device_id?: number; confidence: string }>
  connected_reason?: string
  stp_state?: string
  /** The port the device's default route leaves by (the topology's measured uplink). */
  upstream?: boolean
  /** The owner's alert settings for the port (Phase 29); revision 0 is never saved. Controller-side only. */
  alert_setting: PortSetting
  /** The speed a degraded-link rule expects: the owner's override ('owner'), else the highest stored in the last
   *  seven days ('history'); null with neither. */
  expected_speed_mbps: number | null
  expected_speed_source?: 'owner' | 'history'
  /** Link changes observed between consecutive reads in the last hour, a floor; null with no reading in that hour. */
  transitions: number | null
  /** The enabled port rules of the device this port is past now, in words. */
  faults: PortFault[]
}

export interface PortSettingInput {
  /** Overrides the expected speed in Mb/s; null keeps the default, the highest negotiated in the last seven days. */
  speed_mbps: number | null
  /** Nothing should be connected: a MAC held on the port is a ghost while its link is up too. */
  expect_empty: boolean
  /** Leaves the port out of every ghost rule on its device. */
  ghost_opt_out: boolean
}
export interface PortSetting extends PortSettingInput {
  /** When expect_empty last became true, Unix seconds; a ghost on an expected-empty port is judged from it. */
  expect_empty_since?: number | null
  revision: number
  changed_at: number | null
  /** Shown to admins and the owner only. */
  changed_by?: string
}
export interface PortFault {
  rule_id: number
  rule_name: string
  condition: 'port_flapping' | 'port_degraded' | 'port_ghost'
  /** 'firing' once the rule's hold has passed, 'pending' before. */
  rule_state: string
  text: string
}

export interface SwitchPortsResult {
  device_id: number
  device_name: string
  /** Sent back with an order edit, so an ID since given to another device is refused. */
  device_mac: string
  kind: 'dsa' | 'swconfig' | ''
  state: 'ok' | 'partial' | 'unreadable' | 'stale' | 'waiting' | 'paused' | 'access_needed' | 'unknown' | 'no_switch' | 'no_switch_function'
  reason: string
  read_at: number | null
  paused: boolean
  interval_seconds: number
  stale_after_seconds: number
  /** In the owner's order when one is saved, else WAN first and then name order. */
  ports: SwitchPort[]
  order: { custom: boolean; revision: number; changed_at: number | null; changed_by?: string; missing: string[]; error?: string }
  /** The device's port rules, enabled or not. */
  port_alert_rules: Array<{ id: number; name: string; condition: PortFault['condition']; enabled: boolean; state: string }>
  /** Why no port could be judged for the port rules, when none could. */
  alerts_reason?: string
  /** Why no ghost can be decided on this device. */
  ghost_reason?: string
}

/** One device's last polled WireGuard read (Phase 33), from `wg show` through stock rpcd. Reading it contacts no router. */
export interface WireGuardPeersResult {
  device_id: number
  device_name: string
  /** Sent back with a threshold change, so an ID since given to another device is refused. */
  device_mac: string
  paused: boolean
  /** `absent`: wg answered and lists no WireGuard interface. `no_peers`: interfaces, none with a peer. `unavailable`:
   *  refused, wg not installed, a failed read, an unanswering router or a read too old; `reason` says which. */
  state: 'not_read' | 'absent' | 'no_peers' | 'peers' | 'unavailable'
  reason?: string
  read_at: number | null
  interval_s: number
  stale_after_s: number
  /** How much longer the read may be shown as current, counted by the controller when it answered; 0 unless the
   *  state is peers, no_peers or absent. */
  fresh_for_s: number
  /** An enabled stale-handshake rule exists on this device; until one does, no peer alerts and no handshake event is written. */
  rule_active: boolean
  interfaces: WireGuardInterface[]
}
export interface WireGuardInterface { name: string; peers: WireGuardPeer[] }
/** A peer as last read. Only its public key is read; no private or preshared key ever is. */
export interface WireGuardPeer {
  public_key: string
  handshake_state: 'observed' | 'never' | 'unavailable'
  /** The router's unix seconds; null for never and unavailable. */
  last_handshake: number | null
  /** The handshake's age when the poll read it, on the router's clock. */
  handshake_age_s: number | null
  rx_bytes: number | null
  tx_bytes: number | null
  /** The key of this peer's wg_peer_rx_bps and wg_peer_tx_bps series. */
  series_key: string
  /** The owner's stale threshold in minutes; null: off, never judged. */
  stale_after_min: number | null
  setting_revision: number
  setting_changed_at: number | null
  /** Shown to admins and the owner only. */
  setting_changed_by?: string
  judgement: 'off' | 'within' | 'past' | 'never' | 'unknown'
  judgement_reason: string
}

export interface SteeringStatusResult {
  devices: SteeringDevice[]
  interval_s: number
  note?: string
}

export interface Mesh {
  id: number
  mesh_id: string
  network_id: number
  group_id: number
  band: '2g' | '5g' | '6g'
  /** The passphrase is write-only and never returned. has_key is what an edit
   *  screen needs: an open mesh is joinable by anyone in radio range. */
  has_key: boolean
  key?: string
  /** Write-only. Explicitly erase the stored key; blank key alone preserves it. */
  clear_key?: boolean
  enabled: boolean
}

export interface Site {
  name: string
  /** Seeds the mobility-domain derivation, so every AP computes the same
   *  802.11r domain. Shown because that is what makes roaming consistent. */
  uuid: string
  wlans: WLAN[]
  meshes: Mesh[]
  uplinks: Uplink[]
  groups: APGroup[]
  networks: SiteNetwork[]
  /** Saved roles. Missing on a controller from before port roles existed. */
  port_roles?: PortRole[]
  /** Known LAN ports per device, from the capability record. Not desired state. */
  lan_ports?: LANPortList[]
  zones: SiteZonePolicy[]
  /** Unified effective policy rows. Optional only for mixed-version upgrades. */
  policies?: PolicyRow[]
  /** Backend/capability gates shown without implying an unavailable rule shipped. */
  policy_capabilities?: PolicyCapability[]
  /** Reusable exact-MAC sources for explicit and Object Manager policies. */
  policy_sets?: PolicySet[]
  problems: string[]
  /** Every per-device deviation, listed. The risk of overrides is not any one
   *  of them; it is a fleet drifting apart until nobody can say what is
   *  deployed. */
  overrides: SiteOverride[]
  /** The settings that may be overridden. Security, SSID and roaming are
   *  deliberately absent. */
  overridable: string[]
  override_note: string
}

export interface Change {
  action: 'create' | 'update' | 'remove'
  config: string
  section: string
  options?: string[]
  /** Set when only this one option is removed, not the whole section. */
  option?: string
  /** The change writes a passphrase. The value is deliberately not here. */
  touches_key?: boolean
}

/** A known flaw in a device's wireless driver that the pending config hits. */
export interface DriverDefect {
  /** The SSID that triggers it, or absent for a defect of the hardware itself
   *  that no configuration causes and none can avoid. */
  wlan?: string
  defect_id: string
  summary: string
  detail: string
  /** How well it is established. Wireless folklore is repeated far more often
   *  than it is verified, so "anecdotal" must never be shown with the same
   *  authority as "documented". */
  confidence: 'documented' | 'measured' | 'reported' | 'anecdotal'
  severity: 'radio-death' | 'silently-ignored' | 'degraded'
  mitigation?: string
  source?: string
}

export interface DevicePreview {
  device_id: number
  name: string
  role: string
  functions: DeviceFunction[]
  changes: Change[]
  /** A human owns something this change would touch. Nothing is applied to a
   *  blocked device — a partial apply around a conflict gives you half a WLAN. */
  blocked: boolean
  conflicts?: string[]
  /** Options this hardware cannot take. Absent, not failed. */
  omitted?: string[]
  /** Rendered and applied, and needing a human decision first — an unencrypted
   *  mesh, a wireless bridge that is a layer-2 loop if the device is also
   *  cabled. These used to sit in `omitted`, under a heading that called them
   *  not an error. */
  cautions?: string[]
  /** What could not be established, including sections left in place because
   *  nothing could be decided about them. The opposite of `omitted`: nothing
   *  was left out, and the reason is a gap in what the controller can see. */
  undetermined?: string[]
  /** Settings this device WILL accept and will not honour, or will break on,
   *  because its wireless driver is known to be broken in that specific way.
   *  Unlike `omitted`, these ARE applied — the controller does not silently
   *  rewrite a user's security settings — so this is the only warning. */
  driver_defects?: DriverDefect[]
  /** A section we own whose value on the device no longer matches what we
   *  applied. Surfaced, never silently corrected. */
  drift?: string[]
  /** Per-device overrides in force here, shown at the moment someone is
   *  deciding what to push. */
  deviations?: string[]
  /** A recent capability change, offered as a PROBABLE cause when this device
   *  omitted or blocked something. The server knows a WLAN was omitted and
   *  knows a radio disappeared; it does not know they are the same fact, so
   *  the UI must not assert the link. Absent when there is nothing to
   *  explain. */
  capability_cause?: { at: number; changes: string[] }
  /** The change edits network or firewall config — the path the controller
   *  reaches this device through. Applying needs an explicit acknowledgment. */
  touches_traversal?: boolean
  /** This device could not be planned. The others are still reported. */
  error?: string
  /** Polling of this device is paused, so the preview did not contact it and
   *  Apply leaves it out. Resuming it brings it back into the next preview. */
  paused?: boolean
}

export interface PreviewResult {
  site_name: string
  devices: DevicePreview[]
  /** Opaque server binding for the complete desired state and full-fleet plans. */
  preview_token: string
  site_errors?: string[]
}

export interface DeviceApply {
  device_id: number
  name: string
  /** applied | reverted | unknown | error. "unknown" needs a human: the
   *  confirm never landed and what the device did could not be established. */
  outcome: string
  /** Device-side truth, retained when controller bookkeeping fails later. */
  router_outcome?: string
  reason?: string
  changes?: number
}

export interface ApplyResult {
  operation_id?: string
  devices: DeviceApply[]
  aborted: boolean
  aborted_after?: string
  /** Devices of a stopped run that were never started and still have changes waiting. */
  remaining?: { device_id: number; name: string }[]
}

export type ApplyOperationState =
  | 'queued'
  | 'running'
  | 'completed'
  | 'failed'
  | 'unknown'

export interface ApplyOperation {
  operation_id: string
  state: ApplyOperationState
  created_at: number
  started_at?: number
  finished_at?: number
  result?: ApplyResult
  error?: string
  write_state?: 'none' | 'possible'
  devices: ApplyOperationDevice[]
}

export interface ApplyOperationDevice {
  ordinal: number
  device_id: number
  device_mac: string
  device_name: string
  state: 'queued' | 'applying' | 'completed' | 'failed' | 'unknown' | 'skipped'
  write_state: 'none' | 'possible'
  router_outcome?: string
  outcome?: string
  changes: number
  reason?: string
  started_at?: number
  finished_at?: number
}

/** What the controller costs one device (DEVICE-BUDGET §7). */
export interface Overhead {
  device_id: number
  tier: string
  interval_seconds: number
  requests: number
  polls_per_minute: number
  bytes_out: number
  polls: number
  failed_polls: number
  since: number
  requests_per_minute: number
  /** Requests that were not scheduled polls, including session setup and
   *  explicit actions such as discovery, capability probes, and RF scans. */
  non_poll_requests: number
  quiesced: boolean
  /** Device CPU one poll of the current tier costs. Absent when this device's
   *  class has never been measured — see cpu_basis. */
  cpu_ms_per_poll?: number
  /** That cost at the rate this device is actually polled. Absent likewise. */
  cpu_percent_of_core?: number
  /** Always present: where the figure came from, or why there is none. A
   *  derived number that does not announce itself gets read as a measurement. */
  cpu_basis: string
}

/** The Management Overhead payload (DEVICE-BUDGET §7). */
export interface OverheadReport {
  overhead: Overhead
  /** Packages added by explicitly authorized controller capabilities. */
  packages: string[]
  packages_note: string
  /** 0 means the controller default. */
  poll_interval_s: number
  poll_interval_note: string
}

export type AccountRole = 'owner' | 'admin' | 'operator' | 'viewer'

export interface Account {
  id: number
  username: string
  role: AccountRole
  role_label: string
  enabled: boolean
  created_at: number
  last_login_at: number | null
  active_session_count: number
}

export interface AccountSession {
  id: string
  current: boolean
  created_at: number
  last_seen_at: number
  expires_at: number
  peer_address: string
}

export interface AccountRoleOption {
  value: AccountRole
  label: string
  description: string
}

export interface SessionInfo {
  admin_id: number
  username: string
  role: AccountRole
  role_label: string
  csrf: string
  reauthenticated_until: number | null
}

export type ControllerUpdateState = 'available' | 'current' | 'unknown' | 'unavailable'

export interface ControllerUpdateStatus {
  state: ControllerUpdateState
  current_version: string
  install_kind: 'container' | 'binary' | 'unknown'
  latest_version?: string
  latest_tag?: string
  release_url?: string
  update_available: boolean
  checked_at?: string
  next_check_at?: string
  message: string
  error?: { code: string; message: string }
  /** Present only for the owner of a standalone binary installation. */
  install?: ControllerInstallPlan
}

export interface ControllerUpdateJob {
  id: string
  state: 'running' | 'failed' | 'cancelled' | 'restarting'
  phase: 'downloading' | 'verifying' | 'backing_up' | 'restarting'
  message: string
  progress_percent: number
  tag: string
  started_at: number
  finished_at?: number
  error_code?: string
  error?: string
  /** A cancel was accepted; the job ends as cancelled, never as restarting. */
  cancelling?: boolean
}

export interface ControllerUpdateLast {
  id: string
  state: 'staged' | 'swapping' | 'trial' | 'completed' | 'rolled_back' | 'failed' | 'interrupted'
  from_version: string
  to_tag: string
  reason_code?: string
  reason?: string
  backup_file?: string
  previous?: string
  started_at: number
  finished_at?: number
}

export interface ControllerInstallPlan {
  ready: boolean
  reason_code?: string
  reason?: string
  plan_id?: string
  target_tag?: string
  source: string
  source_overridden: boolean
  key_fingerprint?: string
  executable?: string
  health_timeout_seconds: number
  min_export_passphrase_characters: number
  job?: ControllerUpdateJob
  last?: ControllerUpdateLast
}

export interface AccountsResponse {
  accounts: Account[]
  roles: AccountRoleOption[]
}

export interface AccountMutationResponse {
  account: Account
  revoked_sessions?: number
  signed_out?: boolean
}

export interface SessionMutationResponse {
  ok: boolean
  signed_out?: boolean
  revoked?: number
  revoked_sessions?: number
}

/** A token's role is a ceiling: the token never acts above the owner's own role, and owner is never one. */
export type APITokenRole = 'viewer' | 'operator' | 'admin'

export interface APIToken {
  id: number
  name: string
  role: APITokenRole
  role_label: string
  owner_admin_id: number
  owner_username: string
  created_at: number
  expires_at: number
  last_used_at: number | null
  /** For assistant access over MCP: read only, accepted on /mcp and refused by the REST API. */
  assistant: boolean
}

/** The owner's assistant access (MCP) setting. Off by default; while off, /mcp answers as an unserved address. */
export interface MCPAccess {
  enabled: boolean
  changed_at: number | null
  changed_by: string
  /** The path an assistant connects to, on this controller's own address. */
  endpoint: string
  /** The lead of what an assistant can read once access is on, in the controller's words. */
  disclosure: string
  /** What still identifies people or places: names typed by the owner, sent as typed. */
  caveat: string
  /** One line per tool: what it lets an assistant see. */
  tools: { name: string; title: string; sees: string }[]
}

export interface APITokensResponse {
  tokens: APIToken[]
  max_per_account: number
  default_days: number
  max_days: number
}

/** The only response that ever carries the secret; the controller keeps a digest. */
export interface APITokenCreated {
  token: APIToken
  secret: string
}

export type DiagnosticJobState =
  | 'queued'
  | 'collecting'
  | 'generating'
  | 'completed'
  | 'failed'
  | 'cancelled'

export interface DiagnosticJob {
  id: string
  state: DiagnosticJobState
  phase: string
  progress_percent: number
  created_at: number
  started_at?: number
  finished_at?: number
  expires_at?: number
  size_bytes?: number
  error?: string
}

export interface DiagnosticDescriptor {
  mode: 'stored'
  router_management_calls: false
  router_changes: false
  sections: { id: string; label: string; description: string }[]
  excluded_secret_classes: string[]
  limits: {
    devices: number
    sources: number
    events: number
    controller_log_input_bytes: number
    controller_log_output_bytes: number
    archive_bytes: number
    history: number
    retention_seconds: number
    collection_timeout_seconds: number
  }
  controller_log: { available: boolean; gaps: string[] }
  jobs: DiagnosticJob[]
}

export type BackupJobState =
  | 'queued'
  | 'snapshotting'
  | 'encrypting'
  | 'completed'
  | 'failed'
  | 'cancelled'

export interface BackupJob {
  id: string
  state: BackupJobState
  phase: string
  progress_percent: number
  created_at: number
  started_at?: number
  finished_at?: number
  expires_at?: number
  size_bytes?: number
  sha256?: string
  schema_version?: number
  controller_version?: string
  error?: string
}

export interface BackupDescriptor {
  descriptor: {
    plan_id: string
    format: 'oonfeewrt-portable-backup'
    format_version: 1
    file_extension: '.oowrtbak'
    snapshot: string
    encryption: string
    includes: string[]
    excludes: string[]
  }
  disclosure: {
    router_management_calls: false
    router_changes: false
    automatic_router_apply: false
    separate_export_passphrase: true
    export_passphrase_recoverable: false
    summary: string
  }
  limits: {
    history: number
    retention_seconds: number
    export_timeout_seconds: number
    min_export_passphrase_characters: number
    max_export_passphrase_bytes: number
  }
  jobs: BackupJob[]
}

export type RestorePreviewState = 'queued' | 'running' | 'completed' | 'failed' | 'cancelled'

export interface RestoreUpload {
  id: string
  created_at: number
  expires_at: number
  size_bytes: number
  sha256: string
}

export interface RestoreManifest {
  format: string
  format_version: number
  created_at: string
  controller_version: string
  schema_version: number
  database_size_bytes: number
}

export interface RestoreCounts {
  devices: number
  credentials: number
  owned_sections: number
  wlans: number
  meshes: number
}

export interface RestorePreview {
  id: string
  upload_id: string
  state: RestorePreviewState
  phase: string
  progress_percent: number
  created_at: number
  started_at?: number
  finished_at?: number
  expires_at?: number
  plan_id?: string
  manifest?: RestoreManifest
  source_schema?: number
  target_schema?: number
  counts?: RestoreCounts
  error_code?: string
  error?: string
}

export interface RestoreDescriptor {
  descriptor: {
    format: 'oonfeewrt-portable-backup'
    format_version: 1
    upload_content_type: 'application/vnd.oonfeewrt.backup'
    confirmation_contract: 'controller-restore-confirm-v1'
    typed_confirmation: 'RESTORE CONTROLLER'
    confirmation_requires: string[]
  }
  disclosure: {
    router_management_calls: false
    router_changes: false
    live_controller_changes: false
    automatic_router_apply: false
    summary: string
  }
  limits: {
    max_upload_bytes: number
    max_database_bytes: number
    history: number
    retention_seconds: number
    preview_timeout_seconds: number
    confirmation_timeout_seconds: number
    min_export_passphrase_characters: number
    max_export_passphrase_bytes: number
  }
  uploads: RestoreUpload[]
  previews: RestorePreview[]
}

export interface RestoreConfirmation {
  plan_id: string
  export_passphrase: string
  destination_runtime_passphrase: string
  typed_confirmation: 'RESTORE CONTROLLER'
  acknowledge_restart: true
  acknowledge_session_revocation: true
  acknowledge_router_writes_suppressed: true
  acknowledge_no_automatic_router_apply: true
}

export interface RestoreIntent {
  id: string
  state: 'accepted'
  accepted_at: number
}

export type RestoreSuppression =
  | { active: false }
  | { active: true; restore_id: string; created_at: string; reason: string }

export const api = {
  adguard: () => get<AdGuardConfig>('/integrations/adguard'),
  /** Needs a recent `reauthenticate`; audited. `revision` is the connection's (or history's) as the form opened: a stale one is refused with 409 and changes nothing. */
  saveAdguard: (config: { url: string; username: string; password?: string; tls_fingerprint?: string; revision: number }) => post<AdGuardConfig>('/integrations/adguard', config),
  deleteAdguard: (revision: number) => del<{ deleted: boolean }>(`/integrations/adguard?revision=${revision}`),
  checkAdguard: () => post<AdGuardResult>('/integrations/adguard/check', {}),
  /** Reads only the controller's database; never contacts AdGuard Home. */
  adguardHistory: (range: AdGuardHistoryRange) => get<AdGuardHistory>(`/integrations/adguard/history?range=${range}`),
  /** Needs a recent `reauthenticate`; audited, one record each for turning on, turning off and changing the interval. `revision` is the schedule's when the form opened: a stale one is refused with 409 and changes nothing. `changed` is false when nothing differed. */
  setAdguardHistory: (enabled: boolean, intervalSeconds: number, revision: number) => request<AdGuardHistory & { changed: boolean }>('/integrations/adguard/history', { method: 'PUT', body: JSON.stringify({ enabled, interval_s: intervalSeconds, revision }) }),
  checkWireGuard: (id: number) => post<WireGuardResult>(`/devices/${id}/wireguard/check`, {}),
  mqtt: () => get<MQTTSetting>('/integrations/mqtt'),
  /** Needs a recent `reauthenticate`; audited. Saving publishes nothing and keeps publishing on or off as it was. `changed` is false when nothing differed. */
  saveMqtt: (input: MQTTBrokerInput) => post<MQTTSetting & { changed: boolean }>('/integrations/mqtt', input),
  /** Needs a recent `reauthenticate`; audited. Removing the broker also stops publishing. */
  deleteMqtt: () => del<{ deleted: boolean }>('/integrations/mqtt'),
  /** Needs a recent `reauthenticate`; audited. `changed` is false when publishing already had that value. Turning on needs the revision the confirmation was shown for: a stale one is refused with code `stale`. */
  setMqttEnabled: (enabled: boolean, expectedRevision: number) => request<MQTTSetting & { changed: boolean }>('/integrations/mqtt/enabled', { method: 'PUT', body: JSON.stringify({ enabled, expected_revision: expectedRevision }) }),
  /** Needs a recent `reauthenticate`; audited, one record per change (on, off, prefix). Turning on or changing the prefix needs the revision the confirmation was shown for: a stale one is refused with code `stale`. An empty prefix is the default. */
  setMqttDiscovery: (enabled: boolean, prefix: string, expectedRevision: number) => request<MQTTSetting & { changed: boolean }>('/integrations/mqtt/discovery', { method: 'PUT', body: JSON.stringify({ enabled, prefix, expected_revision: expectedRevision }) }),
  /** Connects to the saved broker; sends one test message only while publishing is on. A revision other than the saved one is refused with code `stale`, before any broker contact. */
  testMqtt: (expectedRevision: number) => post<MQTTTestResult>('/integrations/mqtt/test', { expected_revision: expectedRevision }),
  firmware: () => get<FirmwareInventory>('/firmware'),
  checkFirmware: (id: number) => post<{ device_id: number; result: FirmwareResult }>(`/devices/${id}/firmware/check`, {}),
  alerts: (signal?: AbortSignal) => get<AlertResponse>('/alerts', { signal }),
  saveAlertRule: (rule: AlertRuleInput, id?: number) => id == null
    ? post<AlertRule>('/alerts/rules', rule)
    : request<AlertRule>(`/alerts/rules/${id}`, { method: 'PUT', body: JSON.stringify(rule) }),
  /** Changes only Enabled, against the rule as the controller holds it, never writing back other settings. */
  setAlertRuleEnabled: (id: number, enabled: boolean) =>
    request<AlertRule>(`/alerts/rules/${id}/enabled`, { method: 'PUT', body: JSON.stringify({ enabled }) }),
  deleteAlertRule: (id: number) => del<{ deleted: boolean }>(`/alerts/rules/${id}`),
  saveAlertDelivery: (settings: { enabled: boolean; url?: string; bearer_token?: string }) => post<AlertDelivery>('/alerts/delivery', settings),
  /** Saving sends nothing; only `testAlertChannel` reaches the destination. */
  saveAlertChannel: (id: number | null, input: AlertChannelInput) => id == null
    ? post<AlertChannel>('/alerts/channels', input)
    : request<AlertChannel>(`/alerts/channels/${id}`, { method: 'PUT', body: JSON.stringify(input) }),
  deleteAlertChannel: (id: number) => del<AlertChannel>(`/alerts/channels/${id}`),
  /** One explicit test send, enabled or not; never queued or retried, and it changes nothing about the channel. A
   *  refused or failed send resolves with `sent: false` and the destination's answer; a controller fault rejects. */
  testAlertChannel: (id: number) => post<{ sent: boolean; error: string }>(`/alerts/channels/${id}/test`, {}),
  /** The controller's VAPID public key, created on first use. Nothing is sent. */
  pushKey: () => post<{ public_key: string }>('/alerts/push/key', {}),
  /** Stores this browser's subscription as a channel, on; the same endpoint again is the same channel. Nothing is sent.
   *  Unsubscribing is `deleteAlertChannel`, which deletes the stored endpoint and keys. */
  subscribePush: (input: PushSubscriptionInput) => post<AlertChannel>('/alerts/push/subscriptions', input),
  /** Needs a recent `reauthenticate`; the change is audited. `changed` is false when the setting already had the
   * requested value (another session set it), and then nothing was written or audited. */
  setPrivateNtfy: (allowed: boolean) => request<PrivateNtfy & { changed: boolean }>('/alerts/private-ntfy', { method: 'PUT', body: JSON.stringify({ allowed }) }),
  setupState: () => get<{ needs_setup: boolean }>('/setup'),
  setup: (username: string, password: string) =>
    post<SessionInfo>('/setup', { username, password }),
  login: (username: string, password: string) =>
    post<SessionInfo>('/login', { username, password }),
  logout: () => post<{ ok: boolean }>('/logout'),
  session: () => get<SessionInfo>('/session'),
  updates: (signal?: AbortSignal) => get<ControllerUpdateStatus>('/updates', { signal }),
  checkUpdates: () => post<ControllerUpdateStatus>('/updates/check'),
  /** Owner only, binary installs only; needs a recent `reauthenticate`; audited. Verifies the signed release, takes a
   *  portable backup, then restarts into the new version; the old one comes back on its own if it isn't healthy. */
  installUpdate: (input: { plan_id: string; tag: string; acknowledge_restart: boolean; export_passphrase: string; confirm_export_passphrase: string }) =>
    post<{ job: ControllerUpdateJob }>('/updates/install', input),
  cancelUpdate: () => post<{ job: ControllerUpdateJob }>('/updates/install/cancel'),
  changePassword: (current_password: string, new_password: string) =>
    post<{ ok: boolean; message: string }>('/session/password', {
      current_password,
      new_password,
    }),
  account: () => get<{ account: Account }>('/account'),
  reauthenticate: (password: string) =>
    post<{ reauthenticated_until: number }>('/session/reauth', { password }),
  accountSessions: () => get<{ sessions: AccountSession[] }>('/account/sessions'),
  revokeAccountSession: (sessionID: string) =>
    del<SessionMutationResponse>(`/account/sessions/${encodeURIComponent(sessionID)}`),
  accounts: () => get<AccountsResponse>('/accounts'),
  createAccount: (username: string, password: string, role: AccountRole) =>
    post<AccountMutationResponse>('/accounts', { username, password, role }),
  setAccountRole: (id: number, role: AccountRole) =>
    patch<AccountMutationResponse>(`/accounts/${id}/role`, { role }),
  setAccountEnabled: (id: number, enabled: boolean) =>
    patch<AccountMutationResponse>(`/accounts/${id}/enabled`, { enabled }),
  deleteAccount: (id: number) =>
    del<SessionMutationResponse>(`/accounts/${id}`),
  resetAccountPassword: (id: number, password: string) =>
    post<SessionMutationResponse>(`/accounts/${id}/password`, { new_password: password }),
  managedAccountSessions: (id: number) =>
    get<{ sessions: AccountSession[] }>(`/accounts/${id}/sessions`),
  revokeManagedAccountSession: (id: number, sessionID: string) =>
    del<SessionMutationResponse>(`/accounts/${id}/sessions/${encodeURIComponent(sessionID)}`),
  revokeManagedAccountSessions: (id: number) =>
    del<SessionMutationResponse>(`/accounts/${id}/sessions`),
  apiTokens: () => get<APITokensResponse>('/tokens'),
  createAPIToken: (name: string, role: APITokenRole, expires_in_days: number, assistant = false) =>
    post<APITokenCreated>('/tokens', { name, role, expires_in_days, assistant }),
  mcpAccess: () => get<MCPAccess>('/mcp'),
  setMCPAccess: (enabled: boolean) => request<MCPAccess & { changed: boolean }>('/mcp', { method: 'PUT', body: JSON.stringify({ enabled }) }),
  revokeAPIToken: (id: number) => del<{ token: APIToken }>(`/tokens/${id}`),
  diagnostics: () => get<DiagnosticDescriptor>('/diagnostics'),
  startDiagnostics: () => post<{ job: DiagnosticJob }>('/diagnostics'),
  diagnostic: (id: string) =>
    get<{ job: DiagnosticJob }>(`/diagnostics/${encodeURIComponent(id)}`),
  cancelDiagnostics: (id: string) =>
    post<{ job: DiagnosticJob }>(`/diagnostics/${encodeURIComponent(id)}/cancel`),
  downloadDiagnostics: (id: string, maxBytes: number, expectedBytes: number) =>
    download(`/diagnostics/${encodeURIComponent(id)}/download`, maxBytes, expectedBytes),
  backups: () => get<BackupDescriptor>('/backups'),
  backup: (id: string) =>
    get<{ job: BackupJob }>(`/backups/${encodeURIComponent(id)}`),
  startBackup: (
    planID: string,
    acknowledgeSensitiveContent: boolean,
    exportPassphrase: string,
    confirmExportPassphrase: string,
  ) => post<{ job: BackupJob }>('/backups', {
    plan_id: planID,
    acknowledge_sensitive_content: acknowledgeSensitiveContent,
    export_passphrase: exportPassphrase,
    confirm_export_passphrase: confirmExportPassphrase,
  }),
  cancelBackup: (id: string) =>
    post<{ job: BackupJob }>(`/backups/${encodeURIComponent(id)}/cancel`),
  backupDownloadURL: (id: string) => `/api/v1/backups/${encodeURIComponent(id)}/download`,
  restores: () => get<RestoreDescriptor>('/restores'),
  uploadRestore: (file: Blob) =>
    postRaw<{ upload: RestoreUpload }>('/restores/uploads', file, 'application/vnd.oonfeewrt.backup'),
  startRestorePreview: (uploadID: string, exportPassphrase: string) =>
    post<{ preview: RestorePreview }>('/restores/previews', {
      upload_id: uploadID,
      export_passphrase: exportPassphrase,
    }),
  restorePreview: (id: string) =>
    get<{ preview: RestorePreview }>(`/restores/previews/${encodeURIComponent(id)}`),
  cancelRestorePreview: (id: string) =>
    post<{ preview: RestorePreview }>(`/restores/previews/${encodeURIComponent(id)}/cancel`),
  confirmRestore: (id: string, confirmation: RestoreConfirmation) =>
    post<{ intent: RestoreIntent }>(`/restores/previews/${encodeURIComponent(id)}/confirm`, confirmation),
  restoreSuppression: () =>
    get<{ suppression: RestoreSuppression }>('/restores/suppression'),
  resumeRouterWrites: (restoreID: string, typedConfirmation: 'RESUME ROUTER WRITES') =>
    post<{ suppression: RestoreSuppression }>('/restores/suppression/resume', {
      restore_id: restoreID,
      typed_confirmation: typedConfirmation,
    }),

  dashboard: (signal?: AbortSignal) => get<Dashboard>('/dashboard', { signal }),
  /** Up to 500 finished tests, newest first (D21), with the plan in force. */
  speedTests: (limit = 500) =>
    get<SpeedTestCollection>(`/speedtests?limit=${encodeURIComponent(limit)}`),
  setInternetPlan: (plan: { download_mbps: number | null; upload_mbps: number | null }) =>
    post<ContractedPlan>('/site/internet-plan', plan),
  speedTest: (id: string) => get<SpeedTestJob>(`/speedtests/${encodeURIComponent(id)}`),
  startSpeedTest: (planID: string, acknowledgeDataUse: boolean) =>
    post<SpeedTestJob>('/speedtests', {
      acknowledge_data_use: acknowledgeDataUse,
      plan_id: planID,
    }),
  cancelSpeedTest: (id: string) =>
    post<SpeedTestJob>(`/speedtests/${encodeURIComponent(id)}/cancel`, {}),
  /** Owner only; needs a recent `reauthenticate`; audited. `revision` is the setting's when the form opened: a stale one
   *  is refused with 409 and changes nothing. `changed` is false when nothing differed. Contacts no provider. */
  setSpeedTestProvider: (provider: SpeedTestProviderID, serverURL: string, revision: number) =>
    request<SpeedTestProviderSetting & { changed: boolean }>('/speedtests/provider', {
      method: 'PUT', body: JSON.stringify({ provider, server_url: serverURL, revision }),
    }),
  devices: (signal?: AbortSignal) => get<{ devices: Device[] }>('/devices', { signal }),
  /** 24 h of 5-minute buckets for every adopted device, in one request. */
  deviceTrends: (signal?: AbortSignal) => get<DeviceTrends>('/devices/trends', { signal }),
  /** Records a decision ABOUT a foreign section. Writes nothing to any device.
   *  An empty note clears it. */
  noteForeign: (deviceID: number, section: string, ssid: string, note: string) =>
    post<{ recorded?: boolean; cleared?: boolean }>(
      `/devices/${deviceID}/foreign/${encodeURIComponent(section)}/note`,
      { ssid, note },
    ),
  device: (id: number) => get<DeviceDetail>(`/devices/${id}`),
  overhead: (id: number) => get<OverheadReport>(`/devices/${id}/overhead`),
  /** Reads no device: the port reads the polls already took, the owner's order, topology and stored rates. */
  switchPorts: (id: number, signal?: AbortSignal) => get<SwitchPortsResult>(`/devices/${id}/ports`, { signal }),
  /** Admin or owner. Saved on the controller only and audited; never sent to a router. An empty order returns to name
   *  order. `revision` is the order's when the editor opened: a stale one is refused with 409 and changes nothing. */
  setPortOrder: (id: number, order: string[], revision: number, device: string) =>
    request<{ changed: boolean; order: string[]; revision: number }>(`/devices/${id}/ports/order`, {
      method: 'PUT', body: JSON.stringify({ order, revision, device }),
    }),
  /** Owner only. One port's alert settings, saved on the controller and audited; never sent to a router. `revision` is
   *  the setting's when the editor opened: a stale one is refused with 409 and changes nothing. */
  setPortSetting: (id: number, key: string, setting: PortSettingInput, revision: number, device: string) =>
    request<{ changed: boolean; setting: PortSetting }>(`/devices/${id}/ports/${encodeURIComponent(key)}/setting`, {
      method: 'PUT', body: JSON.stringify({ ...setting, revision, device }),
    }),
  /** Reads no device: the WireGuard read the polls already took, each peer judged against its opt-in threshold. */
  wireGuardPeers: (id: number, signal?: AbortSignal) => get<WireGuardPeersResult>(`/devices/${id}/wireguard`, { signal }),
  /** Owner only. One peer's stale threshold in minutes (null turns it off), saved on the controller and audited; never
   *  sent to a router. A stale `revision` is refused with 409 and changes nothing. */
  setWireGuardPeerSetting: (id: number, iface: string, publicKey: string, staleAfterMin: number | null, revision: number, device: string) =>
    request<{ changed: boolean; setting: { stale_after_min: number | null; revision: number; changed_at: number | null; changed_by?: string } }>(
      `/devices/${id}/wireguard/peer-setting`, {
        method: 'PUT', body: JSON.stringify({ interface: iface, public_key: publicKey, stale_after_min: staleAfterMin, revision, device }),
      }),
  setPollInterval: (id: number, seconds: number) =>
    post<{ poll_interval_s: number }>(`/devices/${id}/poll-interval`, { seconds }),
  /** Pause or resume polling. Writes nothing to any router: the controller
   *  stops (or restarts) asking the device, and keeps its record and history. */
  setDevicePaused: (id: number, paused: boolean) =>
    post<{ paused_at: number | null; changed: boolean }>(`/devices/${id}/paused`, { paused }),
  /** Rename a device. An empty name restores the default the device reports
   *  for itself — its board model — which is what adoption chose. */
  renameDevice: (id: number, name: string) =>
    post<{ name: string }>(`/devices/${id}/name`, { name }),
  deviceSeries: (id: number) =>
    get<{ series: Record<string, string[]> }>(`/devices/${id}/series`),
  reprobe: (id: number) => post<ReprobeResult>(`/devices/${id}/reprobe`, {}),
  refreshACL: (id: number, credential: {
    username: string
    password: string
    private_key?: string
    acknowledge_router_changes: true
  }) => post<RefreshACLResult>(`/devices/${id}/refresh-acl`, credential),
  lldpCapability: (id: number) =>
    get<LLDPCapabilityResult>(`/devices/${id}/capabilities/lldp`),
  changeLLDPCapability: (id: number, request: {
    action: 'diagnose' | 'plan_install' | 'install' | 'plan_configure' | 'configure' | 'plan_remove' | 'remove'
    username: string
    password: string
    private_key?: string
    plan_hash?: string
    acknowledge_package_index_refresh?: boolean
    acknowledge_read_only_diagnostics?: boolean
    acknowledge_router_changes?: boolean
  }) => post<LLDPCapabilityResult>(`/devices/${id}/capabilities/lldp`, request),
  distributeNeighbours: () => post<NeighbourResult>('/roaming/neighbours', {}),
  /** The most recent distribution, WITHOUT running one. `ran: false` means no
   *  cycle has completed since the controller started — not that nothing
   *  needed doing. */
  lastNeighbours: () =>
    get<{
      ran: boolean
      at?: number
      error?: string
      result?: NeighbourResult
      /** Devices whose distribution failed while the CYCLE itself succeeded.
       *  A run can complete with half the fleet unreachable, and the top-level
       *  error is empty in that case. */
      devices_failed?: number
    }>('/roaming/neighbours'),
  meshHealth: () => get<MeshHealthResult>('/site/mesh-health'),
  /** Reads no device: the site model, stored records and the last poll. */
  roamingStatus: () => get<RoamingStatusResult>('/site/roaming-status'),
  /** Reads no device: the stored capability record and the last poll's usteer reads. */
  steeringStatus: () => get<SteeringStatusResult>('/site/steering-status'),
  saveUplink: (u: Partial<Uplink> & { id?: number }) =>
    post<{ uplink: Uplink; note: string }>(
      u.id ? `/site/uplinks/${u.id}` : '/site/uplinks', u),
  deleteUplink: (id: number) =>
    del<{ deleted: number; note: string }>(`/site/uplinks/${id}`),
  focus: (id: number, seconds = 30) =>
    post<{ focused_for_seconds: number }>(`/devices/${id}/focus?seconds=${seconds}`),
  clients: (q: {
    limit?: number
    offset?: number
    presence?: string
    connection?: string
    band?: string
    scope?: string
    type?: string
    all?: boolean
    /** One client's own record, whatever page it would fall on. */
    mac?: string
  } = {}) => {
    const p = new URLSearchParams()
    if (q.limit != null) p.set('limit', String(q.limit))
    if (q.offset) p.set('offset', String(q.offset))
    if (q.presence) p.set('presence', q.presence)
    if (q.connection) p.set('connection', q.connection)
    if (q.band) p.set('band', q.band)
    if (q.scope) p.set('scope', q.scope)
    if (q.type) p.set('type', q.type)
    if (q.all) p.set('all', '1')
    if (q.mac) p.set('mac', q.mac)
    const qs = p.toString()
    return get<ClientPage>(`/clients${qs ? `?${qs}` : ''}`)
  },
  clientObservability: (mac: string, from: number, to: number) => {
    const q = new URLSearchParams({
      from: String(Math.trunc(from)),
      to: String(Math.trunc(to)),
    })
    return get<ClientObservability>(
      `/clients/${encodeURIComponent(mac)}/observability?${q}`,
    )
  },
  /** The signal matrix and sticky-client inference. Reads no router. */
  signalMatrix: (signal?: AbortSignal) => get<SignalMatrix>('/clients/signal', { signal }),
  /** Owner; audited. A stale `revision` is refused with 409 and changes nothing. */
  setStickyThreshold: (rssiDBm: number | null, dwellMin: number, revision: number) =>
    request<StickySetting & { changed: boolean }>('/clients/sticky-threshold', {
      method: 'PUT', body: JSON.stringify({ rssi_dbm: rssiDBm, dwell_min: dwellMin, revision }),
    }),
  adopt: (req: {
    host: string
    name?: string
    username: string
    /** Still required for the ubus sign-in even when SSH uses a key. */
    password: string
    /** Optional one-time SSH bootstrap credential; never persisted. */
    private_key?: string
    scheme?: 'http' | 'https'
    port?: number
    /** Additive capability selection. `role` is sent too so a mixed-version
     *  controller still has a deterministic legacy fallback. */
    functions?: DeviceFunction[]
    role?: DeviceRole
    /** Omitted means managed for mixed-version callers and servers. */
    management_mode?: ManagementMode
    acknowledge_router_changes: true
  }) => post<AdoptResult>('/devices/adopt', req),
  inspectDevice: (req: {
    host: string
    username: string
    password: string
    scheme?: 'http' | 'https'
    port?: number
  }) => post<InspectResult>('/devices/inspect', req),
  unadoptPreview: (id: number) => get<UnadoptPreview>(`/devices/${id}/unadopt`),
  unadopt: (
    id: number,
    req?: {
      username?: string
      password?: string
      private_key?: string
      force?: boolean
      lan_ipaddr?: string
      lan_netmask?: string
      lan_gateway?: string
    },
  ) => post<UnadoptResult>(`/devices/${id}/unadopt`, req ?? {}),
  site: () => get<Site>('/site'),
  setSiteName: (name: string) => post<{ name: string }>('/site/name', { name }),
  wlan: (id: number) => get<WLAN>(`/site/wlans/${id}`),
  saveWLAN: (w: Partial<WLAN> & { id?: number }) =>
    post<{ wlan: WLAN; problems: string[] }>(
      w.id ? `/site/wlans/${w.id}` : '/site/wlans', w),
  deleteWLAN: (id: number) => del<{ deleted: number; note: string }>(`/site/wlans/${id}`),
  mesh: (id: number) => get<Mesh>(`/site/meshes/${id}`),
  saveMesh: (m: Partial<Mesh> & { id?: number }) =>
    post<{ mesh: Mesh; problems: string[] }>(
      m.id ? `/site/meshes/${m.id}` : '/site/meshes', m),
  deleteMesh: (id: number) => del<{ deleted: number; note: string }>(`/site/meshes/${id}`),
  saveGroup: (g: Partial<APGroup> & { id?: number }) =>
    post<APGroup>(g.id ? `/site/groups/${g.id}` : '/site/groups', g),
  deleteGroup: (id: number) => del<{ deleted: number }>(`/site/groups/${id}`),
  saveNetwork: (n: Partial<SiteNetwork> & { id?: number }) =>
    post<SiteNetwork>(n.id ? `/site/networks/${n.id}` : '/site/networks', n),
  deleteNetwork: (id: number) => del<{ deleted: number }>(`/site/networks/${id}`),
  savePortRole: (role: PortRole) =>
    post<{ port_role: PortRole; note: string }>('/site/port-roles', role),
  saveZonePolicy: (name: string, forwardTo: string[]) =>
    post<SiteZonePolicy>(`/site/zones/${encodeURIComponent(name)}`, {
      forward_to: forwardTo,
    }),
  resetZonePolicy: (name: string) =>
    del<SiteZonePolicy>(`/site/zones/${encodeURIComponent(name)}`),
  policies: () => get<PolicyMaster>('/site/policies'),
  savePolicy: (policy: Omit<Policy, 'id'> & { id?: number }) => {
    const { id, ...body } = policy
    return post<Policy>(id ? `/site/policies/${id}` : '/site/policies', body)
  },
  deletePolicy: (id: number) =>
    del<{ deleted: number; note: string }>(`/site/policies/${id}`),
  savePolicySet: (policySet: { id?: number; name: string; members: string[] }) => {
    const { id, ...body } = policySet
    return post<{ policy_set: PolicySet; note: string }>(
      id ? `/site/policy-sets/${id}` : '/site/policy-sets', body,
    )
  },
  deletePolicySet: (id: number) =>
    del<{ deleted: number }>(`/site/policy-sets/${id}`),
  saveClientPolicy: (
    mac: string,
    changes: { blocked?: boolean; fixed_ip?: string; group?: string },
  ) => post<{ client: PolicyClient; note: string }>(
    `/clients/${encodeURIComponent(mac)}/policy`, changes,
  ),
  compilePolicyObjects: (
    objects: PolicyObjectTarget[],
    outcomes: PolicyObjectOutcome[],
  ) => post<ObjectCompileResult>('/site/object-manager/compile', { objects, outcomes }),
  setOverride: (deviceID: number, wlan_id: number, key: string, value: string) =>
    post<{ note: string }>(`/site/devices/${deviceID}/override`, { wlan_id, key, value }),
  preview: () => get<PreviewResult>('/site/preview'),
  applySite: (opts: {
    operation_id: string
    preview_token: string
    device_ids?: number[]
    acknowledge_traversal?: boolean
    acknowledge_driver_risk?: boolean
    acknowledge_cautions?: boolean
    acknowledge_partial_fleet?: boolean
  }) =>
    post<ApplyResult>('/site/apply', opts),
  applyOperation: (operationID: string) =>
    get<ApplyOperation>(`/site/apply/${encodeURIComponent(operationID)}`),

  topology: (at?: number, signal?: AbortSignal) =>
    get<TopologySnapshot>(`/topology${at == null ? '' : `?at=${Math.trunc(at)}`}`, { signal }),
  topologyHistory: (from: number, to: number, signal?: AbortSignal) => {
    const q = new URLSearchParams({
      from: String(Math.trunc(from)),
      to: String(Math.trunc(to)),
    })
    return get<TopologySnapshot>(`/topology/history?${q}`, { signal })
  },
  topologyLayout: (mode: TopologyLayoutMode) =>
    get<TopologyLayout>(`/topology/layout?mode=${mode}`),
  /** Rejects with ApiError 409 and a TopologyLayoutConflict body when `revision` is no longer the stored one. */
  saveTopologyLayout: (mode: TopologyLayoutMode, revision: number, positions: Record<string, { x: number; y: number }>) =>
    put<TopologyLayout>('/topology/layout', { mode, revision, positions }),
  setTopologyPin: (child_id: string, parent_id: string, parent_port: string) =>
    post<{ pin: TopologyPinRecord; changed: boolean }>('/topology/pins', { child_id, parent_id, parent_port }),
  /** `pinnedAt` is the pin's created_at as read: a pin re-pinned since is not removed (ApiError 409, pin_changed). */
  removeTopologyPin: (id: number, pinnedAt: number) =>
    del<{ removed: TopologyPinRecord }>(`/topology/pins/${id}?pinned_at=${Math.trunc(pinnedAt)}`),
  rack: (signal?: AbortSignal) => get<RackLayout>('/topology/rack', { signal }),
  /** The rack with the proposed cabling, worked out on this request only. */
  rackWithProposals: (signal?: AbortSignal) => get<RackLayoutWithProposals>('/topology/rack?proposals=1', { signal }),
  /** Rejects with ApiError 409 and a RackLayoutConflict body when `revision` is no longer the stored one, and 400
   *  (code rack_invalid or rack_device_not_adopted) for a rack the controller refuses. */
  saveRack: (revision: number, name: string, height_u: number, slots: RackSlotInput[]) =>
    put<{ layout: RackLayout; changed: boolean }>('/topology/rack', { revision, name, height_u, slots }),
  removeRack: (revision: number) =>
    del<{ layout: RackLayout; changed: boolean }>(`/topology/rack?revision=${Math.trunc(revision)}`),

  radios: () => get<RadiosResponse>('/radios'),
  wifiQuality: (deviceID: number, signal?: AbortSignal) =>
    get<WiFiQualityResponse>(`/wifi-quality?device_id=${Math.trunc(deviceID)}`, { signal }),
  scanRadio: (deviceID: number, radioKey: string, acknowledgeDisruption: boolean) =>
    post<{ scan: RadioScan; observations: RadioScanBSS[] }>(
      `/devices/${deviceID}/radios/${encodeURIComponent(radioKey)}/scan`,
      { acknowledge_disruption: acknowledgeDisruption },
    ),

  scanPlan: () => get<ScanPlan>('/discovery'),
  scan: (req?: { networks?: string[]; https?: boolean }) =>
    post<ScanResult>('/discovery/scan', req ?? {}),
  events: (opts: {
    limit?: number
    offset?: number
    scope?: 'general' | 'audit'
    before?: EventCursor | null
    category?: string
    severity?: string
  } = {}) => {
    const q = new URLSearchParams()
    q.set('limit', String(opts.limit ?? 100))
    if (opts.offset) q.set('offset', String(opts.offset))
    if (opts.scope) q.set('scope', opts.scope)
    if (opts.before) {
      q.set('before_ts', String(opts.before.ts))
      q.set('before_id', String(opts.before.id))
    }
    if (opts.category) q.set('category', opts.category)
    if (opts.severity) q.set('severity', opts.severity)
    return get<EventPage>(`/events?${q}`)
  },
  eventDetail: (id: number) => get<EventRow>(`/events/${id}`),
  routerReport: (from: number, to: number) => get<RouterReport>(`/reports/routers?from=${from}&to=${to}`),
  clientReport: (from: number, to: number) => get<ClientReport>(`/reports/clients?from=${from}&to=${to}`),
  roamReport: (from: number, to: number, client = '') =>
    get<RoamReport>(`/reports/roams?from=${from}&to=${to}${client ? `&client=${encodeURIComponent(client)}` : ''}`),
  /** `hourly` asks for hourly points over a range that would otherwise get 5-minute ones. */
  stats: (kind: string, deviceID: number, key: string, from: number, to: number, hourly = false) =>
    get<Series>(
      `/stats/${kind}?device_id=${deviceID}&key=${encodeURIComponent(key)}` +
        `&from=${from}&to=${to}${hourly ? '&resolution=1h' : ''}`,
    ),
}

// A successful write to desired state is announced, so the apply flow can drop
// the preview computed before it and show the apply bar (see stagedChanges.ts).
const desiredStateWrites = [
  'setSiteName', 'saveWLAN', 'deleteWLAN', 'saveMesh', 'deleteMesh', 'saveGroup', 'deleteGroup',
  'saveNetwork', 'deleteNetwork', 'saveZonePolicy', 'resetZonePolicy', 'savePolicy', 'deletePolicy',
  'savePolicySet', 'deletePolicySet', 'saveClientPolicy', 'setOverride', 'saveUplink', 'deleteUplink',
] as const
for (const name of desiredStateWrites) {
  const write = api[name] as (...args: unknown[]) => Promise<unknown>
  ;(api as Record<string, unknown>)[name] = async (...args: unknown[]) => {
    const result = await write(...args)
    notifyStaged()
    return result
  }
}

// Writes that change the device set or what a plan would do invalidate a held
// preview too, without showing the bar.
const fleetWrites = [
  'adopt', 'unadopt', 'confirmRestore', 'resumeRouterWrites', 'reprobe', 'refreshACL', 'renameDevice',
] as const
for (const name of fleetWrites) {
  const write = api[name] as (...args: unknown[]) => Promise<unknown>
  ;(api as Record<string, unknown>)[name] = async (...args: unknown[]) => {
    try {
      return await write(...args)
    } finally {
      // Even a partly failed un-adopt or restore may have changed the fleet.
      notifyInvalidated()
    }
  }
}

// The LLDP capability endpoint is a read for `diagnose` and every `plan_*` action; only install, configure and remove
// change the router, so only they invalidate a held preview.
{
  const write = api.changeLLDPCapability as (...args: unknown[]) => Promise<unknown>
  ;(api as Record<string, unknown>).changeLLDPCapability = async (...args: unknown[]) => {
    const action = (args[1] as { action?: string } | undefined)?.action
    try {
      return await write(...args)
    } finally {
      if (action === 'install' || action === 'configure' || action === 'remove') notifyInvalidated()
    }
  }
}
