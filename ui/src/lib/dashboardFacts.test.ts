import { describe, expect, it } from 'vitest'
import type { Dashboard, EventRow } from './api'
import {
  alertRows,
  deviceStateMismatch,
  deviceTone,
  eventText,
  formatRate,
  invalidGatewayReasons,
  invalidGateways,
  lanExclusions,
  missingWAN,
  monitorOnlyUplinks,
  reachability,
  reachabilityDataState,
  validWANValue,
} from './dashboardFacts'

type Uplink = Dashboard['gateway_uplinks'][number]
const uplink = (over: Partial<Uplink>): Uplink => ({ device_id: 1, name: 'gw', state: 'up', ...over })
const event = (ID: number, Severity: string) => ({ ID, Severity }) as EventRow

describe('gateway rules', () => {
  it('reports a missing WAN only for valid, managed gateways that fresh-observed no route', () => {
    const rows = [
      uplink({ device_id: 1, name: 'missing', state: 'missing' }),
      uplink({ device_id: 2, name: 'observer', state: 'missing', management_mode: 'monitor_only' }),
      uplink({ device_id: 3, name: 'bad-mode', state: 'missing', management_mode_error: 'unknown mode' }),
      uplink({ device_id: 4, name: 'bad-fn', state: 'missing', function_error: 'bad functions' }),
      uplink({ device_id: 5, name: 'up', state: 'up' }),
      uplink({ device_id: 6, name: 'unknown', state: 'unknown' }),
    ]
    expect(missingWAN(rows).map((row) => row.name)).toEqual(['missing'])
  })

  it('accepts an absent uplink list', () => {
    expect(missingWAN(undefined)).toEqual([])
    expect(invalidGateways(undefined)).toEqual([])
    expect(monitorOnlyUplinks(undefined)).toEqual([])
  })

  it('collects invalid gateways and every reason, in row order, without blanks', () => {
    const rows = [
      uplink({ device_id: 1, name: 'a', management_mode_error: 'mode', function_error: 'fn' }),
      uplink({ device_id: 2, name: 'fine' }),
      uplink({ device_id: 3, name: 'b', function_error: 'only fn', management_mode_error: '' }),
    ]
    const invalid = invalidGateways(rows)
    expect(invalid.map((row) => row.name)).toEqual(['a', 'b'])
    expect(invalidGatewayReasons(invalid)).toEqual(['mode', 'fn', 'only fn'])
  })

  it('lists monitor-only routers only when their configuration is valid', () => {
    const rows = [
      uplink({ device_id: 1, name: 'ok', management_mode: 'monitor_only' }),
      uplink({ device_id: 2, name: 'broken', management_mode: 'monitor_only', function_error: 'bad' }),
      uplink({ device_id: 3, name: 'managed', management_mode: 'managed' }),
    ]
    expect(monitorOnlyUplinks(rows).map((row) => row.name)).toEqual(['ok'])
  })
})

describe('alertRows', () => {
  it('distinguishes an unavailable feed from an empty one', () => {
    expect(alertRows(null)).toEqual({ rows: [], invalid: 0, available: false })
    expect(alertRows(undefined).available).toBe(false)
    expect(alertRows([])).toEqual({ rows: [], invalid: 0, available: true })
  })

  it('keeps warning and error rows and counts the rest as invalid', () => {
    const result = alertRows([event(1, 'warning'), event(2, 'info'), event(3, 'error'), event(4, 'Warning')])
    expect(result.rows.map((row) => row.ID)).toEqual([1, 3])
    expect(result.invalid).toBe(2)
    expect(result.available).toBe(true)
  })
})

describe('reachability', () => {
  const metric = (value: number | null, status: 'fresh' | 'last_observed' | 'unavailable' = 'fresh') => ({ value, status, meaning: '' })

  it('is unknown without a value and never "no reply"', () => {
    expect(reachability(metric(null))).toBe('unknown')
    expect(reachability(undefined)).toBe('unknown')
  })

  it('is unknown when the metric is unavailable even if it carries a value', () => {
    expect(reachability(metric(1, 'unavailable'))).toBe('unknown')
    expect(reachability(metric(0, 'unavailable'))).toBe('unknown')
  })

  it('separates a zero reading (no reply) from a positive one', () => {
    expect(reachability(metric(0))).toBe('no-reply')
    expect(reachability(metric(1))).toBe('reachable')
    expect(reachability(metric(1, 'last_observed'))).toBe('reachable')
  })

  it('keeps the looser data-state rule: an unavailable metric with a value keeps the value state', () => {
    expect(reachabilityDataState(metric(null))).toBe('unknown')
    expect(reachabilityDataState(metric(1, 'unavailable'))).toBe('up')
    expect(reachabilityDataState(metric(0, 'unavailable'))).toBe('missing')
  })
})

describe('device facts', () => {
  const counts = (over: Partial<Dashboard['devices']>): Dashboard['devices'] =>
    ({ total: 4, online: 4, offline: 0, pending: 0, unknown: 0, ...over })

  it('is good only when every device is online and there is at least one', () => {
    expect(deviceTone(counts({}))).toBe('good')
    expect(deviceTone(counts({ total: 0, online: 0 }))).toBeUndefined()
  })

  it('is critical with any offline device, neutral for pending/unknown only', () => {
    expect(deviceTone(counts({ online: 3, offline: 1 }))).toBe('critical')
    expect(deviceTone(counts({ online: 3, pending: 1 }))).toBeUndefined()
    expect(deviceTone(counts({ online: 3, unknown: 1 }))).toBeUndefined()
  })

  it('flags state counts that do not add up to the total', () => {
    expect(deviceStateMismatch(counts({}))).toBe(false)
    expect(deviceStateMismatch(counts({ total: 0, online: 0 }))).toBe(false)
    expect(deviceStateMismatch(counts({ online: 2 }))).toBe(true)
    expect(deviceStateMismatch(counts({ online: 5, offline: -1 }))).toBe(true)
    expect(deviceStateMismatch(counts({ online: Number.NaN }))).toBe(true)
    expect(deviceStateMismatch(counts({ total: 3.5, online: 3.5 }))).toBe(true)
  })

  it('names only the non-zero LAN exclusions', () => {
    expect(lanExclusions({ upstream_devices: 0, unscoped_devices: 0 })).toEqual([])
    expect(lanExclusions({ upstream_devices: 3, unscoped_devices: 0 })).toEqual(['3 upstream'])
    expect(lanExclusions({ upstream_devices: 3, unscoped_devices: 2 })).toEqual(['3 upstream', '2 unplaced'])
  })
})

describe('WAN formatting and validity', () => {
  it('converts bytes per second to bits per second and picks the unit', () => {
    expect(formatRate(125, 'B/s')).toBe('1 Kbps')
    expect(formatRate(1_250_000, 'B/s')).toBe('10.0 Mbps')
    expect(formatRate(250_000_000, 'B/s')).toBe('2.0 Gbps')
    expect(formatRate(999, 'bps')).toBe('999 bps')
    expect(formatRate(1_500_000)).toBe('1.5 Mbps')
    expect(formatRate(0, 'B/s')).toBe('0 bps')
  })

  it('accepts only finite, non-negative samples, and loss only up to 100', () => {
    expect(validWANValue('download_bps', 0)).toBe(true)
    expect(validWANValue('download_bps', 12.5)).toBe(true)
    expect(validWANValue('download_bps', null)).toBe(false)
    expect(validWANValue('download_bps', undefined)).toBe(false)
    expect(validWANValue('download_bps', -1)).toBe(false)
    expect(validWANValue('download_bps', Number.NaN)).toBe(false)
    expect(validWANValue('download_bps', Number.POSITIVE_INFINITY)).toBe(false)
    expect(validWANValue('loss_pct', 100)).toBe(true)
    expect(validWANValue('loss_pct', 100.1)).toBe(false)
    expect(validWANValue('download_bps', 100.1)).toBe(true)
  })
})

describe('eventText', () => {
  const row = (over: Partial<EventRow>) => ({ ID: 1, Event: 'demo.wan_latency', Detail: null, ...over }) as EventRow

  it('prefers a non-empty string Detail.message', () => {
    expect(eventText(row({ Detail: { message: 'Brief latency increase.' } }))).toBe('Brief latency increase.')
  })

  it('falls back to the event label for any other Detail', () => {
    for (const Detail of [null, undefined, 'text', 7, [], [{ message: 'x' }], {}, { message: '' }, { message: 5 }]) {
      expect(eventText(row({ Detail }))).toBe('demo.wan_latency')
    }
  })

  it('keeps the readable IPv6 router-advertisement wording when there is no message', () => {
    expect(eventText(row({ Event: 'openwrt.ipv6_ra_no_default_route', Detail: { occurrences: 2 } })))
      .toBe('IPv6 router advertisements have no usable default route')
  })
})
