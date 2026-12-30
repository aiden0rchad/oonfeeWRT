import { describe, expect, it } from 'vitest'
import { headline } from './dashboardHeadline'
import type { Headline } from './dashboardHeadline'
import { alertResponse, dashboard, device, feedEvent as storedEvent, incident, metric, rule, withWAN } from './dashboardTestData'

// A fixed clock, so "Last reply 14:05" does not depend on when the test runs.
const now = new Date(2026, 10, 15, 14, 30, 0).getTime()
const at = (hours: number, minutes: number) => new Date(2026, 10, 15, hours, minutes, 0).getTime()
const feedEvent = (...args: Parameters<typeof storedEvent>) => ({ ...storedEvent(...args), TS: now / 1000 })

const line = (over: Partial<Parameters<typeof headline>[0]> = {}): Headline => headline({
  data: dashboard(), devices: [device(1)], devicesLoaded: true,
  alerts: alertResponse({ evaluated_at: now / 1000 }), alertsFailed: false, now, ...over,
})
const offlineData = (offline: number, total = 6) =>
  dashboard({ devices: { total, online: total - offline, offline, pending: 0, paused: 0, unknown: 0 } })

describe('current dashboard evidence', () => {
  it('leaves warnings older than 24 hours out of the headline and attention list', () => {
    const old = { ...feedEvent(1, 'warning'), TS: now / 1000 - 90 * 86400 }
    expect(line({ data: dashboard({ recent_alert_events: [old], recent_events: [old] }) }))
      .toMatchObject({ rule: 6, attention: { count: 0, items: [] } })
    const boundary = { ...old, TS: now / 1000 - 86400 }
    expect(line({ data: dashboard({ recent_alert_events: [boundary] }) }).rule).toBe(7)
    expect(line({ data: dashboard({ recent_alert_events: [{ ...boundary, TS: boundary.TS - 1 }] }) }).rule).toBe(6)
  })

  it('withholds the clean headline for devices that have never been polled', () => {
    const data = dashboard({ devices: { total: 3, online: 1, offline: 0, pending: 0, paused: 0, unknown: 2 } })
    expect(line({ data, devices: [device(1), device(2, { status: 'unknown' }), device(3, { status: 'unknown' })] }))
      .toMatchObject({ rule: 7, gates: ['2 devices have not been polled yet.'] })
  })

  it('reports a stale failed ping as past evidence and lets current offline devices take priority', () => {
    const data = withWAN({ reachable: metric({ value: 0, status: 'last_observed', as_of: at(9, 0) }) })
    expect(line({ data })).toMatchObject({
      rule: 7, gates: ['The last internet check, at 09:00, got no reply; nothing measured since.'],
    })
    const offline = line({ data: { ...data, devices: offlineData(1).devices }, devices: [device(1, { status: 'offline' })] })
    expect(offline.rule).toBe(3)
    expect(offline.facts?.find((fact) => fact.key === 'internet')?.text).toBe('internet reachability not current')
  })

  it('counts one offline device once across its rule, incident and unreachable event', () => {
    const result = line({
      data: { ...offlineData(1), recent_alert_events: [{ ...feedEvent(1, 'warning', 'device.unreachable'), DeviceID: 1 }] },
      devices: [device(1, { status: 'offline' })],
      alerts: alertResponse({ evaluated_at: now / 1000, rules: [rule(7, 'firing')], incidents: [incident(1, 7)], counts: { open_incidents: 1 } }),
    })
    expect(result).toMatchObject({ rule: 3, more: null, attention: { count: 1 } })
    expect(result.attention.items.map((item) => item.key)).toEqual(['offline:1'])
  })
})

describe('headline rules, first match wins', () => {
  it('rule 1, gateway_uplinks via missingWAN: names the gateway with a fresh observation of no default route', () => {
    const result = line({ data: dashboard({ gateway_uplinks: [{ device_id: 1, name: 'Studio gateway', state: 'missing' }] }) })
    expect(result).toMatchObject({ rule: 1, sentence: 'Studio gateway has no internet route.', tone: 'critical' })
    expect(result.note).toMatch(/clients may have no internet access/)
  })

  it('rule 1, gateway_uplinks: counts several gateways and ignores monitor-only, invalid and unknown rows', () => {
    const several = line({ data: dashboard({ gateway_uplinks: [
      { device_id: 1, name: 'A', state: 'missing' }, { device_id: 2, name: 'B', state: 'missing' },
    ] }) })
    expect(several.sentence).toBe('2 gateways have no internet route.')
    const none = line({ data: dashboard({ gateway_uplinks: [
      { device_id: 1, name: 'A', state: 'unknown' },
      { device_id: 2, name: 'B', state: 'missing', management_mode: 'monitor_only' },
    ] }) })
    expect(none.rule).toBe(6)
  })

  it('rule 2, wan.metrics.reachable via reachability: prints the last reply only when the window holds one', () => {
    const result = line({ data: withWAN({ reachable: metric({ value: 0, points: [
      { ts: at(13, 55), value: 1 }, { ts: at(14, 5), value: 1 }, { ts: at(14, 10), value: 0 }, { ts: at(14, 15), value: null },
    ] }) }) })
    expect(result).toMatchObject({ rule: 2, sentence: 'The internet is not answering. Last reply 14:05.', tone: 'critical' })
  })

  it('rule 2, wan.metrics.reachable: without a reply in the window it says since when none was observed, not when the last one was', () => {
    const result = line({ data: withWAN({ reachable: metric({ value: 0, points: [
      { ts: at(8, 5), value: null }, { ts: at(8, 10), value: 0 }, { ts: at(8, 15), value: 0 },
    ] }) }) })
    expect(result.sentence).toBe('The internet is not answering. No reply observed since 08:10.')
    expect(line({ data: withWAN({ reachable: metric({ value: 0 }) }) }).sentence).toBe('The internet is not answering.')
  })

  it('rule 2, wan.metrics.reachable: an unknown or unavailable reading is never "not answering"', () => {
    expect(line({ data: withWAN({ reachable: metric({ value: null }) }) }).rule).toBe(7)
    expect(line({ data: withWAN({ reachable: metric({ value: 0, status: 'unavailable' }) }) }).rule).toBe(7)
  })

  it('rule 3, devices.offline with names from the device list: one device is named', () => {
    const result = line({
      data: offlineData(1),
      devices: [device(1), device(4, { name: 'Lab switch', status: 'offline' })],
    })
    expect(result).toMatchObject({ rule: 3, sentence: 'Lab switch is offline.', tone: 'critical' })
  })

  it('rule 3, devices.offline: several devices are counted against the total, also before the list has loaded', () => {
    const loaded = line({
      data: offlineData(2),
      devices: [device(1), device(2, { status: 'offline' }), device(3, { status: 'offline' })],
    })
    expect(loaded.sentence).toBe('2 of 6 devices are offline.')
    const summaryOnly = line({ data: offlineData(1), devices: [], devicesLoaded: false })
    expect(summaryOnly.sentence).toBe('1 of 6 devices is offline.')
  })

  it('rule 4, api.alerts: names the most urgent firing rule or open incident, in its urgency colour', () => {
    const result = line({
      alerts: alertResponse({ evaluated_at: now / 1000, rules: [{ ...rule(1, 'firing', 'High WAN latency', 'warning'), device_id: 1 }] }),
      devices: [device(1, { name: 'Studio gateway' })],
    })
    expect(result).toMatchObject({ rule: 4, sentence: 'Warning: High WAN latency on Studio gateway.', tone: 'warning' })
    // A critical incident outranks an info rule listed before it.
    const mixed = line({ alerts: alertResponse({ evaluated_at: now / 1000, rules: [rule(1, 'firing', 'Memory', 'info')], incidents: [incident(2, 9, 'firing', 'critical')] }) })
    expect(mixed).toMatchObject({ rule: 4, sentence: 'Critical: rule-9 on device-1.', tone: 'critical' })
    const info = line({ alerts: alertResponse({ evaluated_at: now / 1000, rules: [rule(1, 'firing', 'Memory', 'info')] }) })
    expect(info).toMatchObject({ rule: 4, tone: 'accent' })
  })

  it('rule 4, api.alerts: an open incident, and incidents the server only counted, also match', () => {
    const open = line({ alerts: alertResponse({ evaluated_at: now / 1000, incidents: [incident(1, 9)] }) })
    expect(open).toMatchObject({ rule: 4, sentence: 'Critical: rule-9 on device-1.' })
    const counted = line({ alerts: alertResponse({ evaluated_at: now / 1000, counts: { open_incidents: 3 } }) })
    expect(counted).toMatchObject({ rule: 4, sentence: '3 incidents are open; urgency not known.', tone: 'critical' })
  })

  it('rule 5, invalidGateways and management_mode_error: says writes are blocked', () => {
    const gateway = line({
      data: dashboard({ gateway_uplinks: [
        { device_id: 1, name: 'Studio gateway', state: 'missing', management_mode_error: 'unsupported mode' },
      ] }),
      devices: [device(1, { name: 'Studio gateway' })],
    })
    expect(gateway).toMatchObject({
      rule: 5, sentence: 'Studio gateway’s configuration is invalid; writes are blocked.', tone: 'critical',
    })
    const inventory = line({ devices: [device(1), device(2, { management_mode_error: 'a' }), device(3, { management_mode_error: 'b' })] })
    expect(inventory.sentence).toBe('2 devices have an invalid configuration; writes are blocked.')
  })

  it('rule 6, wan.metrics.reachable, devices totals, api.alerts evaluated_at, recent_alert_events and the device inventory: every gate holds, no problems detected, with no dot and the three facts', () => {
    const result = line()
    expect(result).toMatchObject({ rule: 6, sentence: 'No problems detected in current checks.', tone: null, gates: [], more: null })
    expect(result.facts?.map((fact) => [fact.target, fact.text])).toEqual([
      ['devices', '3 devices online'],
      ['clients', '9 clients, 5 on Wi-Fi'],
      ['statistics', 'internet answering in 12.3\u00a0ms'],
    ])
  })

  it('rule 7, wan.metrics.reachable, api.alerts and recent_alert_events: a failed gate says nothing wrong in what could be checked, or the warnings that remain', () => {
    const unchecked = line({ alerts: null, alertsFailed: true })
    expect(unchecked).toMatchObject({
      rule: 7, sentence: 'Nothing wrong in what could be checked.', tone: 'warning',
      gates: ['Alert rules could not be checked.'], facts: null,
    })
    const warnings = line({ data: dashboard({ recent_alert_events: [feedEvent(1, 'warning')] }) })
    expect(warnings).toMatchObject({
      rule: 7, sentence: 'Recent warnings need review.', tone: 'warning', more: '1 recent warning is listed below', gates: [],
    })
    const mixed = line({ data: dashboard({ recent_alert_events: [feedEvent(1, 'warning'), feedEvent(2, 'error'), feedEvent(3, 'error')] }) })
    expect(mixed).toMatchObject({
      sentence: 'Recent warnings and errors need review.', more: '1 recent warning and 2 recent errors are listed below',
    })
  })

  it('applies the rules in order: no route beats no reply beats offline beats a firing rule beats an invalid configuration', () => {
    const everything = {
      data: {
        ...withWAN({ reachable: metric({ value: 0 }) }),
        devices: { total: 3, online: 2, offline: 1, pending: 0, paused: 0, unknown: 0 },
        gateway_uplinks: [{ device_id: 8, name: 'no-wan', state: 'missing' as const }],
      },
      devices: [device(1), device(2, { name: 'attic-ap', status: 'offline' as const }), device(3, { management_mode_error: 'bad' })],
      alerts: alertResponse({ evaluated_at: now / 1000, rules: [rule(1, 'firing', 'wan down')] }),
    }
    expect(line(everything).rule).toBe(1)
    const noGateway = { ...everything, data: { ...everything.data, gateway_uplinks: [] } }
    expect(line(noGateway).rule).toBe(2)
    const answering = { ...noGateway, data: { ...noGateway.data, wan: dashboard().wan } }
    expect(line(answering).rule).toBe(3)
    const online = {
      ...answering,
      data: { ...answering.data, devices: { total: 3, online: 3, offline: 0, pending: 0, paused: 0, unknown: 0 } },
      devices: [device(1), device(3, { management_mode_error: 'bad' })],
    }
    expect(line(online).rule).toBe(4)
    expect(line({ ...online, alerts: alertResponse({ evaluated_at: now / 1000 }) }).rule).toBe(5)
  })
})

describe('gates of rule 6: a successful response is not proof of health', () => {
  const gate = (over: Partial<Parameters<typeof headline>[0]>) => {
    const result = line(over)
    expect(result.rule).toBe(7)
    expect(result.sentence).not.toMatch(/No problems/)
    return result.gates
  }

  it('wan.metrics.reachable must be fresh, not last observed', () => {
    expect(gate({ data: withWAN({ reachable: metric({ value: 1, status: 'last_observed', as_of: at(14, 2) }) }) }))
      .toEqual(['Internet reachability was last observed 14:02.'])
  })

  it('wan.metrics.reachable must carry a usable value', () => {
    // The metric's meaning describes the figure; it is not the reason one is missing, and the API ends it with a
    // full stop. A new install read "…is unknown: ICMP reachability from the selected gateway to 1.1.1.1 (1
    // reachable, 0 unreachable).." here.
    const described = metric({ value: null, meaning: 'ICMP reachability from the selected gateway to 1.1.1.1 (1 reachable, 0 unreachable).' })
    expect(gate({ data: withWAN({ reachable: described }) }))
      .toEqual(['Internet reachability is unknown: gw has no current ping result for 1.1.1.1.'])
    const unselected = withWAN({ reachable: described })
    expect(gate({ data: { ...unselected, wan: { ...unselected.wan, gateway: null } } }))
      .toEqual(['Internet reachability is unknown: no managed gateway could be selected to ping from.'])
    const base = dashboard()
    expect(gate({ data: { ...base, wan: { ...base.wan, metrics: null } } as never }))
      .toEqual(['Internet reachability is unknown: no fixed-target ping evidence.'])
  })

  it('the device totals must be consistent', () => {
    expect(gate({ data: dashboard({ devices: { total: 4, online: 2, offline: 0, pending: 0, paused: 0, unknown: 0 } }) }))
      .toEqual(['The reported device counts do not match the inventory total.'])
  })

  it('a paused device counts toward the total and is named, not treated as a problem', () => {
    const result = line({ data: dashboard({ devices: { total: 3, online: 2, offline: 0, pending: 0, paused: 1, unknown: 0 } }) })
    expect(result.rule).toBe(6)
    expect(result.facts?.[0].text).toBe('2 of 3 devices online, 1 paused')
  })

  it('alert evaluation must be fresh', () => {
    expect(gate({ alerts: alertResponse({ evaluated_at: null }) })).toEqual(['Alert rules have not been evaluated yet.'])
    expect(gate({ alerts: alertResponse({ evaluated_at: now / 1000 - 600 }) })).toEqual(['Alert rule evaluation is not recent.'])
  })

  it('the alert rules, the event feed and the inventory must all have answered', () => {
    expect(gate({ alerts: alertResponse({ evaluated_at: now / 1000 }), alertsFailed: true }))
      .toEqual(['Alert rules could not be checked.'])
    expect(gate({ data: dashboard({ recent_alert_events: null }) })).toEqual(['The warning and error feed is unavailable.'])
    expect(gate({ data: dashboard({ recent_alert_events: [feedEvent(1, 'notice')] }) }))
      .toEqual(['The warning and error feed is incomplete.'])
    expect(gate({ devices: [], devicesLoaded: false })).toEqual(['The device inventory has not loaded.'])
  })

  it('the attention list must be empty, including error feed items', () => {
    const result = line({ data: dashboard({ recent_alert_events: [feedEvent(1, 'error')] }) })
    expect(result).toMatchObject({ rule: 7, sentence: 'Recent errors need review.' })
  })
})

describe('headline subline', () => {
  it('says what else needs attention, by weight, beyond what the sentence names', () => {
    const result = line({
      data: { ...offlineData(1), recent_alert_events: [feedEvent(1, 'warning'), feedEvent(2, 'error')] },
      devices: [device(1), device(4, { name: 'Lab switch', status: 'offline' })],
    })
    expect(result.sentence).toBe('Lab switch is offline.')
    expect(result.more).toBe('and 2 more things need attention')
    expect(result.facts).toBeNull()
  })

  it('uses the singular for one more thing', () => {
    const result = line({
      data: { ...offlineData(1), recent_alert_events: [feedEvent(1, 'warning')] },
      devices: [device(4, { name: 'Lab switch', status: 'offline' })],
    })
    expect(result.more).toBe('and 1 more thing needs attention')
  })

  it('says "at least" and names the source when one is unavailable', () => {
    const result = line({
      data: { ...offlineData(1), recent_alert_events: [feedEvent(1, 'warning'), feedEvent(2, 'error')] },
      devices: [device(4, { name: 'Lab switch', status: 'offline' })],
      alerts: null,
      alertsFailed: true,
    })
    expect(result.more).toBe('and at least 2 more things need attention')
    expect(result.gates).toEqual(['Alert rules could not be checked.'])
  })

  it('falls back to the facts when the sentence names the only problem', () => {
    const result = line({ data: offlineData(1, 3), devices: [device(4, { name: 'Lab switch', status: 'offline' })] })
    expect(result.more).toBeNull()
    expect(result.facts?.map((fact) => fact.text)).toEqual([
      '2 of 3 devices online', '9 clients, 5 on Wi-Fi', 'internet answering in 12.3\u00a0ms',
    ])
  })

  it('replaces a fact whose source is unknown by what is unknown, never by a zero', () => {
    const wifi = line({ data: dashboard({ wireless_clients: 1, wireless_clients_complete: false, wireless_clients_unknown_on: ['Lounge access point'] }) })
    expect(wifi.facts?.[1].text).toBe('9 clients; Wi-Fi client count unavailable: Lounge access point did not report; at least 1 identified on Wi-Fi')
    const latency = line({ data: withWAN({ latency_ms: metric({ value: null }) }) })
    expect(latency.facts?.[2].text).toBe('internet answering')
    const noWifi = line({ data: dashboard({ wireless_clients: 0 }) })
    expect(noWifi.facts?.[1].text).toBe('9 clients')
    const unread = line({ data: dashboard({ active_devices: 0, scoped_counts_known: false }) })
    expect(unread.facts?.[1].text).toBe('client count unavailable')
    const empty = line({ data: dashboard({ devices: { total: 0, online: 0, offline: 0, pending: 0, paused: 0, unknown: 0 }, active_devices: 0, wireless_clients: 0 }) })
    expect(empty.facts?.map((fact) => fact.text).slice(0, 2)).toEqual(['no devices adopted yet', 'no clients connected'])
    for (const fact of [...(wifi.facts ?? []), ...(noWifi.facts ?? []), ...(empty.facts ?? [])]) {
      expect(fact.text).not.toMatch(/(^|\s)0(\s|$)/)
    }
  })
})

describe('headline before the alert rules have answered', () => {
  it('does not claim "no problems" while the first alert request is pending', () => {
    const result = line({ alerts: null })
    expect(result).toMatchObject({ rule: null, sentence: 'Checking alert rules…', tone: null, facts: null })
  })

  it('still states a rule that does not need the alert rules', () => {
    const result = line({ alerts: null, data: offlineData(1), devices: [device(4, { name: 'Lab switch', status: 'offline' })] })
    expect(result).toMatchObject({ rule: 3, sentence: 'Lab switch is offline.' })
    expect(result.gates).toEqual(['Alert rules have not answered yet.'])
  })

  it('rule 5, management_mode_error: an invalid configuration is stated while the alert rules are still pending, with the wait named', () => {
    const result = line({
      alerts: null,
      data: dashboard({ gateway_uplinks: [
        { device_id: 1, name: 'Studio gateway', state: 'up', management_mode_error: 'unsupported mode' },
      ] }),
      devices: [device(1, { name: 'Studio gateway' })],
    })
    expect(result).toMatchObject({
      rule: 5, sentence: 'Studio gateway’s configuration is invalid; writes are blocked.', tone: 'critical', facts: null,
      gates: ['Alert rules have not answered yet.'],
    })
  })

  it('moves from checking, to the invalid configuration, to the firing rule as the alert rules answer', () => {
    const invalid = {
      data: dashboard({ gateway_uplinks: [{ device_id: 1, name: 'Studio gateway', state: 'up' as const, management_mode_error: 'bad' }] }),
      devices: [device(1, { name: 'Studio gateway' })],
    }
    expect(line({ alerts: null, devices: [device(1)] }).rule).toBeNull()
    expect(line({ alerts: null, ...invalid }).rule).toBe(5)
    const quiet = line({ ...invalid, alerts: alertResponse({ evaluated_at: now / 1000 }) })
    expect(quiet).toMatchObject({ rule: 5, gates: [] })
    const firing = line({
      ...invalid,
      alerts: alertResponse({ evaluated_at: now / 1000, rules: [{ ...rule(1, 'firing', 'High WAN latency'), device_id: 1 }] }),
    })
    expect(firing).toMatchObject({ rule: 4, sentence: 'Critical: High WAN latency on Studio gateway.' })
    expect(firing.more).toBe('and 1 more thing needs attention')
  })

  it('keeps the pending sentence when only a rule that needs the alert rules could match', () => {
    const result = line({ alerts: null, data: dashboard({ recent_alert_events: [feedEvent(1, 'error')] }) })
    expect(result).toMatchObject({ rule: null, sentence: 'Checking alert rules…' })
  })

  it('never presents a score', () => {
    for (const result of [line(), line({ alerts: null, alertsFailed: true }), line({ data: offlineData(2) })]) {
      const text = [result.sentence, result.note, result.more, ...result.gates, ...(result.facts ?? []).map((fact) => fact.text)].join(' ')
      expect(text).not.toMatch(/score|healthy|100%/i)
    }
  })
})
