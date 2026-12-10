import { describe, expect, it } from 'vitest'
import { attention, weightOf } from './dashboardAttention'
import type { Attention } from './dashboardAttention'
import { alertResponse, dashboard, device, feedEvent as storedEvent, incident, rule } from './dashboardTestData'
import type { EventRow } from './api'

const now = Date.now()
const feedEvent = (...args: Parameters<typeof storedEvent>) => ({ ...storedEvent(...args), TS: now / 1000 })
const list = (over: Partial<Parameters<typeof attention>[0]> = {}): Attention => attention({
  data: dashboard(), devices: [device(1)], devicesLoaded: true, alerts: alertResponse(), alertsFailed: false, now, ...over,
})
const texts = (result: Attention) => result.items.map((item) => item.text)

describe('attention', () => {
  it('folds standalone offline incidents into the inventory row without hiding other device problems', () => {
    const result = list({
      devices: [device(1, { status: 'offline' })],
      alerts: alertResponse({ incidents: [incident(1, 99)], counts: { open_incidents: 1 } }),
      data: dashboard({ recent_alert_events: [
        { ...feedEvent(1, 'warning', 'device.unreachable'), DeviceID: 1 },
        { ...feedEvent(2, 'warning', 'device.unreachable'), DeviceID: 2 },
        { ...feedEvent(3, 'warning', 'device.firmware_changed'), DeviceID: 1 },
      ] }),
    })
    expect(result.items.map((item) => item.key)).toEqual(['offline:1', 'event:2', 'event:3'])
    expect(result.count).toBe(3)
  })
  it('is empty and complete only when every source was read and nothing is wrong', () => {
    const result = list()
    expect(result.items).toEqual([])
    expect(result.count).toBe(0)
    expect(result.incomplete).toBe(false)
    expect(result.evaluation).toBe('fresh')
  })

  it('is a lower bound, naming the source, while the alert rules have not answered or have failed', () => {
    expect(list({ alerts: null })).toMatchObject({ count: 0, incomplete: true, unavailable: ['alert rules'] })
    const failed = list({ alerts: null, alertsFailed: true, devices: [device(1, { status: 'offline', name: 'lonely' })] })
    expect(failed).toMatchObject({ count: 1, incomplete: true, unavailable: ['alert rules'] })
  })

  it('keeps the last good rules listed but incomplete when a later refresh fails', () => {
    const result = list({ alerts: alertResponse({ rules: [rule(1, 'firing', 'wan down')] }), alertsFailed: true })
    expect(texts(result)).toEqual(['Alert rule “wan down” is firing'])
    expect(result).toMatchObject({ count: 1, incomplete: true, unavailable: ['alert rules'] })
  })

  it('names where and when a below-plan rule was measured, not a device, in its row and in what the headline names', () => {
    const observed = new Date(new Date().getFullYear(), 10, 21, 9, 5).getTime() / 1000
    const speed = { ...rule(4, 'firing', 'Internet below plan'), condition: 'speed_below_plan' as const, device_id: 0, observed_at: observed }
    const open = { ...incident(9, 5), rule_name: 'Slow line', condition: 'speed_below_plan' as const, device_id: 0, device_name: '' }
    const result = list({ alerts: alertResponse({ rules: [speed], incidents: [open] }), devices: [device(1)] })
    expect(texts(result)).toEqual([
      'Alert rule “Internet below plan” is firing, measured from the controller host, test of 21 Nov, 09:05',
      'Open incident “Slow line”, measured from the controller host',
    ])
    expect(result.items.map((item) => item.subject)).toEqual([
      'Internet below plan, measured from the controller host, test of 21 Nov, 09:05',
      'Slow line, measured from the controller host',
    ])
    expect(result.items.every((item) => item.device === undefined)).toBe(true)
  })

  it('says an open below-plan incident whose rule has no current evidence is awaiting it, with the rule’s next step', () => {
    const reason = 'No internet plan is set. Set one in Settings → Site, then run a new speed test'
    const waiting = { ...rule(5, 'unknown', 'Slow line'), condition: 'speed_below_plan' as const, device_id: 0, reason }
    const open = { ...incident(9, 5), rule_name: 'Slow line', condition: 'speed_below_plan' as const, device_id: 0, device_name: '' }
    const result = list({ alerts: alertResponse({ rules: [waiting], incidents: [open] }), devices: [device(1)] })
    expect(texts(result)).toEqual([`Open incident “Slow line”, measured from the controller host, awaiting evidence. ${reason}`])
    expect(result.items[0].subject).toBe('Slow line, measured from the controller host, awaiting evidence')
  })

  it('is incomplete when the device inventory has not loaded', () => {
    expect(list({ devices: [], devicesLoaded: false })).toMatchObject({ count: 0, incomplete: true, unavailable: ['device inventory'] })
  })

  it('names the feed when recent_alert_events is unavailable, and calls unrecognised severities partial rather than clean', () => {
    expect(list({ data: dashboard({ recent_alert_events: null }) }).unavailable).toEqual(['warning/error feed'])
    const partial = list({ data: dashboard({ recent_alert_events: [feedEvent(1, 'notice')] }) })
    expect(partial.unavailable).toEqual(['warning/error feed (partial)'])
    expect(partial.items).toEqual([])
  })

  it('names offline devices from the inventory, or counts them from the summary when it is not loaded', () => {
    const data = dashboard({ devices: { total: 3, online: 1, offline: 2, pending: 0, paused: 0, unknown: 0 } })
    const named = list({
      data,
      devices: [device(1), device(2, { name: 'attic-ap', status: 'offline' }), device(3, { name: 'shed-ap', status: 'offline' })],
    })
    expect(texts(named)).toEqual(['attic-ap is offline', 'shed-ap is offline'])
    expect(named.items.map((item) => item.deviceID)).toEqual([2, 3])
    expect(named.count).toBe(2)

    const counted = list({ data, devices: [], devicesLoaded: false })
    expect(texts(counted)).toEqual(['2 devices offline'])
    expect(counted.count).toBe(2)
  })

  it('counts each named problem once: a firing rule with its incident, and a gateway and inventory error on one device', () => {
    const result = list({
      alerts: alertResponse({
        rules: [rule(1, 'firing', 'gateway offline'), rule(2, 'clear'), rule(3, 'pending')],
        incidents: [incident(10, 1), incident(11, 99), incident(12, 1, 'resolved')],
      }),
      data: dashboard({
        gateway_uplinks: [
          { device_id: 7, name: 'router', state: 'up', management_mode_error: 'mode conflict' },
          { device_id: 8, name: 'no-wan', state: 'missing' },
        ],
        recent_alert_events: [feedEvent(1, 'warning', 'disk.low'), feedEvent(2, 'error', 'poll.failed')],
      }),
      devices: [device(1), device(7, { name: 'router', management_mode_error: 'mode conflict' }), device(5, { name: 'dead', status: 'offline' })],
    })
    // missing WAN, firing rule, incident of unlisted rule 99, offline device, config(7), 2 feed rows
    expect(result.count).toBe(7)
    expect(texts(result)).toEqual([
      'no-wan: no active WAN route',
      'Alert rule “gateway offline” is firing',
      'Open incident “rule-99” on device-1',
      'dead is offline',
      'router: invalid management configuration (mode conflict)',
      'disk.low',
      'poll.failed',
    ])
    expect(result.items.map((item) => item.group)).toEqual(['devices', 'alerts', 'alerts', 'devices', 'devices', 'logs', 'logs'])
    expect(result.items.at(-1)).toMatchObject({ status: 'error', tone: 'critical' })
  })

  it('unions the reasons of a gateway row and an inventory row for one device', () => {
    const result = list({
      data: dashboard({ gateway_uplinks: [{ device_id: 7, name: 'gw-row', state: 'up', function_error: 'unknown function' }] }),
      devices: [device(7, { name: 'router', management_mode_error: 'mode conflict' })],
    })
    expect(texts(result)).toEqual(['router: invalid management configuration (mode conflict; unknown function)'])
  })

  it('counts open incidents the server did not list, so a truncated history is never an all-clear', () => {
    const result = list({ alerts: alertResponse({ incidents: [incident(1, 1, 'resolved')], counts: { open_incidents: 1 } }) })
    expect(texts(result)).toEqual(['1 more open incident not in the newest 100 shown; urgency not known'])
    expect(result.count).toBe(1)
  })

  it('does not count a firing rule twice when its open incident is older than the newest 100', () => {
    const result = list({ alerts: alertResponse({ rules: [rule(1, 'firing', 'wan down', 'warning')], incidents: [], counts: { open_incidents: 2 } }) })
    // One open incident belongs to the firing rule; only the other is unlisted.
    expect(result.items.map((item) => [item.kind, item.status, item.weight])).toEqual([['rule', 'firing, warning', 1], ['incident-count', 'open', 1]])
    expect(result.count).toBe(2)
  })

  it('adds nothing for the server count when every open incident is already listed', () => {
    const result = list({ alerts: alertResponse({ incidents: [incident(1, 9)], counts: { open_incidents: 1 } }) })
    expect(texts(result)).toEqual(['Open incident “rule-9” on device-1'])
    expect(result.count).toBe(1)
  })

  it('weighs a summary row by what it stands for, so the count and the group sums add up', () => {
    const result = list({
      alerts: alertResponse({ counts: { open_incidents: 5 } }),
      data: dashboard({ devices: { total: 3, online: 1, offline: 2, pending: 0, paused: 0, unknown: 0 } }),
      devices: [],
      devicesLoaded: false,
    })
    expect(result.items).toHaveLength(2)
    expect(result.count).toBe(7)
    expect(weightOf(result.items.filter((item) => item.group === 'alerts'))).toBe(5)
    expect(weightOf(result.items.filter((item) => item.group === 'devices'))).toBe(2)
  })

  it('reports rule evaluation that never ran or is older than three minutes, without dropping the rules', () => {
    expect(list({ alerts: alertResponse({ evaluated_at: null }) }).evaluation).toBe('never')
    const stale = list({ alerts: alertResponse({ evaluated_at: now / 1000 - 600, rules: [rule(1, 'firing', 'wan down')] }) })
    expect(stale.evaluation).toBe('stale')
    expect(texts(stale)).toEqual(['Alert rule “wan down” is firing'])
    expect(list({ alerts: null }).evaluation).toBe('unknown')
  })

  describe('log events', () => {
    const logEvent = (over: Record<string, unknown>) => ({ ...feedEvent(1, 'warning', 'demo.wan_latency'), ...over }) as EventRow
    const only = (event: EventRow, devices = [device(1)]) =>
      list({ data: dashboard({ recent_alert_events: [event] }), devices }).items[0]

    it('reads the Detail message and names the device the event came from', () => {
      const item = only(logEvent({ Detail: { message: 'Brief latency increase.' }, DeviceID: 2, TS: now / 1000 }),
        [device(1), device(2, { name: 'attic-ap' })])
      expect(item).toMatchObject({ text: 'Brief latency increase.', status: 'warning', device: 'attic-ap', at: now / 1000, group: 'logs' })
    })

    it('falls back to the event label, with no device, when Detail has no usable message', () => {
      for (const Detail of [null, [], { message: '' }, { message: 5 }, 'text']) {
        const item = only(logEvent({ Detail, DeviceID: 99 }))
        expect(item.text).toBe('demo.wan_latency')
        expect(item.device).toBeUndefined()
      }
    })

    it('words the IPv6 router-advertisement condition and carries its occurrence count', () => {
      const item = only(logEvent({ Event: 'openwrt.ipv6_ra_no_default_route', Detail: { occurrences: 3 } }))
      expect(item).toMatchObject({ text: 'IPv6 router advertisements have no usable default route', occurrences: 3 })
    })
  })
})
