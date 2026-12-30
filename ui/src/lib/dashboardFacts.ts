import type { Dashboard, DashboardMetric, EventRow } from './api'
import { eventLabel } from './eventCondition'
import { decimal } from './format'

/**
 * Rules the dashboard's headline, attention list and sections share. Pure
 * functions over the Dashboard payload, so one part of the page cannot say
 * "no WAN" while another says nothing is wrong.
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
  if (data.upstream_devices > 0) elsewhere.push(`${decimal(data.upstream_devices)} upstream`)
  if (data.unscoped_devices > 0) elsewhere.push(`${decimal(data.unscoped_devices)} unplaced`)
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

/** A reported count is usable only as a non-negative safe integer. */
export function validCount(value: number): boolean {
  return Number.isSafeInteger(value) && value >= 0
}

/** The client count is usable when the controller read it and it is a valid count. A payload without the flag is
 *  taken as read: only an explicit false means the read failed. */
export function clientCountKnown(data: Pick<Dashboard, 'active_devices'> & { scoped_counts_known?: boolean }): boolean {
  return data.scoped_counts_known !== false && validCount(data.active_devices)
}

/** True when any state count (or the total) is invalid or the five states do
 *  not sum to the total — a distribution that must not be drawn or trusted. */
export function deviceStateMismatch(devices: DeviceCounts): boolean {
  const states = ['online', 'offline', 'pending', 'paused', 'unknown'] as const
  const complete = validCount(devices.total) && states.every((state) => validCount(devices[state])) &&
    states.reduce((total, state) => total + devices[state], 0) === devices.total
  return !complete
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
