import type { Dashboard, DashboardMetric, EventRow } from './api'
import { eventLabel } from './eventCondition'

/**
 * Rules the Full and Clean dashboards must agree on. Pure functions over the
 * Dashboard payload, so one screen cannot say "no WAN" while the other says
 * nothing is wrong.
 */

export type GatewayUplink = Dashboard['gateway_uplinks'][number]
type Uplinks = Dashboard['gateway_uplinks'] | undefined | null
export type DeviceCounts = Dashboard['devices']

/** Warning/error feed rows. `available` is false when the payload is null or
 *  absent (unavailable or an older controller) — never the same as empty.
 *  `invalid` counts rows whose severity is neither warning nor error. */
export function alertRows(payload: EventRow[] | null | undefined): {
  rows: EventRow[]
  invalid: number
  available: boolean
} {
  const all = payload ?? []
  const rows = all.filter((event) => event.Severity === 'warning' || event.Severity === 'error')
  return { rows, invalid: all.length - rows.length, available: payload != null }
}

/** Gateways with a fresh observation of no default route. Rows with an invalid
 *  management/function configuration and monitor-only routers are excluded:
 *  the former fail closed, the latter are never the site gateway. */
export function missingWAN(uplinks: Uplinks): GatewayUplink[] {
  return (uplinks ?? []).filter(
    (gateway) => !gateway.management_mode_error && !gateway.function_error &&
      gateway.management_mode !== 'monitor_only' && gateway.state === 'missing',
  )
}

/** Gateways whose stored management mode or function set is invalid. */
export function invalidGateways(uplinks: Uplinks): GatewayUplink[] {
  return (uplinks ?? []).filter(
    (gateway) => !!gateway.management_mode_error || !!gateway.function_error,
  )
}

/** The reasons behind invalidGateways, in row order, empty strings dropped. */
export function invalidGatewayReasons(gateways: GatewayUplink[]): string[] {
  return gateways.flatMap((gateway) =>
    [gateway.management_mode_error, gateway.function_error].filter((reason): reason is string => !!reason),
  )
}

/** Valid monitor-only routers: they contribute route evidence only. */
export function monitorOnlyUplinks(uplinks: Uplinks): GatewayUplink[] {
  return (uplinks ?? []).filter(
    (gateway) => !gateway.management_mode_error && !gateway.function_error &&
      gateway.management_mode === 'monitor_only',
  )
}

/** What "Devices on the LAN" leaves out, as phrases ("3 upstream"). */
export function lanExclusions(data: Pick<Dashboard, 'upstream_devices' | 'unscoped_devices'>): string[] {
  const elsewhere: string[] = []
  if (data.upstream_devices > 0) elsewhere.push(`${data.upstream_devices} upstream`)
  if (data.unscoped_devices > 0) elsewhere.push(`${data.unscoped_devices} unplaced`)
  return elsewhere
}

type Reading = Pick<DashboardMetric, 'value' | 'status' | 'meaning'>

/** Fixed-target ICMP result as text. A null value, or a metric flagged
 *  unavailable even when it carries a value, is unknown — never "no reply". */
export function reachability(metric: Partial<Reading> | null | undefined): 'reachable' | 'no-reply' | 'unknown' {
  const value = metric?.value
  if (value == null || metric?.status === 'unavailable') return 'unknown'
  return value > 0 ? 'reachable' : 'no-reply'
}

/** The Full route-path node's data-state. Looser than reachability(): it keys
 *  on value alone, so an unavailable-status metric that still carries a value
 *  keeps its value's state. Kept separate to preserve that behaviour. */
export function reachabilityDataState(metric: Partial<Reading> | null | undefined): 'unknown' | 'up' | 'missing' {
  const value = metric?.value
  return value == null ? 'unknown' : value > 0 ? 'up' : 'missing'
}

/** A reported count is usable only as a non-negative safe integer. */
export function validCount(value: number): boolean {
  return Number.isSafeInteger(value) && value >= 0
}

/** True when any state count (or the total) is invalid or the four states do
 *  not sum to the total — a distribution that must not be drawn or trusted. */
export function deviceStateMismatch(devices: DeviceCounts): boolean {
  const states = ['online', 'offline', 'pending', 'unknown'] as const
  const complete = validCount(devices.total) && states.every((state) => validCount(devices[state])) &&
    states.reduce((total, state) => total + devices[state], 0) === devices.total
  return !complete
}

/** Tone of the devices-online figure: good only when every device is online. */
export function deviceTone(devices: DeviceCounts): 'good' | 'critical' | undefined {
  return devices.online === devices.total && devices.total > 0
    ? 'good'
    : devices.offline > 0 ? 'critical' : undefined
}

/** A rate as bps/Kbps/Mbps/Gbps. Unit 'B/s' is bytes per second (×8). */
export function formatRate(value: number, unit?: string) {
  const bitsPerSecond = unit === 'B/s' ? value * 8 : value
  if (bitsPerSecond >= 1_000_000_000) return `${(bitsPerSecond / 1_000_000_000).toFixed(1)} Gbps`
  if (bitsPerSecond >= 1_000_000) return `${(bitsPerSecond / 1_000_000).toFixed(1)} Mbps`
  if (bitsPerSecond >= 1_000) return `${(bitsPerSecond / 1_000).toFixed(0)} Kbps`
  return `${bitsPerSecond.toFixed(0)} bps`
}

/** A WAN sample is usable only when finite and non-negative (loss ≤ 100). */
export function validWANValue(kind: string, value: number | null | undefined): value is number {
  return typeof value === 'number' && Number.isFinite(value) && value >= 0 &&
    (!kind.endsWith('loss_pct') || value <= 100)
}

/** One readable line for an event: its Detail.message when Detail is a
 *  non-array object with a non-empty string message, else the event label. */
export function eventText(event: EventRow): string {
  const detail = event.Detail
  if (detail && typeof detail === 'object' && !Array.isArray(detail)) {
    const message = (detail as Record<string, unknown>).message
    if (typeof message === 'string' && message !== '') return message
  }
  return eventLabel(event)
}
