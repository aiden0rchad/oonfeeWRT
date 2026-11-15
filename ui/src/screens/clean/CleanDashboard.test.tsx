import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { CleanDashboard } from './CleanDashboard'
import type { Dashboard, DashboardMetric, Device, EventRow } from '../../lib/api'
import type { AlertIncident, AlertResponse, AlertRule } from '../../lib/alerts'

const mocks = vi.hoisted(() => ({ alerts: vi.fn() }))
vi.mock('../../lib/api', () => ({ api: mocks }))

const metric = (over: Partial<DashboardMetric> = {}): DashboardMetric => ({
  kind: 'k', unit: '', meaning: 'metric meaning', status: 'fresh', value: null, as_of: null, points: [], ...over,
})
const dashboard = (over: Partial<Dashboard> = {}): Dashboard => ({
  devices: { total: 3, online: 3, offline: 0, pending: 0, unknown: 0 },
  wireless_clients: 5,
  wireless_clients_complete: true,
  known_devices: 9,
  active_devices: 9,
  upstream_devices: 0,
  unscoped_devices: 0,
  gateway_uplinks: [],
  focused_devices: 0,
  quiesced_devices: 0,
  recent_events: [],
  recent_alert_events: [],
  series_count: 1,
  wan: {
    target: '1.1.1.1', probe: 'icmp', freshness: 'fresh', as_of: Date.now(),
    gateway: { device_id: 1, name: 'gw', route_interface: 'eth1', series_key: null },
    resolution: '5m', bucket_ms: 300000, from: 0, to: 0,
    metrics: {
      download_bps: metric(), upload_bps: metric(), latency_ms: metric({ value: 12.34 }),
      loss_pct: metric({ value: 0 }), reachable: metric({ value: 1 }),
    },
  },
  ...over,
})
const device = (id: number, over: Partial<Device> = {}): Device => ({
  id, name: `device-${id}`, host: `10.0.0.${id}`, status: 'online', ...over,
}) as Device
const rule = (id: number, state: AlertRule['state'], name = `rule-${id}`): AlertRule => ({
  id, name, state, condition: 'device_offline', device_id: 1, threshold: 0, hold_seconds: 300,
  cooldown_seconds: 3600, enabled: true, since: null, value: null, observed_at: null, reason: '',
})
const incident = (id: number, rule_id: number, state: AlertIncident['state'] = 'firing'): AlertIncident => ({
  id, rule_id, rule_name: `rule-${rule_id}`, device_id: 1, device_name: 'device-1', condition: 'device_offline',
  state, started_at: 1, resolved_at: null, value: null, delivery_state: 'not_configured', delivery_error: '',
})
const alertResponse = (over: Partial<AlertResponse> = {}): AlertResponse => ({
  rules: [], incidents: [], evaluated_at: Date.now() / 1000,
  delivery: { configured: false, host: '', enabled: false, last_attempt_at: null, last_success_at: null, last_error: '' },
  ...over,
})
const feedEvent = (ID: number, Severity: string, Event = `event-${ID}`) => ({ ID, TS: 1, Severity, Event, Detail: null }) as EventRow

function renderClean(props: Partial<Parameters<typeof CleanDashboard>[0]> = {}) {
  const onNavigate = vi.fn()
  const view = render(<CleanDashboard data={dashboard()} devices={[device(1)]} devicesLoaded onNavigate={onNavigate} {...props} />)
  const tile = (name: string) => {
    const found = Array.from(view.container.querySelectorAll('.clean-tile'))
      .find((node) => node.querySelector('.clean-tile-label')?.textContent === name)
    if (!found) throw new Error(`no tile ${name}`)
    return found as HTMLElement
  }
  return { ...view, onNavigate, tile }
}
const attention = 'Needs attention'
const value = (tile: HTMLElement) => tile.querySelector('.clean-tile-value')?.textContent

describe('CleanDashboard', () => {
  beforeEach(() => { vi.clearAllMocks(); mocks.alerts.mockResolvedValue(alertResponse()) })
  afterEach(() => { cleanup(); vi.useRealTimers() })

  it('says nothing needs attention only when every source loaded and nothing is wrong', async () => {
    const { tile } = renderClean()
    await screen.findByText('Nothing needs attention.')
    expect(value(tile(attention))).toBe('0')
    expect(screen.getByRole('heading', { name: 'Needs attention' })).toBeTruthy()
  })

  it('does not claim "nothing" while the alert request is still pending', () => {
    mocks.alerts.mockReturnValue(new Promise(() => {}))
    const { tile } = renderClean()
    expect(screen.queryByText('Nothing needs attention.')).toBeNull()
    expect(value(tile(attention))).toBe('≥ 0')
  })

  it('does not claim "nothing" when the device inventory has not loaded', async () => {
    const { tile } = renderClean({ devices: [], devicesLoaded: false })
    await waitFor(() => expect(mocks.alerts).toHaveBeenCalled())
    await act(async () => {})
    expect(screen.queryByText('Nothing needs attention.')).toBeNull()
    expect(value(tile(attention))).toBe('≥ 0')
    expect(tile(attention).textContent).toContain('device inventory')
  })

  it('names offline devices from the inventory, or counts them from the summary when it is not loaded', async () => {
    const data = dashboard({ devices: { total: 3, online: 1, offline: 2, pending: 0, unknown: 0 } })
    const loaded = renderClean({
      data,
      devices: [device(1), device(2, { name: 'attic-ap', status: 'offline' }), device(3, { name: 'shed-ap', status: 'offline' })],
    })
    await screen.findByText(/attic-ap is offline/)
    expect(screen.getByText(/shed-ap is offline/)).toBeTruthy()
    expect(value(loaded.tile(attention))).toBe('2')
    cleanup()

    renderClean({ data, devices: [], devicesLoaded: false })
    await screen.findByText('2 devices offline', { selector: '.clean-row-text' })
  })

  it('counts each named problem once: firing rule + its incident, and a gateway/inventory config error on one device', async () => {
    mocks.alerts.mockResolvedValue(alertResponse({
      rules: [rule(1, 'firing', 'gateway offline'), rule(2, 'clear'), rule(3, 'pending')],
      incidents: [incident(10, 1), incident(11, 99), incident(12, 1, 'resolved')],
    }))
    const data = dashboard({
      gateway_uplinks: [
        { device_id: 7, name: 'router', state: 'up', management_mode_error: 'mode conflict' },
        { device_id: 8, name: 'no-wan', state: 'missing' },
      ],
      recent_alert_events: [feedEvent(1, 'warning', 'disk.low'), feedEvent(2, 'error', 'poll.failed')],
    })
    const { tile } = renderClean({
      data,
      devices: [device(1), device(7, { name: 'router', management_mode_error: 'mode conflict' }), device(5, { name: 'dead', status: 'offline' })],
    })
    await screen.findByText(/gateway offline/)
    // missing WAN, config(7), firing rule, incident of unlisted rule 99, offline device, 2 feed rows
    expect(value(tile(attention))).toBe('7')
    expect(screen.getAllByText(/invalid management configuration/)).toHaveLength(1)
    expect(screen.getAllByText(/Open incident/)).toHaveLength(1)
    expect(screen.getByText(/no-wan: no active WAN route/)).toBeTruthy()
    expect(screen.getByText(/dead is offline/)).toBeTruthy()
    const logRow = screen.getByText('poll.failed').closest('button')!
    expect(logRow.textContent).toContain('error')
  })

  it('shows Incomplete with a lower bound and names the alert rules when the request fails', async () => {
    mocks.alerts.mockRejectedValue(new Error('storage unavailable'))
    const { tile } = renderClean({ devices: [device(1, { status: 'offline', name: 'lonely' })] })
    await screen.findByText(/Alert rules could not refresh: storage unavailable/)
    expect(value(tile(attention))).toBe('≥ 1')
    expect(tile(attention).textContent).toMatch(/Incomplete.*alert rules/)
    expect(screen.queryByText('Nothing needs attention.')).toBeNull()
  })

  it('shows Incomplete and names the feed when recent_alert_events is unavailable', async () => {
    const { tile } = renderClean({ data: dashboard({ recent_alert_events: null }) })
    await waitFor(() => expect(tile(attention).textContent).toMatch(/Incomplete.*warning\/error feed/))
    expect(value(tile(attention))).toBe('≥ 0')
    expect(screen.getByText(/warning\/error feed is unavailable/)).toBeTruthy()
    expect(screen.queryByText('Nothing needs attention.')).toBeNull()
  })

  it('treats a feed with unrecognised severities as partial rather than clean', async () => {
    const { tile } = renderClean({ data: dashboard({ recent_alert_events: [feedEvent(1, 'notice')] }) })
    await waitFor(() => expect(tile(attention).textContent).toContain('warning/error feed (partial)'))
    expect(screen.queryByText('Nothing needs attention.')).toBeNull()
  })

  it('keeps the last good rules listed but Incomplete when a later refresh fails', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
    mocks.alerts.mockResolvedValueOnce(alertResponse({ rules: [rule(1, 'firing', 'wan down')] }))
    const { tile } = renderClean()
    await screen.findByText(/wan down/)
    expect(value(tile(attention))).toBe('1')

    mocks.alerts.mockRejectedValueOnce(new Error('boom'))
    await act(async () => { vi.advanceTimersByTime(30_000) })
    await screen.findByText(/Alert rules could not refresh: boom/)
    expect(screen.getByText(/wan down/)).toBeTruthy()
    expect(value(tile(attention))).toBe('≥ 1')
  })

  it('caps visible rows but keeps the count complete', async () => {
    const offline = Array.from({ length: 11 }, (_, index) => device(index + 1, { name: `ap-${index + 1}`, status: 'offline' }))
    const { tile, container } = renderClean({
      data: dashboard({ devices: { total: 11, online: 0, offline: 11, pending: 0, unknown: 0 } }),
      devices: offline,
    })
    await screen.findByText(/and 6 more/)
    expect(container.querySelectorAll('.clean-row-main')).toHaveLength(5)
    expect(value(tile(attention))).toBe('11')
  })

  it('routes each row to the screen that owns the problem', async () => {
    mocks.alerts.mockResolvedValue(alertResponse({ rules: [rule(1, 'firing', 'wan down')] }))
    const { onNavigate } = renderClean({
      data: dashboard({ recent_alert_events: [feedEvent(1, 'error', 'poll.failed')] }),
      devices: [device(2, { name: 'attic-ap', status: 'offline' })],
    })
    fireEvent.click(await screen.findByRole('button', { name: /wan down/ }))
    fireEvent.click(screen.getByRole('button', { name: /attic-ap/ }))
    fireEvent.click(screen.getByRole('button', { name: /poll.failed/ }))
    expect(onNavigate.mock.calls.map(([target]) => target)).toEqual(['alerts', 'devices', 'logs'])
  })

  it('reports rule evaluation that never ran or is stale, without hiding the rules', async () => {
    mocks.alerts.mockResolvedValue(alertResponse({ evaluated_at: null }))
    renderClean()
    await screen.findByText(/Waiting for the first rule evaluation/)
    cleanup()
    mocks.alerts.mockResolvedValue(alertResponse({ evaluated_at: Date.now() / 1000 - 600, rules: [rule(1, 'firing', 'wan down')] }))
    renderClean()
    await screen.findByText(/Rule evaluation is not recent/)
    expect(screen.getByText(/wan down/)).toBeTruthy()
  })

  describe('internet tile', () => {
    it('is Unknown, never Reachable or No reply, when the reachability value is null', async () => {
      const base = dashboard()
      const wan = { ...base.wan, metrics: { ...base.wan.metrics, reachable: metric({ value: null }) } }
      const { tile } = renderClean({ data: { ...base, wan } })
      await act(async () => {})
      expect(value(tile('Internet'))).toBe('Unknown')
      expect(tile('Internet').textContent).not.toMatch(/Reachable|No reply/)
    })

    it('is Unknown when the metric is unavailable even though it carries a value', async () => {
      const base = dashboard()
      const wan = { ...base.wan, metrics: { ...base.wan.metrics, reachable: metric({ value: 1, status: 'unavailable' }) } }
      const { tile } = renderClean({ data: { ...base, wan } })
      await act(async () => {})
      expect(value(tile('Internet'))).toBe('Unknown')
    })

    it('distinguishes reachable from no reply and never shows missing latency or loss as zero', async () => {
      const base = dashboard()
      const reachable = (v: number) => ({ ...base.wan, metrics: { ...base.wan.metrics, reachable: metric({ value: v }),
        latency_ms: metric({ value: null }), loss_pct: metric({ value: null }) } })
      const up = renderClean({ data: { ...base, wan: reachable(1) } })
      await act(async () => {})
      expect(value(up.tile('Internet'))).toBe('Reachable')
      expect(up.tile('Internet').textContent).toContain('eth1')
      expect(up.tile('Internet').textContent).not.toMatch(/0(\.0)? ms|0(\.0)?%/)
      expect(up.tile('Internet').querySelectorAll('.unknown-value').length).toBe(2)
      cleanup()
      const down = renderClean({ data: { ...base, wan: reachable(0) } })
      await act(async () => {})
      expect(value(down.tile('Internet'))).toBe('No reply')
    })

    it('words freshness from the millisecond timestamp and never calls a stale reading current', async () => {
      const base = dashboard()
      const at = Date.now() - 5 * 60_000
      const fresh = renderClean({ data: { ...base, wan: { ...base.wan, as_of: at, freshness: 'fresh' } } })
      await act(async () => {})
      expect(fresh.tile('Internet').textContent).toMatch(/updated 5 min ago/)
      cleanup()
      const stale = renderClean({ data: { ...base, wan: { ...base.wan, as_of: at, freshness: 'last_observed' } } })
      await act(async () => {})
      expect(stale.tile('Internet').textContent).toMatch(/last observed 5 min ago/)
      expect(stale.tile('Internet').textContent).not.toMatch(/updated/)
      cleanup()
      const gone = renderClean({ data: { ...base, wan: { ...base.wan, as_of: null, freshness: 'unavailable', gateway: null } } })
      await act(async () => {})
      expect(gone.tile('Internet').textContent).not.toMatch(/ago/)
      expect(gone.tile('Internet').textContent).toContain('unavailable')
    })

    it('flags a missing WAN with an alert and a critical tone, in words', async () => {
      const { tile } = renderClean({ data: dashboard({ gateway_uplinks: [{ device_id: 1, name: 'gw', state: 'missing' }] }) })
      await act(async () => {})
      expect(screen.getByRole('alert').textContent).toMatch(/No active WAN\/default route was observed on gw/)
      expect(tile('Internet').getAttribute('data-tone')).toBe('critical')
    })
  })

  describe('clients tile', () => {
    it('shows Unknown instead of a number when the wireless total is incomplete, with the matching-row note', async () => {
      const { tile } = renderClean({ data: dashboard({ wireless_clients: 1, wireless_clients_complete: false, wireless_clients_unknown_on: ['attic-ap'] }) })
      await act(async () => {})
      expect(tile('Clients').querySelector('.unknown-value')).toBeTruthy()
      expect(tile('Clients').textContent).toContain('1 matching row identified; full total unavailable')
      expect(tile('Clients').textContent).not.toMatch(/\b1 wireless/)
      expect(screen.getByText(/attic-ap/)).toBeTruthy()
    })

    it('labels the LAN count and names what it excludes', async () => {
      const { tile } = renderClean({ data: dashboard({ active_devices: 9, upstream_devices: 3, unscoped_devices: 2 }) })
      await act(async () => {})
      expect(tile('Clients').textContent).toContain('9 on the LAN')
      expect(tile('Clients').textContent).toContain('3 upstream, 2 unplaced not counted')
    })
  })

  describe('devices tile', () => {
    it('withholds a misleading number when the state counts disagree with the total', async () => {
      const { tile } = renderClean({ data: dashboard({ devices: { total: 4, online: 2, offline: 0, pending: 0, unknown: 0 } }) })
      await act(async () => {})
      expect(tile('Devices').textContent).not.toContain('2/4')
      expect(tile('Devices').textContent).toContain('do not match the inventory total')
    })
  })

  it('never presents an inferred health score', async () => {
    const { container } = renderClean({ data: dashboard({ recent_alert_events: [feedEvent(1, 'warning')] }) })
    await screen.findByText('event-1')
    expect(container.textContent).not.toMatch(/health score|score|healthy|100%/i)
  })

  it('aborts the in-flight alerts request on unmount and the previous one before refreshing', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
    const signals: AbortSignal[] = []
    mocks.alerts.mockImplementation((signal: AbortSignal) => { signals.push(signal); return new Promise(() => {}) })
    const { unmount } = renderClean()
    expect(signals).toHaveLength(1)
    await act(async () => { vi.advanceTimersByTime(30_000) })
    expect(signals).toHaveLength(2)
    expect(signals[0].aborted).toBe(true)
    expect(signals[1].aborted).toBe(false)
    unmount()
    expect(signals[1].aborted).toBe(true)
  })

  it('ignores an aborted request instead of reporting it as a failure', async () => {
    let reject!: (reason: unknown) => void
    mocks.alerts.mockImplementation(() => new Promise((_, fail) => { reject = fail }))
    const { unmount } = renderClean()
    unmount()
    reject(new DOMException('aborted', 'AbortError'))
    await act(async () => {})
    expect(screen.queryByText(/could not refresh/)).toBeNull()
  })

  it('counts open incidents the server did not list, so a truncated history is never an all-clear', async () => {
    mocks.alerts.mockResolvedValue(alertResponse({ incidents: [incident(1, 1, 'resolved')], counts: { open_incidents: 1 } }))
    const { tile } = renderClean()
    await screen.findByText(/1 more open incident not in the newest 100 shown/)
    expect(value(tile(attention))).toBe('1')
    expect(screen.queryByText('Nothing needs attention.')).toBeNull()
  })

  it('adds nothing for the server count when every open incident is already listed', async () => {
    mocks.alerts.mockResolvedValue(alertResponse({ incidents: [incident(1, 9)], counts: { open_incidents: 1 } }))
    const { tile } = renderClean()
    await screen.findByText(/Open incident “rule-9”/)
    expect(value(tile(attention))).toBe('1')
    expect(screen.queryByText(/more open incident/)).toBeNull()
  })

  it('shows Internet as Unknown instead of failing when the WAN metrics are missing', async () => {
    const base = dashboard()
    const { tile } = renderClean({ data: { ...base, wan: { ...base.wan, metrics: null } } as unknown as Dashboard })
    await screen.findByText('Nothing needs attention.')
    expect(value(tile('Internet'))).toBe('Unknown')
  })

  describe('internet traffic', () => {
    const points = (values: Array<number | null>) => values.map((value, index) => ({ ts: index * 300_000, value }))
    const traffic = (down: Partial<DashboardMetric>, up: Partial<DashboardMetric> = {}) => {
      const base = dashboard()
      return dashboard({
        wan: {
          ...base.wan,
          metrics: {
            ...base.wan.metrics,
            download_bps: metric({ kind: 'download_bps', unit: 'B/s', ...down }),
            upload_bps: metric({ kind: 'upload_bps', unit: 'B/s', ...up }),
          },
        },
      })
    }
    const row = (container: HTMLElement, tone: 'download' | 'upload') =>
      container.querySelector(`.clean-traffic-row[data-tone="${tone}"]`) as HTMLElement
    const at = Date.now() - 5 * 60_000

    it('formats like the Full view: bytes per second become bits per second', async () => {
      const { container } = renderClean({
        data: traffic(
          { value: 1_250_000, status: 'fresh', as_of: at },
          { value: 125, status: 'last_observed', as_of: at },
        ),
      })
      await act(async () => {})
      expect(row(container, 'download').querySelector('.clean-traffic-value')?.textContent).toBe('10\u00a0Mbps')
      expect(row(container, 'download').querySelector('.clean-traffic-note')?.textContent).toBe('Updated 5 min ago')
      expect(row(container, 'upload').querySelector('.clean-traffic-value')?.textContent).toBe('1\u00a0kbps')
      expect(row(container, 'upload').querySelector('.clean-traffic-note')?.textContent).toBe('Last observed 5 min ago')
    })

    it('shows Unknown, never zero, for a null value and for an unavailable metric that still carries a value', async () => {
      const { container } = renderClean({
        data: traffic({ value: null, meaning: 'no download telemetry' }, { value: 5_000, status: 'unavailable' }),
      })
      await act(async () => {})
      for (const tone of ['download', 'upload'] as const) {
        const value = row(container, tone).querySelector('.clean-traffic-value') as HTMLElement
        expect(value.querySelector('.unknown-value')).toBeTruthy()
        expect(value.textContent).not.toMatch(/bps/)
      }
      expect(row(container, 'upload').querySelector('.clean-traffic-note')?.textContent).toBe('Current value unavailable')
    })

    it('renders Unknown rows without crashing when the WAN block or its metrics are absent', async () => {
      for (const wan of [null, { ...dashboard().wan, metrics: undefined }]) {
        const { container } = renderClean({ data: dashboard({ wan } as unknown as Partial<Dashboard>) })
        await act(async () => {})
        for (const tone of ['download', 'upload'] as const) {
          const current = row(container, tone)
          expect(current.querySelector('.unknown-value')).toBeTruthy()
          expect(current.querySelector('.clean-traffic-note')?.textContent).toBe('Current value unavailable')
          expect(current.querySelector('.clean-spark-empty')?.textContent).toBe('No samples in the past 6 hours')
        }
        expect(container.querySelector('.clean-spark')).toBeNull()
        cleanup()
      }
    })

    it('draws no chart and no time axis when no sample is valid', async () => {
      const { container } = renderClean({ data: traffic({ points: points([null, -1, Number.NaN]) }) })
      await act(async () => {})
      expect(row(container, 'download').querySelector('.clean-spark')).toBeNull()
      expect(row(container, 'download').querySelector('.clean-spark-empty')?.textContent).toBe('No samples in the past 6 hours')
      expect(container.querySelector('.clean-traffic-axis')).toBeNull()
    })

    it('joins only runs of real samples: a null is a gap, a zero sits on the baseline', async () => {
      const { container } = renderClean({ data: traffic({ points: points([1000, null, 2000, 0, null, null]) }) })
      await act(async () => {})
      const svg = row(container, 'download').querySelector('svg.clean-spark') as SVGElement
      expect(svg.getAttribute('aria-label')).toBe(
        'Download, past six hours in five-minute averages: 3 available and 3 unavailable samples; zero-based scale to 20\u00a0kbps',
      )
      // Six 40-unit slots: gaps cover slot 1 and slots 4–5.
      const gaps = Array.from(svg.querySelectorAll('.clean-spark-gap'))
        .map((gap) => [gap.getAttribute('x1'), gap.getAttribute('x2')])
      expect(gaps).toEqual([['40', '80'], ['160', '240']])
      expect(Array.from(svg.querySelectorAll('.clean-spark-line')).map((line) => line.getAttribute('d')))
        .toEqual(['M0 18.8 H40', 'M100 7.6 L140 30'])
      // Nothing is drawn at the centre of a missing slot (60, 180, 220).
      for (const path of Array.from(svg.querySelectorAll('path'))) {
        expect(path.getAttribute('d')).not.toMatch(/\b(60|180|220)\b/)
      }
      expect(container.querySelector('.clean-traffic-axis')?.textContent).toBe('6 h ago' + 'Now')
    })
  })

  describe('needs-attention breakdown', () => {
    const phrases = () => within(screen.getByRole('list', { name: 'Needs attention by kind' }))
      .getAllByRole('button').map((button) => button.textContent)

    it('names each kind with its count, in a fixed order, omitting kinds with none', async () => {
      mocks.alerts.mockResolvedValue(alertResponse({
        rules: [rule(1, 'firing'), rule(2, 'firing')],
        incidents: [incident(10, 99)],
        counts: { open_incidents: 3 },
      }))
      renderClean({
        data: dashboard({
          gateway_uplinks: [{ device_id: 8, name: 'no-wan', state: 'missing' }],
          recent_alert_events: [feedEvent(1, 'warning'), feedEvent(2, 'error'), feedEvent(3, 'error')],
        }),
        devices: [device(1), device(5, { status: 'offline' }), device(7, { management_mode_error: 'mode conflict' })],
      })
      await screen.findByText(/2 alert rules firing/)
      expect(phrases()).toEqual([
        '2 alert rules firing',
        // one listed incident of an unlisted rule plus the two the server did not list
        '3 open incidents',
        '1 device offline',
        '1 invalid configuration',
        '1 gateway without WAN route',
        '1 recent warning',
        '2 recent errors',
      ])
    })

    it('makes the tile number and group headings add up to the phrases when a row summarises several things', async () => {
      mocks.alerts.mockResolvedValue(alertResponse({ counts: { open_incidents: 5 } }))
      const base = dashboard()
      const { tile } = renderClean({
        data: { ...base, devices: { total: 3, online: 1, offline: 2, pending: 0, unknown: 0 } },
        devices: [],
        devicesLoaded: false,
      })
      await screen.findByText(/5 more open incidents not in the newest 100 shown/)
      expect(phrases()).toEqual(['5 open incidents', '2 devices offline'])
      // inventory unavailable → lower bound, but still the sum of 5 + 2, not the 2 rows
      expect(value(tile(attention))).toBe('≥ 7')
      expect(screen.getByRole('heading', { level: 3, name: 'Alerts (5)' })).toBeTruthy()
      expect(screen.getByRole('heading', { level: 3, name: 'Devices (2)' })).toBeTruthy()
    })

    it('uses singular phrases and leaves out zero counts', async () => {
      mocks.alerts.mockResolvedValue(alertResponse({ rules: [rule(1, 'firing')], incidents: [incident(10, 1)], counts: { open_incidents: 1 } }))
      renderClean({ data: dashboard({ recent_alert_events: [feedEvent(1, 'warning')] }) })
      await screen.findByText(/1 alert rule firing/)
      expect(phrases()).toEqual(['1 alert rule firing', '1 recent warning'])
    })

    it('says nothing needs attention, with no link, when every source loaded and is clear', async () => {
      const { tile } = renderClean()
      await screen.findByText('Nothing needs attention.')
      expect(tile('Needs attention').textContent).toContain('Nothing needs attention')
      expect(tile('Needs attention').querySelector('button, a, ul')).toBeNull()
    })

    it('keeps the lower bound and the incomplete line when a source is missing', async () => {
      const { tile } = renderClean({ data: dashboard({ recent_alert_events: [feedEvent(1, 'error')] }) , devices: [], devicesLoaded: false })
      await waitFor(() => expect(tile('Needs attention').textContent).toMatch(/Incomplete.*device inventory/))
      expect(value(tile('Needs attention'))).toBe('≥ 1')
      expect(phrases()).toEqual(['1 recent error'])
    })

    it('opens the screen that owns each kind from its phrase and from its row', async () => {
      mocks.alerts.mockResolvedValue(alertResponse({ rules: [rule(1, 'firing', 'wan down')] }))
      const { onNavigate, container } = renderClean({
        data: dashboard({ recent_alert_events: [feedEvent(1, 'warning', 'disk.low')] }),
        devices: [device(2, { name: 'attic-ap', status: 'offline' })],
      })
      await screen.findByText(/1 alert rule firing/)
      const list = within(screen.getByRole('list', { name: 'Needs attention by kind' }))
      for (const name of ['1 alert rule firing', '1 device offline', '1 recent warning']) {
        fireEvent.click(list.getByRole('button', { name }))
      }
      expect(onNavigate.mock.calls.map(([target]) => target)).toEqual(['alerts', 'devices', 'logs'])
      onNavigate.mockClear()

      const groupOf = (target: string) => container.querySelector(`.clean-group[data-target="${target}"]`) as HTMLElement
      expect(groupOf('alerts').querySelector('h3')?.textContent).toBe('Alerts (1)')
      expect(groupOf('devices').querySelector('h3')?.textContent).toBe('Devices (1)')
      expect(groupOf('logs').querySelector('h3')?.textContent).toBe('Recent warnings and errors (1)')
      for (const [target, destination] of [['alerts', 'Alerts'], ['devices', 'Devices'], ['logs', 'Logs']]) {
        const rowButton = groupOf(target).querySelector('button.clean-row') as HTMLElement
        expect(rowButton.querySelector('.clean-sr')?.textContent).toBe(`, opens ${destination}`)
        fireEvent.click(rowButton)
      }
      expect(onNavigate.mock.calls.map(([target]) => target)).toEqual(['alerts', 'devices', 'logs'])
      expect(Array.from(container.querySelectorAll('.clean-group')).map((group) => group.getAttribute('data-target')))
        .toEqual(['alerts', 'devices', 'logs'])
    })

    it('never navigates to Alerts when only log events need attention', async () => {
      const { onNavigate, container } = renderClean({ data: dashboard({ recent_alert_events: [feedEvent(1, 'warning')] }) })
      await screen.findByText(/1 recent warning/)
      expect(container.querySelector('.clean-group[data-target="alerts"]')).toBeNull()
      for (const button of Array.from(container.querySelectorAll('button'))) fireEvent.click(button)
      const targets = onNavigate.mock.calls.map(([target]) => target)
      expect(targets).toContain('logs')
      expect(targets).not.toContain('alerts')
    })

    it('lists at most five rows per group and says how many more there are', async () => {
      const { container } = renderClean({
        data: dashboard({ recent_alert_events: Array.from({ length: 7 }, (_, index) => feedEvent(index + 1, 'warning')) }),
        devices: [device(1, { status: 'offline' }), device(2, { status: 'offline' })],
      })
      await screen.findByText(/and 2 more/)
      const logs = container.querySelector('.clean-group[data-target="logs"]') as HTMLElement
      expect(logs.querySelector('h3')?.textContent).toBe('Recent warnings and errors (7)')
      expect(logs.querySelectorAll('button.clean-row')).toHaveLength(5)
      expect(container.querySelector('.clean-group[data-target="devices"]')?.textContent).not.toMatch(/more/)
    })
  })

  describe('log rows', () => {
    const logEvent = (over: Record<string, unknown>) => ({ ...feedEvent(1, 'warning', 'demo.wan_latency'), ...over }) as EventRow
    const logRow = (container: HTMLElement) => container.querySelector('.clean-group[data-target="logs"] button.clean-row') as HTMLElement

    it('reads the Detail message, shows the severity word and the device it belongs to', async () => {
      const { container } = renderClean({
        data: dashboard({ recent_alert_events: [logEvent({ Detail: { message: 'Brief latency increase.' }, DeviceID: 2 })] }),
        devices: [device(1), device(2, { name: 'attic-ap' })],
      })
      await screen.findByText('Brief latency increase.')
      const row = logRow(container)
      expect(row.querySelector('.clean-row-status')?.textContent).toBe('warning')
      expect(row.querySelector('.clean-row-text')?.textContent).toBe('Brief latency increase.')
      const meta = Array.from(row.querySelectorAll('.clean-row-meta > span')).map((part) => part.textContent)
      expect(meta[0]).toBe('attic-ap')
      expect(meta).toHaveLength(2)
      expect(row.textContent).not.toContain('demo.wan_latency')
    })

    it('falls back to the event label, with no device, when Detail has no usable message', async () => {
      for (const Detail of [null, [], { message: '' }, { message: 5 }, 'text']) {
        const { container } = renderClean({
          data: dashboard({ recent_alert_events: [logEvent({ Detail, DeviceID: 99 })] }),
          devices: [device(1)],
        })
        await screen.findByText('demo.wan_latency')
        const meta = Array.from(logRow(container).querySelectorAll('.clean-row-meta > span'))
        expect(meta).toHaveLength(1)
        expect(meta[0].textContent).toMatch(/ago|just now|now/)
        cleanup()
      }
    })

    it('words the IPv6 router-advertisement condition and its occurrence count like the Full view', async () => {
      const { container } = renderClean({
        data: dashboard({
          recent_alert_events: [logEvent({ Event: 'openwrt.ipv6_ra_no_default_route', Detail: { occurrences: 3 } })],
        }),
      })
      await screen.findByText('IPv6 router advertisements have no usable default route')
      expect(logRow(container).textContent).toContain('3 occurrences')
    })
  })
})
