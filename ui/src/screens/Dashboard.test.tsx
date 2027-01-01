import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { Dashboard, DashboardSkeleton } from './Dashboard'
import { HOVER_DISMISS_GRACE_MS } from '../components/ui'
import { ApiError } from '../lib/api'
import type { Dashboard as DashboardData, DashboardAccessPoint, DashboardMetric, Device, WiFiQuality } from '../lib/api'
import type { AlertResponse } from '../lib/alerts'
import { alertResponse, dashboard, device, feedEvent as storedEvent, metric, rule, withWAN } from '../lib/dashboardTestData'

const feedEvent = (...args: Parameters<typeof storedEvent>) => ({ ...storedEvent(...args), TS: Date.now() / 1000 })

const mocks = vi.hoisted(() => ({
  alerts: vi.fn(), speedTests: vi.fn(), startSpeedTest: vi.fn(), cancelSpeedTest: vi.fn(),
  reauthenticate: vi.fn(), setSpeedTestProvider: vi.fn(),
}))
vi.mock('../lib/api', async (original) => ({ ...(await original<typeof import('../lib/api')>()), api: mocks }))

const onNavigate = vi.fn()
const onOpenDevice = vi.fn()

beforeEach(() => {
  vi.resetAllMocks()
  mocks.alerts.mockResolvedValue(alertResponse())
  // The speed test stays loading unless a test gives it a collection.
  mocks.speedTests.mockReturnValue(new Promise(() => {}))
})

interface Props { data?: DashboardData; devices?: Device[]; devicesLoaded?: boolean }
const element = ({ data = dashboard(), devices = [device(1)], devicesLoaded = true }: Props = {}) =>
  <Dashboard data={data} devices={devices} devicesLoaded={devicesLoaded} onNavigate={onNavigate} onOpenDevice={onOpenDevice} />
const show = (props: Props = {}) => render(element(props))

const headlineText = () => screen.getByRole('heading', { level: 1 }).textContent
/** The headline with its subline: the sentence, the gates and the facts. */
const head = () => screen.getByRole('heading', { level: 1 }).parentElement as HTMLElement
const settled = (sentence: string) => waitFor(() => expect(headlineText()).toBe(sentence))
const allClear = 'No problems detected in current checks.'
const section = (name: string) => screen.getByRole('region', { name })

/** Quantity renders value and unit in separate spans; match the element whose whole text is `text`. */
const wholeText = (text: string, selector = '.quantity') =>
  (_content: string, node: Element | null) => node?.matches(selector) === true && node.textContent === text

describe('dashboard headline', () => {
  it('keeps old warnings in Recent activity without counting them as current attention', async () => {
    const old = { ...feedEvent(1, 'warning'), TS: Date.now() / 1000 - 90 * 86400 }
    show({ data: dashboard({ recent_alert_events: [old], recent_events: [old] }) })
    await settled(allClear)
    expect(screen.queryByRole('region', { name: /Needs attention/ })).toBeNull()
    expect(within(section('Recent activity')).getByText('event-1')).toBeTruthy()
  })

  it('labels a stale failed internet check unknown in the fleet summary', async () => {
    show({ data: withWAN({ reachable: metric({ value: 0, status: 'last_observed', as_of: Date.now() - 3600000 }) }) })
    await settled('Nothing wrong in what could be checked.')
    const fleet = section('Fleet summary')
    expect(within(fleet).getByText('unknown')).toBeTruthy()
    expect(within(fleet).queryByText('no reply')).toBeNull()
  })
  it('shows nothing for the first 150 ms of the wait for the alert rules, then says it is checking', () => {
    vi.useFakeTimers()
    try {
      mocks.alerts.mockReturnValue(new Promise(() => {}))
      show()
      expect(headlineText()).toBe('')
      act(() => { vi.advanceTimersByTime(149) })
      expect(headlineText()).toBe('')
      act(() => { vi.advanceTimersByTime(1) })
      expect(headlineText()).toBe('Checking alert rules…')
    } finally {
      vi.useRealTimers()
    }
  })

  it('says there are no problems only once the alert rules have answered, then links each fact to its screen', async () => {
    show()
    await settled(allClear)
    expect(screen.getAllByRole('heading', { level: 1 })).toHaveLength(1)
    fireEvent.click(within(head()).getByRole('link', { name: '3 devices online' }))
    fireEvent.click(within(head()).getByRole('link', { name: '9 clients, 5 on Wi-Fi' }))
    fireEvent.click(within(head()).getByRole('link', { name: /internet answering in 12\.3/ }))
    expect(onNavigate.mock.calls).toEqual([['devices'], ['clients'], ['statistics']])
  })

  it('never presents a health score', async () => {
    const { container } = show()
    await settled(allClear)
    expect(container.textContent).not.toMatch(/health score|score|healthy|100%/i)
  })

  it('names a gateway only for a fresh observation of no default route', async () => {
    const uplinks = (state: 'missing' | 'unknown') => dashboard({ gateway_uplinks: [{ device_id: 1, name: 'Gateway', state }] })
    const { rerender } = show({ data: uplinks('missing'), devices: [device(1, { name: 'Gateway' })] })
    await settled('Gateway has no internet route.')
    expect(head().textContent).toMatch(/clients may have no internet access/)

    rerender(element({ data: uplinks('unknown'), devices: [device(1, { name: 'Gateway' })] }))
    await settled(allClear)
  })

  it('names the gateway without a route while the measured gateway keeps its own state', async () => {
    show({
      data: dashboard({ gateway_uplinks: [
        { device_id: 1, name: 'Backup', state: 'missing' }, { device_id: 2, name: 'Primary', state: 'up' },
      ] }),
      devices: [device(1, { name: 'Backup' }), device(2, { name: 'Primary' })],
    })
    await settled('Backup has no internet route.')
    const fleet = within(section('Fleet summary'))
    expect(fleet.getByRole('button', { name: 'Backup' }).closest('li')?.textContent).toContain('no route')
    expect(fleet.getByRole('button', { name: 'Primary' }).closest('li')?.textContent).toBe('Primary')
  })

  it('never promotes monitor-only route evidence into the site gateway', async () => {
    const base = dashboard({ gateway_uplinks: [
      { device_id: 7, name: 'Observer A', state: 'up', management_mode: 'monitor_only' },
      { device_id: 8, name: 'Observer B', state: 'missing', management_mode: 'monitor_only' },
    ] })
    show({ data: { ...base, wan: undefined } as never })
    await settled('Nothing wrong in what could be checked.')
    expect(head().textContent).toContain('Internet reachability is unknown')
    expect(screen.queryByRole('alert')).toBeNull()
    const fleet = within(section('Fleet summary'))
    expect(fleet.getByRole('button', { name: 'Observer B' }).closest('li')?.textContent).toBe('Observer Bmonitor only')

    fireEvent.click(screen.getByRole('button', { name: 'How is this measured?' }))
    const observations = screen.getByRole('group', { name: 'Monitor-only router route observations' })
    expect(observations.textContent).toMatch(/Observer A: route observed/)
    expect(observations.textContent).toMatch(/Observer B: no route observed/)
    expect(observations.textContent).toMatch(/never become the site gateway/)
    const measured = screen.getByRole('dialog', { name: 'How the internet figures are measured' })
    expect(within(measured).getByText('Gateway').parentElement?.textContent).toBe('GatewayUnavailable')
  })

  it('fails closed on an invalid gateway configuration instead of reporting a route outage', async () => {
    const base = dashboard({ gateway_uplinks: [
      { device_id: 9, name: 'Broken boundary', state: 'missing', management_mode: 'managed',
        management_mode_error: 'unsupported stored management mode "mystery"' },
      { device_id: 10, name: 'Broken functions', state: 'missing', management_mode: 'managed',
        function_error: 'device functions contain unknown value "router"' },
    ] })
    const { container } = show({ data: { ...base, wan: undefined } as never })
    await settled('2 devices have an invalid configuration; writes are blocked.')
    expect(container.textContent).not.toMatch(/no internet route|no active WAN route|no route/i)
    const attention = within(section('Needs attention'))
    expect(attention.getByText(/Broken boundary: invalid management configuration \(unsupported stored management mode "mystery"\)/)).toBeTruthy()
    expect(attention.getByText(/Broken functions: .*device functions contain unknown value "router"/)).toBeTruthy()
    expect(within(section('Fleet summary')).getByRole('button', { name: 'Broken boundary' }).closest('li')?.textContent)
      .toBe('Broken boundaryinvalid configuration')
  })

  it('withholds the Wi-Fi total when a device did not report its stations, names the device, and keeps the known count as a lower bound', async () => {
    show({ data: dashboard({ wireless_clients: 1, wireless_clients_complete: false, wireless_clients_unknown_on: ['upstairs-ap'] }) })
    await settled(allClear)
    expect(head().textContent).toContain('9 clients; Wi-Fi client count unavailable: upstairs-ap did not report; at least 1 identified on Wi-Fi')
    expect(head().textContent).not.toMatch(/1 on Wi-Fi/)
    // The fleet strip says so too, because the facts give way to "more things" when something is wrong.
    const fleet = within(section('Fleet summary'))
    expect(fleet.getByRole('button', { name: 'Unknown: upstairs-ap did not report their current station set' })).toBeTruthy()
    expect(fleet.getByText(/at least 1 identified/)).toBeTruthy()
  })

  it('tells a confirmed-empty warning feed from an unavailable one', async () => {
    const { rerender } = show()
    await settled(allClear)

    rerender(element({ data: dashboard({ recent_alert_events: null }) }))
    await settled('Nothing wrong in what could be checked.')
    expect(head().textContent).toContain('The warning and error feed is unavailable.')
  })

  it('announces a changed headline politely, and not the one the page opens with', async () => {
    const { container, rerender } = show()
    const live = container.querySelector('[aria-live="polite"]')
    expect(live?.textContent).toBe('')
    await settled(allClear)
    await waitFor(() => expect(live?.textContent).toBe(allClear))

    rerender(element({
      data: dashboard({ devices: { total: 3, online: 2, offline: 1, pending: 0, paused: 0, unknown: 0 } }),
      devices: [device(1), device(4, { name: 'Lab switch', status: 'offline' })],
    }))
    await settled('Lab switch is offline.')
    await waitFor(() => expect(live?.textContent).toBe('Lab switch is offline.'))
  })
})

describe('dashboard alert rules request', () => {
  it('says the rules could not be checked instead of "no problems", and recovers on Retry', async () => {
    mocks.alerts.mockRejectedValueOnce(new Error('boom'))
    show()
    expect((await screen.findByRole('alert')).textContent).toContain('Alert rules could not refresh: boom')
    expect(headlineText()).toBe('Nothing wrong in what could be checked.')
    expect(head().textContent).toContain('Alert rules could not be checked.')

    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    await settled(allClear)
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('keeps the last good rules listed, marked as possibly out of date, when a later refresh fails', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
    try {
      mocks.alerts.mockResolvedValueOnce(alertResponse({ rules: [rule(1, 'firing', 'wan down')] }))
        .mockRejectedValueOnce(new Error('timeout'))
      show()
      await settled('Critical: wan down on device-1.')

      await act(async () => { vi.advanceTimersByTime(30_000) })
      expect((await screen.findByRole('alert')).textContent).toMatch(/timeout.*last successful rules remain listed/)
      expect(within(section('Needs attention')).getByText('Alert rule “wan down” is firing')).toBeTruthy()
      expect(headlineText()).toBe('Critical: wan down on device-1.')
      expect(head().textContent).toContain('Alert rules could not be checked.')
    } finally {
      vi.useRealTimers()
    }
  })

  it('aborts the previous request on refresh and the last one on unmount, without reporting either as a failure', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
    try {
      const signals: AbortSignal[] = []
      mocks.alerts.mockImplementation((signal: AbortSignal) => {
        signals.push(signal)
        return new Promise<AlertResponse>((_, reject) => {
          signal.addEventListener('abort', () => reject(new DOMException('aborted', 'AbortError')))
        })
      })
      const { unmount } = show()
      expect(signals).toHaveLength(1)

      await act(async () => { vi.advanceTimersByTime(30_000) })
      expect(signals.map((signal) => signal.aborted)).toEqual([true, false])
      expect(screen.queryByRole('alert')).toBeNull()

      unmount()
      expect(signals[1].aborted).toBe(true)
    } finally {
      vi.useRealTimers()
    }
  })
})

describe('dashboard needs attention', () => {
  it('is not shown when nothing needs attention', async () => {
    show()
    await settled(allClear)
    expect(screen.queryByRole('region', { name: 'Needs attention' })).toBeNull()
  })

  it('counts what it lists, opens the device a row names and otherwise the screen that owns the row', async () => {
    mocks.alerts.mockResolvedValue(alertResponse({ counts: { open_incidents: 2 } }))
    show({
      data: dashboard({
        devices: { total: 3, online: 2, offline: 1, pending: 0, paused: 0, unknown: 0 },
        recent_alert_events: [feedEvent(1, 'warning')],
      }),
      devices: [device(1), device(4, { name: 'Lab switch', status: 'offline' })],
    })
    await settled('Lab switch is offline.')
    const attention = within(section('Needs attention'))
    expect(attention.getByText('4')).toBeTruthy()

    fireEvent.click(attention.getByRole('button', { name: /Lab switch is offline/ }))
    expect(onOpenDevice).toHaveBeenCalledWith(4)
    fireEvent.click(attention.getByRole('button', { name: /event-1/ }))
    fireEvent.click(attention.getByRole('button', { name: /open incidents/ }))
    expect(onNavigate.mock.calls).toEqual([['logs'], ['alerts']])
  })

  it('never sends the reader to Alerts when only log events need attention', async () => {
    show({ data: dashboard({ recent_alert_events: [feedEvent(1, 'warning')] }) })
    await waitFor(() => expect(screen.queryByText('Checking alert rules…')).toBeNull())
    const attention = within(section('Needs attention'))
    for (const button of attention.getAllByRole('button')) fireEvent.click(button)
    expect(onNavigate).toHaveBeenCalled()
    const targets = onNavigate.mock.calls.map(([target]) => target)
    expect(targets).toContain('logs')
    expect(targets).not.toContain('alerts')
  })

  it('lists the groups in a fixed order, each headed by what its rows stand for, with a lower-bound count while the inventory is missing', async () => {
    mocks.alerts.mockResolvedValue(alertResponse({ counts: { open_incidents: 5 } }))
    show({
      data: dashboard({
        devices: { total: 3, online: 1, offline: 2, pending: 0, paused: 0, unknown: 0 },
        recent_alert_events: [feedEvent(1, 'warning')],
      }),
      devices: [], devicesLoaded: false,
    })
    await waitFor(() => expect(within(section('Needs attention')).queryByText(/Alerts \(5\)/)).not.toBeNull())
    const attention = within(section('Needs attention'))
    expect(attention.getAllByRole('heading', { level: 3 }).map((heading) => heading.textContent))
      .toEqual(['Alerts (5)', 'Devices (2)', 'Recent warnings and errors (1)'])
    expect(section('Needs attention').querySelector('.dash-count')?.textContent).toBe('≥\u00a08')
    expect(attention.getByText(/Incomplete: device inventory could not be checked/)).toBeTruthy()
  })

  it('moves focus to the list from the headline’s "more things" link', async () => {
    show({
      data: dashboard({
        devices: { total: 3, online: 2, offline: 1, pending: 0, paused: 0, unknown: 0 },
        recent_alert_events: [feedEvent(1, 'warning'), feedEvent(2, 'error')],
      }),
      devices: [device(1), device(4, { name: 'Lab switch', status: 'offline' })],
    })
    await settled('Lab switch is offline.')
    fireEvent.click(within(head()).getByRole('link', { name: 'and 2 more things need attention' }))
    expect(document.activeElement).toBe(screen.getByRole('heading', { name: 'Needs attention' }))
  })

  it('bounds the warning and error rows, says how many are left out, and never lists an unrecognised severity', async () => {
    const rows = Array.from({ length: 9 }, (_, index) => feedEvent(index + 1, index === 0 ? 'error' : 'warning', `alert.${index}`))
    show({ data: dashboard({ recent_alert_events: [...rows, feedEvent(91, 'info', 'invalid.alert')] }) })
    await settled('Recent warnings and errors need review.')
    const attention = within(section('Needs attention'))
    expect(attention.getByRole('heading', { name: 'Recent warnings and errors (9)' })).toBeTruthy()
    expect(attention.getByRole('button', { name: /alert\.0/ }).textContent).toContain('error')
    expect(attention.getByText('alert.4')).toBeTruthy()
    expect(attention.queryByText('alert.5')).toBeNull()
    expect(attention.getByText('and 4 more')).toBeTruthy()
    expect(attention.queryByText('invalid.alert')).toBeNull()
    expect(attention.getByText(/Incomplete: warning\/error feed \(partial\) could not be checked/)).toBeTruthy()
    expect(head().textContent).toContain('The warning and error feed is incomplete.')
  })

  it('words the coalesced IPv6 condition with its severity and occurrence count', async () => {
    show({ data: dashboard({ recent_alert_events: [{
      ...feedEvent(44, 'warning', 'openwrt.ipv6_ra_no_default_route'), TS: Date.now() / 1000, Detail: { occurrences: 220 },
    }] }) })
    const row = await screen.findByRole('button', { name: /IPv6 router advertisements have no usable default route/ })
    expect(row.textContent).toMatch(/warning.*220 occurrences/i)
  })
})

describe('dashboard fleet summary', () => {
  it('groups the devices by function with their state words, and opens a gateway or a list', async () => {
    show({
      data: dashboard({
        devices: { total: 4, online: 3, offline: 1, pending: 0, paused: 0, unknown: 0 },
        gateway_uplinks: [{ device_id: 1, name: 'Studio gateway', state: 'up' }],
      }),
      devices: [
        device(1, { name: 'Studio gateway', role: 'gateway' }), device(2, { role: 'ap' }),
        device(3, { role: 'ap', status: 'offline' }), device(4, { role: 'switch' }),
      ],
    })
    const fleet = within(section('Fleet summary'))
    const others = fleet.getByRole('link', { name: '1 switch, 2 access points' })
    expect(others.closest('li')?.textContent).toBe('1 switch, 2 access points1 offline')

    fireEvent.click(fleet.getByRole('button', { name: 'Studio gateway' }))
    expect(onOpenDevice).toHaveBeenCalledWith(1)
    fireEvent.click(others)
    fireEvent.click(fleet.getByRole('link', { name: '9 clients' }))
    expect(onNavigate.mock.calls).toEqual([['devices'], ['clients']])
  })

  it('marks only offline devices critical; not adopted is a warning, not polled yet is neutral, all online prints no state', () => {
    const tones = (devices: ReturnType<typeof device>[]) => {
      const view = show({ data: dashboard(), devices })
      const entry = within(section('Fleet summary')).getByRole('link', { name: /access point/ }).closest('li') as HTMLElement
      const result = [...entry.querySelectorAll('.ui-status')].map((word) => `${word.textContent}:${word.getAttribute('data-tone')}`)
      view.unmount()
      return result
    }
    expect(tones([device(2, { role: 'ap' }), device(3, { role: 'ap' })])).toEqual([])
    expect(tones([
      device(2, { role: 'ap', status: 'offline' }), device(3, { role: 'ap', status: 'pending' }), device(4, { role: 'ap', status: 'unknown' }),
    ])).toEqual(['1 offline:critical', '1 not adopted:warning', '1 not polled yet:unknown'])
  })

  it('withholds a device total that the state counts contradict', () => {
    show({
      data: dashboard({ devices: { total: 4, online: 2, offline: 0, pending: 0, paused: 0, unknown: 0 } }),
      devices: [], devicesLoaded: false,
    })
    const fleet = section('Fleet summary')
    expect(fleet.textContent).not.toMatch(/4 devices/)
    expect(within(fleet).getByRole('button', { name: 'Unknown: the reported state counts do not match the inventory total' })).toBeTruthy()
  })

  it.each([Number.NaN, -1, 1.5])('prints an unknown client count (%s) as unknown, never as a number', (active_devices) => {
    show({ data: dashboard({ active_devices }) })
    const fleet = section('Fleet summary')
    expect(within(fleet).getByRole('button', { name: 'Unknown: the controller did not report a client count' })).toBeTruthy()
    expect(fleet.textContent).not.toMatch(/\d+(\.\d+)? clients?|NaN/)
  })

  it('prints a client count the controller could not read as unknown, not as "No clients connected"', () => {
    show({ data: dashboard({ active_devices: 0, known_devices: 0, scoped_counts_known: false }) })
    const fleet = section('Fleet summary')
    expect(within(fleet).getByRole('button', { name: 'Unknown: the controller did not report a client count' })).toBeTruthy()
    expect(fleet.textContent).not.toMatch(/No clients connected/)
  })

  it('labels the client count as the LAN count and names what it leaves out, saying nothing when it leaves nothing out', () => {
    const entry = () => within(section('Fleet summary')).getByRole('link', { name: '9 clients' }).closest('li') as HTMLElement
    const view = show({ data: dashboard({ active_devices: 9, upstream_devices: 3, unscoped_devices: 2 }) })
    expect(entry().textContent).toContain('3 upstream, 2 unplaced not counted')
    view.unmount()
    show({ data: dashboard({ active_devices: 9, upstream_devices: 0, unscoped_devices: 0 }) })
    expect(entry().textContent).toBe('9 clients')
  })
})

describe('dashboard internet', () => {
  const now = Date.now() - 120_000
  const timestamps = [now - 600_000, now - 300_000, now]
  const series = (kind: string, unit: string, points: DashboardMetric['points'], over: Partial<DashboardMetric> = {}) =>
    metric({ kind, unit, meaning: `${kind} from the selected gateway`, value: points.at(-1)?.value ?? null, as_of: now, points, ...over })
  const window = { from: timestamps[0], to: timestamps[2], as_of: now }

  it('prints the latest figures, says how they are measured, and never turns an unavailable metric into zero', () => {
    show({ data: withWAN({
      download_bps: series('download_bps', 'B/s', [], { status: 'unavailable' }),
      upload_bps: series('upload_bps', 'B/s', [{ ts: timestamps[1], value: 500_000 }, { ts: timestamps[2], value: 1_000_000 }], { status: 'last_observed' }),
      latency_ms: series('latency_ms', 'ms', [{ ts: timestamps[2], value: 12.4 }]),
      loss_pct: series('loss_pct', 'percent', [{ ts: timestamps[2], value: 0 }]),
      reachable: series('reachable', 'boolean', [{ ts: timestamps[2], value: 1 }]),
    }, { ...window, gateway: { device_id: 1, name: 'Gateway', route_interface: 'wan', series_key: null } }) })

    const figures = within(within(section('Internet')).getByRole('list', { name: 'Latest internet figures' }))
    const [latencyItem, lossItem, downItem, upItem] = figures.getAllByRole('listitem')
    expect(within(latencyItem).getByText(wholeText('12.4\u00a0ms'))).toBeTruthy()
    // The loss figure has the same value and unit parts as the others, with no space before the sign.
    expect(lossItem.textContent).toBe('0% loss')
    expect(lossItem.querySelector('.quantity-value')?.textContent).toBe('0')
    expect(lossItem.querySelector('.quantity-unit')?.textContent).toBe('%')
    expect(within(downItem).getByRole('button', { name: 'Unknown: download_bps from the selected gateway' })).toBeTruthy()
    expect(downItem.textContent).not.toMatch(/\d/)
    expect(within(upItem).getByText(wholeText('8\u00a0Mbps'))).toBeTruthy()
    // Two minutes ago reads as a time, or as a date and time just after midnight.
    expect(upItem.textContent).toMatch(/last observed (\d{1,2} \w{3}( \d{4})?, )?\d\d:\d\d/)

    fireEvent.click(screen.getByRole('button', { name: 'How is this measured?' }))
    const measured = screen.getByRole('dialog', { name: 'How the internet figures are measured' })
    expect(within(measured).getByText('ICMP ping to 1.1.1.1, sent from the gateway')).toBeTruthy()
    expect(within(measured).getByText('Route interface').parentElement?.textContent).toBe('Route interfacewan')
    expect(within(measured).getByText(/whether the target answers from the gateway, not gateway or ISP uptime/)).toBeTruthy()
  })

  it('aligns sparse history by time and tells an unobserved interval from a zero, in the charts and in the table', () => {
    show({ data: withWAN({
      download_bps: series('download_bps', 'B/s', [{ ts: timestamps[0], value: 0 }, { ts: timestamps[2], value: null }]),
      upload_bps: series('upload_bps', 'B/s', [{ ts: timestamps[1], value: 125_000 }, { ts: timestamps[2], value: 0 }]),
      latency_ms: series('latency_ms', 'ms', [{ ts: timestamps[0], value: null }, { ts: timestamps[1], value: 0 }]),
      loss_pct: series('loss_pct', 'percent', [{ ts: timestamps[2], value: 0 }]),
      reachable: series('reachable', 'boolean', [{ ts: timestamps[2], value: 1 }]),
    }, window) })

    const internet = within(section('Internet'))
    const [reach, traffic] = internet.getAllByRole('img').map((image) => image.getAttribute('aria-label') ?? '')
    expect(reach).toMatch(/1 five-minute interval with a reply, 0 without a reply, 2 not measured/)
    expect(traffic).toMatch(/zero-based scale/)
    expect(traffic).toMatch(/Download: 1 of 3 intervals observed, latest 0\u00a0bps/)
    expect(traffic).toMatch(/Upload: 2 of 3 intervals observed, latest 0\u00a0bps, peak 1\u00a0Mbps/)

    const rows = within(internet.getByRole('region', { name: 'Internet history table' })).getAllByRole('row')
    expect(within(rows[0]).getAllByRole('columnheader').map((cell) => cell.textContent)).toEqual([
      'Time', 'Reply', 'Latency', 'Loss', 'Download', 'Upload',
    ])
    expect(rows.slice(1).map((row) => within(row).getAllByRole('cell').slice(1).map((cell) => cell.textContent))).toEqual([
      ['Not measured', 'Unavailable', 'Unavailable', '0\u00a0bps', 'Unavailable'],
      ['Not measured', '0.0\u00a0ms', 'Unavailable', 'Unavailable', '1\u00a0Mbps'],
      ['Reply', 'Unavailable', '0%', 'Unavailable', '0\u00a0bps'],
    ])
  })

  it('says so, and draws no line, when the window holds no samples', () => {
    const { container } = show()
    const internet = within(section('Internet'))
    expect(internet.getByText('No reachability measurements in this window.')).toBeTruthy()
    expect(internet.getByText('No traffic samples in this window.')).toBeTruthy()
    expect(container.querySelectorAll('.dash-internet path')).toHaveLength(0)
  })

  it('marks evidence that is only last observed with its age', () => {
    show({ data: withWAN({}, { freshness: 'last_observed', as_of: Date.now() - 3_600_000 }) })
    expect(within(section('Internet')).getByText(/last observed/).textContent).toMatch(/last observed .*(hour|h|min)/)
  })

  it.each([
    ['no WAN block', (base: DashboardData) => ({ ...base, wan: undefined })],
    ['no WAN metrics', (base: DashboardData) => ({ ...base, wan: { ...base.wan, metrics: null } })],
  ])('shows every latest internet figure as unknown, and draws no line, with %s', (_name, damage) => {
    const { container } = show({ data: damage(dashboard()) as never })
    const figures = within(within(section('Internet')).getByRole('list', { name: 'Latest internet figures' }))
    expect(figures.getAllByRole('button', { name: /^Unknown: / })).toHaveLength(4)
    expect(figures.getAllByRole('listitem').map((item) => item.textContent).join('')).not.toMatch(/\d/)
    expect(container.querySelectorAll('.dash-internet path')).toHaveLength(0)
  })

  it('words the age of fresh evidence as updated, the age of retained evidence as last observed, and invents none when the time is unknown', () => {
    const at = Date.now() - 5 * 60_000
    const { unmount } = show({ data: withWAN({}, { freshness: 'fresh', as_of: at }) })
    expect(within(section('Internet')).getByText(/updated 5 min ago/)).toBeTruthy()
    unmount()

    const retained = show({ data: withWAN({}, { freshness: 'last_observed', as_of: at }) })
    const internet = within(section('Internet'))
    expect(internet.getByText(/last observed 5 min ago/)).toBeTruthy()
    expect(internet.queryByText(/updated/)).toBeNull()
    retained.unmount()

    show({ data: withWAN({}, { freshness: 'unavailable', as_of: null }) })
    expect(section('Internet').textContent).toContain('evidence time unavailable')
    expect(section('Internet').textContent).not.toMatch(/ago/)
  })
})

describe('dashboard access points', () => {
  const point = (id: number, over: Partial<DashboardAccessPoint> = {}): DashboardAccessPoint => ({
    device_id: id, name: `ap-${id}`, status: 'online',
    clients: metric({ kind: 'device_clients', unit: 'stations', value: 7, points: [{ ts: 1, value: 5 }, { ts: 2, value: 7 }] }),
    airtime_pct: metric({ kind: 'ap_airtime_pct', unit: '%', value: 31 }),
    ...over,
  })

  it('says the figures are unavailable when the controller does not send them, and tells that from no access points', () => {
    const { rerender } = show({ data: { ...dashboard(), access_points: undefined } as never })
    expect(within(section('Access points')).getByText(/unavailable: this controller did not report them/)).toBeTruthy()
    rerender(element())
    expect(within(section('Access points')).getByText('No access points are adopted.')).toBeTruthy()
  })

  it('prints clients, airtime and the client trend, with an unreported airtime as unknown and not zero', () => {
    show({ data: dashboard({ access_points: [
      point(2, { name: 'Hall AP' }),
      point(3, { name: 'Patio AP', status: 'offline',
        clients: metric({ kind: 'device_clients', value: null, status: 'unavailable', meaning: 'no station report' }),
        airtime_pct: metric({ kind: 'ap_airtime_pct', value: null, status: 'unavailable', meaning: 'the driver does not report airtime' }) }),
    ] }) })
    const rows = within(section('Access points')).getAllByRole('row')
    expect(within(rows[1]).getAllByRole('cell').slice(0, 2).map((cell) => cell.textContent)).toEqual(['7', '31'])
    expect(within(rows[1]).getByRole('img').getAttribute('aria-label')).toBe('Average clients on Hall AP, in five-minute averages: between 5 and 7 over 2 samples')

    expect(within(rows[2]).getByRole('rowheader').textContent).toContain('offline')
    expect(within(rows[2]).getByRole('button', { name: 'Unknown: no station report' })).toBeTruthy()
    expect(within(rows[2]).getByRole('button', { name: 'Unknown: the driver does not report airtime' })).toBeTruthy()
    expect(within(rows[2]).getByRole('button', { name: 'Unknown: no client samples for Patio AP in this window' })).toBeTruthy()
    expect(within(rows[2]).getAllByRole('cell').map((cell) => cell.textContent).join('')).not.toMatch(/\d/)

    fireEvent.click(within(rows[1]).getByRole('button', { name: /Hall AP/ }))
    expect(onOpenDevice.mock.calls).toEqual([[2]])
    // Anywhere else on the row opens it too, once; a control in the row does only its own thing.
    fireEvent.click(within(rows[2]).getAllByRole('cell')[3])
    expect(onOpenDevice.mock.calls).toEqual([[2], [3]])
    fireEvent.click(within(rows[2]).getByRole('button', { name: 'Unknown: no station report' }))
    expect(onOpenDevice.mock.calls).toEqual([[2], [3]])
  })

  const quality = (over: Partial<WiFiQuality> = {}): WiFiQuality => ({
    device_id: 2, name: 'Hall AP', status: 'online', score: 77.5, freshness: 'fresh', bucket_start: Date.now() - 600_000,
    as_of: Date.now() - 300_000, clients_covered: 2, clients_associated: 3, clients_unattributed: 0,
    radios: [{ radio_key: 'radio0', band: '5g', state: 'measured', score: 77.5, missing: [], client_experience: 80,
      utilization_pct: 40, retry_pct: 10, clients_covered: 2, clients_associated: 3 }],
    ...over,
  })

  it('prints the Wi-Fi quality with how many clients it rests on, and opens its radios in a row beneath the access point', () => {
    show({ data: dashboard({ access_points: [point(2, { name: 'Hall AP', wifi_quality: quality() }), point(3, { name: 'Patio AP' })] }) })
    const aps = within(section('Access points'))
    expect(aps.getByRole('columnheader', { name: 'Wi-Fi quality, /100' })).toBeTruthy()
    const row = aps.getAllByRole('row')[1]
    const cell = within(row).getAllByRole('cell')[2]
    expect(cell.querySelector(':scope > small')?.textContent).toBe('2 of 3 clients measured')
    const toggle = within(row).getByRole('button', { name: 'Wi-Fi quality on Hall AP: 78 out of 100, 2 of 3 clients measured. Radios and components' })
    expect(toggle.textContent).toBe('78')
    expect(toggle.getAttribute('aria-expanded')).toBe('false')
    fireEvent.click(toggle)
    expect(toggle.getAttribute('aria-expanded')).toBe('true')
    expect(onOpenDevice).not.toHaveBeenCalled()
    const rows = aps.getAllByRole('row')
    // The breakdown is the very next row, before the next access point.
    expect(rows[2].id).toBe(toggle.getAttribute('aria-controls'))
    expect(within(rows[3]).getByRole('rowheader').textContent).toContain('Patio AP')
    const detail = within(within(rows[2]).getByRole('region', { name: 'Wi-Fi quality on Hall AP' }))
    expect(detail.getByText('5 GHz (radio0)')).toBeTruthy()
    expect(detail.getByText('Utilisation').nextSibling?.textContent).toBe('40%')
    expect(detail.getByText('Retries').nextSibling?.textContent).toBe('10.0%')
    expect(detail.getByText('Client experience').nextSibling?.textContent).toBe('80')
    fireEvent.click(toggle)
    expect(aps.getAllByRole('row')).toHaveLength(3)
  })

  it('shows a null Wi-Fi quality as the dash, never a number, and still opens its radios and reason', () => {
    const reason = 'Not computed: 2.4 GHz (radio1) has no retry rate.'
    show({ data: dashboard({ access_points: [
      point(2, { name: 'Hall AP', wifi_quality: quality({ score: null, reason }) }),
      point(3, { name: 'Patio AP' }),
      point(4, { name: 'Shed AP', wifi_quality: quality({ score: null, reason: 'No reading in the last 6 hours.', as_of: null, bucket_start: null, radios: [] }) }),
    ] }) })
    const rows = within(section('Access points')).getAllByRole('row')
    const hall = within(rows[1]).getAllByRole('cell')[2]
    const toggle = within(hall).getByRole('button', { name: 'Wi-Fi quality on Hall AP: not computed, 2 of 3 clients measured. Radios and components' })
    expect(toggle.textContent).toBe('—')
    expect(hall.querySelector(':scope > small')?.textContent).toBe('2 of 3 clients measured')
    fireEvent.click(toggle)
    const detail = within(within(section('Access points')).getByRole('region', { name: 'Wi-Fi quality on Hall AP' }))
    expect(detail.getByText(reason)).toBeTruthy()
    expect(detail.getByText('Utilisation').nextSibling?.textContent).toBe('40%')
    expect(within(rows[2]).getByRole('button', { name: 'Unknown: this controller does not report Wi-Fi quality' })).toBeTruthy()
    const shed = within(rows[3]).getAllByRole('cell')[2]
    expect(within(shed).getByRole('button', { name: 'Unknown: No reading in the last 6 hours.' })).toBeTruthy()
    expect(shed.textContent).not.toMatch(/\d/)
  })

  it('shows five rows and links to the rest', () => {
    show({ data: dashboard({ access_points: [1, 2, 3, 4, 5, 6].map((id) => point(id)) }) })
    const aps = within(section('Access points'))
    expect(aps.getAllByRole('row')).toHaveLength(6)
    fireEvent.click(aps.getByRole('link', { name: 'All 6 access points' }))
    expect(onNavigate).toHaveBeenCalledWith('devices')
  })

  it('shows each section\'s evidence age beside its heading, with a warning once it is older than the refresh allowance plus one bucket', () => {
    const at = (ageMs: number) => {
      const stamp = Date.now() - ageMs
      return dashboard({
        wan: withWAN({}, { freshness: 'fresh', as_of: stamp }).wan,
        access_points: [point(2, { clients: metric({ kind: 'device_clients', value: 7, as_of: stamp }), airtime_pct: metric({ kind: 'ap_airtime_pct', unit: '%', value: 31, as_of: stamp }) })],
      })
    }
    const age = (name: string) => section(name).querySelector('.dash-age')
    // A bucket's as_of is its end, so the newest bucket is up to five minutes old without being late.
    const { unmount } = show({ data: at(300_000) })
    for (const name of ['Internet', 'Access points']) {
      expect(age(name)?.textContent).toBe('updated 5 min ago')
      expect(age(name)?.hasAttribute('data-stale')).toBe(false)
    }
    unmount()

    show({ data: at(7 * 60_000) })
    for (const name of ['Internet', 'Access points']) {
      expect(age(name)?.textContent).toBe('updated 7 min ago')
      expect(age(name)?.hasAttribute('data-stale')).toBe(true)
    }
    // The figures stay in place.
    expect(within(section('Access points')).getAllByRole('cell').slice(0, 2).map((cell) => cell.textContent)).toEqual(['7', '31'])
  })

  it('shows nothing about the age of evidence that is current', () => {
    show({ data: dashboard({ access_points: [point(2, { clients: metric({ kind: 'device_clients', value: 7, as_of: Date.now() - 10_000 }) })] }) })
    expect(section('Access points').querySelector('.dash-age')).toBeNull()
  })

  it('gives an access point whose figure is only last observed its own age, in the row', () => {
    const observed = Date.now() - 12 * 60_000
    show({ data: dashboard({ access_points: [point(2, {
      clients: metric({ kind: 'device_clients', unit: 'stations', value: 3, status: 'last_observed', as_of: observed }),
    })] }) })
    const row = within(section('Access points')).getAllByRole('row')[1]
    expect(within(row).getAllByRole('cell')[0].textContent).toBe('3 last observed 12 min ago')
  })

  it('prints a fractional client average with one decimal, never a positive value as zero, and an observed zero as zero', () => {
    const shown = (value: number) => {
      const { unmount } = show({ data: dashboard({ access_points: [point(2, { clients: metric({ kind: 'device_clients', unit: 'stations', value, points: [{ ts: 1, value }] }) })] }) })
      const text = within(within(section('Access points')).getAllByRole('row')[1]).getAllByRole('cell')[0].textContent
      unmount()
      return text
    }
    expect([0.4, 4.5, 7, 0, 0.01].map(shown)).toEqual(['0.4', '4.5', '7', '0', '< 0.1'])
  })
})

describe('dashboard before its first payload', () => {
  const wait = (ms: number) => act(() => { vi.advanceTimersByTime(ms) })
  beforeEach(() => { vi.useFakeTimers() })
  afterEach(() => { vi.useRealTimers() })

  it('shows nothing for 150 ms, then the final structure, and "Still loading…" only after ten seconds', () => {
    const { container } = render(<DashboardSkeleton error="" onRetry={vi.fn()} />)
    wait(149)
    expect(container.textContent).toBe('')
    expect(screen.queryByRole('region')).toBeNull()

    wait(1)
    for (const name of ['Internet', 'Access points', 'Speed test', 'Recent activity']) expect(section(name)).toBeTruthy()
    expect(container.textContent).not.toMatch(/Still loading/)
    expect(container.querySelector('[role="alert"]')).toBeNull()

    wait(9_849)
    expect(container.textContent).not.toMatch(/Still loading/)
    wait(1)
    expect(container.textContent).toMatch(/Still loading…/)
  })

  it('says why the first request failed, at once, with one Retry that cannot be pressed twice', async () => {
    let finish = () => {}
    const onRetry = vi.fn(() => new Promise<void>((resolve) => { finish = resolve }))
    render(<DashboardSkeleton error="controller unreachable" onRetry={onRetry} />)
    expect(screen.getByRole('alert').textContent).toContain('Dashboard unavailable: controller unreachable')

    const retry = screen.getByRole('button', { name: 'Retry' }) as HTMLButtonElement
    fireEvent.click(retry)
    expect(onRetry).toHaveBeenCalledTimes(1)
    expect(retry.disabled).toBe(true)
    fireEvent.click(retry)
    expect(onRetry).toHaveBeenCalledTimes(1)

    await act(async () => { finish() })
    expect(retry.disabled).toBe(false)
  })
})

describe('dashboard recent activity', () => {
  it('lists the newest five events with their device and severity, and links to Logs', () => {
    const events = Array.from({ length: 7 }, (_, index) => ({
      ...feedEvent(index + 1, index === 0 ? 'error' : 'info', `activity.${index}`), TS: Date.now() / 1000 - index, DeviceID: index === 0 ? 2 : null,
    }))
    show({ data: dashboard({ recent_events: events as never }), devices: [device(1), device(2, { name: 'attic-ap' })] })
    const activity = within(section('Recent activity'))
    const items = activity.getAllByRole('listitem')
    expect(items).toHaveLength(5)
    expect(items[0].textContent).toMatch(/attic-ap.*error.*activity\.0/)
    expect(items[1].textContent).not.toMatch(/info|warning|error/)
    expect(activity.queryByText('activity.5')).toBeNull()

    fireEvent.click(activity.getByRole('link', { name: 'All events' }))
    expect(onNavigate).toHaveBeenCalledWith('logs')
  })

  it('tells an unavailable feed from an empty one', () => {
    const { rerender } = show()
    expect(within(section('Recent activity')).getByText('No events recorded yet.')).toBeTruthy()
    rerender(element({ data: dashboard({ recent_events: null as never }) }))
    expect(within(section('Recent activity')).getByText(/event feed is unavailable/)).toBeTruthy()
  })
})

describe('dashboard columns', () => {
  afterEach(() => { vi.unstubAllGlobals() })

  /** A `matchMedia` whose answer the test changes, as a resize across 1024 px does. */
  const media = (matches: boolean) => {
    const listeners = new Set<() => void>()
    const query = {
      matches,
      addEventListener: (_type: string, listener: () => void) => { listeners.add(listener) },
      removeEventListener: (_type: string, listener: () => void) => { listeners.delete(listener) },
    }
    vi.stubGlobal('matchMedia', () => query)
    return (next: boolean, notify = true) => act(() => {
      query.matches = next
      if (notify) for (const listener of listeners) listener()
    })
  }
  /** The section headings below the fleet summary, in document order. */
  const order = () => screen.getAllByRole('heading', { level: 2 }).map((heading) => heading.textContent).slice(1)
  const oneColumn = ['Needs attention', 'Internet', 'Access points', 'Speed test', 'Recent activity']
  const twoColumns = ['Internet', 'Access points', 'Recent activity', 'Needs attention', 'Speed test']
  const controls = {
    'a Needs attention row': () => within(section('Needs attention')).getByRole('button', { name: /alert\.1/ }),
    'the All events link': () => within(section('Recent activity')).getByRole('link', { name: 'All events' }),
  }

  for (const [name, find] of Object.entries(controls)) {
    for (const wide of [true, false]) {
      it(`keeps focus on ${name} when the width crosses 1024 px ${wide ? 'downwards' : 'upwards'}`, async () => {
        const resize = media(wide)
        show({ data: dashboard({ recent_alert_events: [feedEvent(1, 'warning', 'alert.1'), feedEvent(2, 'warning', 'alert.2')] }) })
        await settled('Recent warnings need review.')
        expect(order()).toEqual(wide ? twoColumns : oneColumn)

        find().focus()
        expect(document.activeElement).toBe(find())
        resize(!wide)
        expect(order()).toEqual(wide ? oneColumn : twoColumns)
        expect(document.activeElement).toBe(find())
      })
    }
  }

  it('keeps focus when a render sees the new width before the change event', async () => {
    const resize = media(true)
    const { rerender } = show({ data: dashboard({ recent_alert_events: [feedEvent(1, 'warning', 'alert.1'), feedEvent(2, 'warning', 'alert.2')] }) })
    await settled('Recent warnings need review.')
    const link = controls['the All events link']
    link().focus()

    resize(false, false)
    rerender(element({ data: dashboard({ recent_alert_events: [feedEvent(1, 'warning', 'alert.1'), feedEvent(2, 'warning', 'alert.2')] }) }))
    expect(order()).toEqual(oneColumn)
    expect(document.activeElement).toBe(link())

    resize(false)
    expect(document.activeElement).toBe(link())
  })

  it('does not focus a row again after an update removed it and it came back', async () => {
    const resize = media(true)
    const both = () => dashboard({ recent_alert_events: [feedEvent(1, 'warning', 'alert.1'), feedEvent(2, 'warning', 'alert.2')] })
    const { rerender } = show({ data: both() })
    await settled('Recent warnings need review.')
    const row = controls['a Needs attention row']
    row().focus()

    // Like WebKit, jsdom fires no focusout when the focused row is removed.
    rerender(element({ data: dashboard({ recent_alert_events: [feedEvent(2, 'warning', 'alert.2')] }) }))
    expect(within(section('Needs attention')).queryByRole('button', { name: /alert\.1/ })).toBeNull()
    expect(document.activeElement).toBe(document.body)
    rerender(element({ data: both() }))
    expect(document.activeElement).toBe(document.body)

    resize(false)
    expect(order()).toEqual(oneColumn)
    expect(document.activeElement).toBe(document.body)
  })
})

describe('dashboard speed test', () => {
  const speedPlanID = `sha256:${'a'.repeat(64)}`
  const plan = (over: Record<string, unknown> = {}) => ({
    plan_id: speedPlanID, provider: 'librespeed', method: 'embedded HTTP', provenance: 'controller-host',
    endpoint: 'https://speed.example', download_endpoint: 'https://speed.example/down',
    upload_endpoint: 'https://speed.example/up', estimated_bytes: 500_000_000, max_duration_seconds: 90, ...over,
  })
  const disclosure = (over: Record<string, unknown> = {}) => ({
    vantage_point: 'controller-host', router_management_calls: false, router_changes: false,
    saturation_warning: 'May temporarily saturate the gateway/WAN.',
    privacy: "Test requests and the controller host's public IP are visible to the provider; measurements remain in the controller database.",
    ...over,
  })
  const running = (over: Record<string, unknown> = {}) => ({
    id: '1'.repeat(32), state: 'running', phase: 'download', progress_percent: 42,
    provider: 'librespeed', method: 'embedded', provenance: 'controller-host', endpoint: 'speed.example',
    estimated_bytes: 400_000_000, created_at: 10, started_at: 11, bytes_downloaded: 30_000_000, bytes_uploaded: 0, ...over,
  })

  it('uses the explicit Run action as plan-bound acknowledgement and keeps exact impact in a popover', async () => {
    const attempts = ['history-newest', 'history-second', 'history-third', 'history-hidden'].map((provider, index) => ({
      id: `${index + 1}`.repeat(32), plan_id: speedPlanID,
      state: 'completed', phase: 'complete', progress_percent: 100,
      provider, method: 'embedded HTTP', provenance: 'controller-host', endpoint: 'https://speed.example',
      estimated_bytes: 500_000_000, created_at: 30 - index, finished_at: 31 - index,
      download_mbps: 100 - index, upload_mbps: 50 - index,
      idle_latency_ms: 10, idle_jitter_ms: 1, loaded_latency_ms: null, loaded_jitter_ms: null,
      bytes_downloaded: 10, bytes_uploaded: 10,
    }))
    mocks.speedTests.mockResolvedValue({ jobs: attempts, active: null, limits: { max_history: 3 }, test: plan(), disclosure: disclosure() })
    mocks.startSpeedTest.mockResolvedValue({
      id: '0123456789abcdef0123456789abcdef', state: 'queued', phase: 'queued', progress_percent: 0,
      provider: 'ookla', method: 'cli', provenance: 'controller-host', endpoint: '',
      estimated_bytes: 500_000_000, created_at: 1, bytes_downloaded: 0, bytes_uploaded: 0,
    })
    show()
    await waitFor(() => expect(mocks.speedTests).toHaveBeenCalledWith(3))
    const speed = await screen.findByRole('group', { name: 'Controller speed test' })
    // The newest result is one line; the three retained attempts sit behind "Previous tests".
    expect(within(section('Speed test')).getByText(/^Last test/).textContent)
      .toMatch(/100\u00a0Mbps down, 50\u00a0Mbps up\. Measured from the controller host, against /)
    // Each attempt names another provider, so the chart shows only the newest one's source.
    expect(screen.getByLabelText(/Throughput history for 1 completed test against history-newest/)).toBeTruthy()
    expect(screen.getAllByText(/history-third/).length).toBeGreaterThan(0)
    expect(screen.queryByText(/history-hidden/)).toBeNull()

    const run = within(speed).getByRole('button', { name: 'Run speed test' }) as HTMLButtonElement
    expect(run.disabled).toBe(false)
    expect(screen.queryByRole('checkbox')).toBeNull()
    expect(screen.queryByRole('button', { name: 'Review speed test' })).toBeNull()
    const consequence = document.getElementById(run.getAttribute('aria-describedby') || '')
    expect(consequence?.textContent).toMatch(
      /librespeed via https:\/\/speed\.example.*controller host.*500\u00a0MB \+ overhead.*up to 90 seconds.*no router calls or changes.*saturate WAN.*public IP/i,
    )

    const impact = within(speed).getByRole('button', { name: 'Impact & consent' })
    expect(document.getElementById(impact.getAttribute('aria-controls') || '')).toBeTruthy()
    expect(impact.getAttribute('aria-expanded')).toBe('false')
    fireEvent.click(impact)
    const dialog = screen.getByRole('dialog', { name: 'Speed test impact & consent' })
    expect(impact.getAttribute('aria-expanded')).toBe('true')
    expect(within(dialog).getByText('https://speed.example')).toBeTruthy()
    expect(within(dialog).getByText('https://speed.example/down')).toBeTruthy()
    expect(within(dialog).getByText('https://speed.example/up')).toBeTruthy()
    expect(within(dialog).getByText('embedded HTTP')).toBeTruthy()
    expect(within(dialog).getByText(/public IP are visible to the provider/)).toBeTruthy()
    expect(within(dialog).getByText(wholeText('About 500\u00a0MB plus protocol overhead', 'dd'))).toBeTruthy()
    expect(within(dialog).getAllByText('false')).toHaveLength(2)
    fireEvent.click(within(dialog).getByRole('button', { name: 'Close speed test impact and consent' }))
    await waitFor(() => expect(document.activeElement).toBe(impact))

    fireEvent.click(run)
    fireEvent.click(run)
    await waitFor(() => expect(mocks.startSpeedTest).toHaveBeenCalledWith(speedPlanID, true))
    expect(mocks.startSpeedTest).toHaveBeenCalledTimes(1)
  })

  it('dismisses mouse-opened impact on pointer leave but pins keyboard and touch activation', async () => {
    mocks.speedTests.mockResolvedValue({
      jobs: [], active: null, limits: { max_history: 3 },
      test: plan({ provider: 'Cloudflare', estimated_bytes: 15_000_000, max_duration_seconds: 30 }),
      disclosure: disclosure({ privacy: "The controller host's public IP is visible to Cloudflare." }),
    })
    show()
    const impact = await screen.findByRole('button', { name: 'Impact & consent' })
    const region = impact.closest('.speedtest-impact') as HTMLElement
    const name = { name: 'Speed test impact & consent' }

    fireEvent.pointerEnter(region, { pointerType: 'mouse' })
    expect(screen.queryByRole('dialog', name)).toBeNull()
    fireEvent.pointerDown(impact, { pointerType: 'mouse' })
    fireEvent.click(impact, { detail: 1 })
    expect(screen.getByRole('dialog', name)).toBeTruthy()
    fireEvent.pointerLeave(region, { pointerType: 'mouse' })
    expect(screen.getByRole('dialog', name)).toBeTruthy()
    fireEvent.pointerEnter(region, { pointerType: 'mouse' })
    await new Promise((resolve) => setTimeout(resolve, HOVER_DISMISS_GRACE_MS + 50))
    expect(screen.getByRole('dialog', name)).toBeTruthy()
    fireEvent.pointerLeave(region, { pointerType: 'mouse' })
    await waitFor(() => expect(screen.queryByRole('dialog', name)).toBeNull())

    fireEvent.click(impact, { detail: 0 })
    const keyboardDialog = screen.getByRole('dialog', name)
    fireEvent.pointerLeave(region, { pointerType: 'mouse' })
    expect(screen.getByRole('dialog', name)).toBe(keyboardDialog)
    fireEvent.keyDown(document, { key: 'Escape' })
    await waitFor(() => expect(document.activeElement).toBe(impact))
    expect(screen.queryByRole('dialog', name)).toBeNull()

    fireEvent.pointerDown(impact, { pointerType: 'touch' })
    fireEvent.click(impact, { detail: 1 })
    fireEvent.pointerLeave(region, { pointerType: 'mouse' })
    expect(screen.getByRole('dialog', name)).toBeTruthy()
    fireEvent.pointerDown(document.body)
    expect(screen.queryByRole('dialog', name)).toBeNull()
  })

  it('never invents absent safety disclosures, offers no consent for a partial plan, and keeps Run disabled', async () => {
    mocks.speedTests.mockResolvedValue({
      jobs: [], active: null, limits: { max_history: 3 },
      test: plan({ estimated_bytes: 15_000_000, max_duration_seconds: 30 }),
      disclosure: disclosure({ router_management_calls: undefined, router_changes: undefined, saturation_warning: 'May saturate the WAN.', privacy: '' }),
    })
    show()

    expect(await screen.findByText(/safety disclosures are unavailable or incomplete/)).toBeTruthy()
    expect(document.getElementById(screen.getByRole('button', { name: 'Run speed test' }).getAttribute('aria-describedby') || '')?.textContent)
      .toMatch(/privacy disclosure unavailable/i)
    expect(screen.queryByRole('button', { name: 'Impact & consent' })).toBeNull()
    expect((screen.getByRole('button', { name: 'Run speed test' }) as HTMLButtonElement).disabled).toBe(true)
    expect(mocks.startSpeedTest).not.toHaveBeenCalled()
  })

  it('after the provider is saved, keeps Run disabled until the new disclosure is read, through a failed read', async () => {
    const provider: Record<string, unknown> = { provider: 'cloudflare', server_url: '', revision: 0, changed_at: null, changed_by: '' }
    const offer = (endpoint: string, next = provider) => ({
      jobs: [], active: null, limits: { max_history: 3 }, provider: next,
      test: plan({ provider: endpoint.includes('cloudflare') ? 'Cloudflare' : 'LibreSpeed', endpoint }), disclosure: disclosure(),
    })
    const libre = { ...provider, provider: 'librespeed', server_url: 'https://speed.example.net/', revision: 1, changed_at: 5, changed_by: 'owner' }
    mocks.speedTests.mockResolvedValueOnce(offer('https://speed.cloudflare.com'))
    mocks.reauthenticate.mockResolvedValue({})
    mocks.setSpeedTestProvider.mockResolvedValue({ ...libre, changed: true })
    render(<Dashboard data={dashboard()} devices={[device(1)]} devicesLoaded onNavigate={onNavigate} onOpenDevice={onOpenDevice} role="owner" />)
    const run = await screen.findByRole('button', { name: 'Run speed test' }) as HTMLButtonElement
    expect(run.disabled).toBe(false)

    // The read after Save fails: the old disclosure is gone and Run stays disabled, with Retry.
    mocks.speedTests.mockRejectedValueOnce(new Error('network down'))
    fireEvent.click(screen.getByRole('button', { name: 'Change provider' }))
    fireEvent.click(screen.getByRole('radio', { name: /LibreSpeed/ }))
    fireEvent.change(screen.getByLabelText('LibreSpeed server address'), { target: { value: 'https://speed.example.net/' } })
    fireEvent.change(screen.getByLabelText('Your controller password'), { target: { value: 'p' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save provider' }))
    expect(await screen.findByText('The new provider’s disclosure could not be read; Retry below.')).toBeTruthy()
    expect(screen.queryByText(/speed\.cloudflare\.com/)).toBeNull()
    expect((screen.getByRole('button', { name: 'Run speed test' }) as HTMLButtonElement).disabled).toBe(true)
    expect(screen.queryByRole('button', { name: 'Impact & consent' })).toBeNull()
    // The provider line already names the saved provider, and the earlier provider's alert or line is gone.
    expect(screen.getByText(/^Provider:/).textContent).toContain('LibreSpeed at https://speed.example.net/')

    mocks.speedTests.mockResolvedValue(offer('https://speed.example.net/', libre))
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    await waitFor(() => expect((screen.getByRole('button', { name: 'Run speed test' }) as HTMLButtonElement).disabled).toBe(false))
    expect(document.getElementById(screen.getByRole('button', { name: 'Run speed test' }).getAttribute('aria-describedby') || '')?.textContent)
      .toMatch(/^LibreSpeed via https:\/\/speed\.example\.net\//)
    expect(mocks.startSpeedTest).not.toHaveBeenCalled()
  })

  it('after a Run refused as a changed plan, keeps Run disabled until a fresh disclosure is read, through a failed read', async () => {
    const offer = { jobs: [], active: null, limits: { max_history: 3 }, test: plan(), disclosure: disclosure() }
    mocks.speedTests.mockResolvedValueOnce(offer).mockRejectedValueOnce(new Error('network down'))
    mocks.startSpeedTest.mockRejectedValue(new ApiError(409, 'the speed test plan changed; review the new plan and confirm again'))
    show()
    fireEvent.click(await screen.findByRole('button', { name: 'Run speed test' }))

    expect(await screen.findByText('The new provider’s disclosure could not be read; Retry below.')).toBeTruthy()
    const run = screen.getByRole('button', { name: 'Run speed test' }) as HTMLButtonElement
    expect(run.disabled).toBe(true)
    fireEvent.click(run)
    expect(mocks.startSpeedTest).toHaveBeenCalledTimes(1)

    mocks.speedTests.mockResolvedValue(offer)
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    await waitFor(() => expect((screen.getByRole('button', { name: 'Run speed test' }) as HTMLButtonElement).disabled).toBe(false))
  })

  it('refreshes server truth when another tab wins the start race', async () => {
    const offer = { test: plan({ method: 'embedded', estimated_bytes: 400_000_000 }), limits: { max_history: 3 },
      disclosure: disclosure({ saturation_warning: 'May saturate the WAN.', privacy: 'Public IP is visible to the provider.' }) }
    const active = running({ id: '4'.repeat(32), phase: 'latency', progress_percent: 15, created_at: Date.now(), bytes_downloaded: 0 })
    const completed = { ...active, state: 'completed', phase: 'complete', progress_percent: 100, finished_at: Date.now() }
    mocks.speedTests
      .mockResolvedValueOnce({ ...offer, jobs: [], active: null })
      .mockResolvedValueOnce({ ...offer, jobs: [active], active })
      .mockResolvedValue({ ...offer, jobs: [completed], active: null })
    mocks.startSpeedTest.mockRejectedValue(new Error('a speed test is already active'))
    show()

    fireEvent.click(await screen.findByRole('button', { name: 'Run speed test' }))

    const progress = await screen.findByRole('progressbar', { name: 'Controller speed test progress' })
    expect(progress.getAttribute('aria-valuetext')).toContain('latency')
    expect(mocks.speedTests).toHaveBeenCalledTimes(2)
    const retry = await screen.findByRole('button', { name: 'Run speed test' }, { timeout: 2_500 }) as HTMLButtonElement
    expect(retry.disabled).toBe(false)
    expect(mocks.startSpeedTest).toHaveBeenCalledTimes(1)
  })

  it('shows controller provenance, progress, cancellation and result history', async () => {
    const active = running({ download_mbps: 321.4 })
    const completed = running({
      id: '2'.repeat(32), state: 'completed', phase: 'complete', progress_percent: 100,
      created_at: 1, started_at: 2, finished_at: 3,
      download_mbps: 200, upload_mbps: 40, idle_latency_ms: 9, idle_jitter_ms: 1.5,
      loaded_latency_ms: null, loaded_jitter_ms: null, bytes_downloaded: 200_000_000, bytes_uploaded: 40_000_000,
    })
    mocks.speedTests.mockResolvedValue({ jobs: [active, completed], active, limits: { max_history: 3 } })
    mocks.cancelSpeedTest.mockResolvedValue({ ...active, state: 'cancelling', phase: 'cancelling' })
    show()

    const progress = await screen.findByRole('progressbar', { name: 'Controller speed test progress' })
    expect(progress.getAttribute('aria-valuenow')).toBe('42')
    expect(screen.getByText(/librespeed.*embedded.*controller-host.*download.*speed\.example/)).toBeTruthy()
    expect(screen.getByText('Loaded latency')).toBeTruthy()
    expect(screen.getByRole('meter', { name: 'Download throughput' }).getAttribute('aria-valuetext')).toBe('200\u00a0Mbps')
    expect(screen.getByRole('meter', { name: 'Upload throughput' }).getAttribute('aria-valuetext')).toBe('40\u00a0Mbps')
    expect(screen.getByText(wholeText('Idle 9.0\u00a0ms latency · 1.5\u00a0ms jitter', '.speedtest-responsiveness > span'))).toBeTruthy()
    expect(screen.getByText('Loaded unavailable')).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    await waitFor(() => expect(mocks.cancelSpeedTest).toHaveBeenCalledWith(active.id))
  })

  it('does not let an older poll erase a newer cancellation state', async () => {
    const active = running({ id: '3'.repeat(32), phase: 'upload', progress_percent: 70, bytes_uploaded: 10_000_000 })
    const collection = {
      jobs: [active], active, limits: { max_history: 3 },
      test: plan({ method: 'embedded', estimated_bytes: 400_000_000 }),
      disclosure: disclosure({ saturation_warning: '', privacy: '' }),
    }
    let resolveLate!: (value: unknown) => void
    const late = new Promise((resolve) => { resolveLate = resolve })
    mocks.speedTests.mockResolvedValueOnce(collection).mockReturnValueOnce(late).mockReturnValue(new Promise(() => {}))
    mocks.cancelSpeedTest.mockResolvedValue({ ...active, state: 'cancelling', phase: 'cancelling' })
    show()
    await screen.findByRole('progressbar', { name: 'Controller speed test progress' })
    await waitFor(() => expect(mocks.speedTests).toHaveBeenCalledTimes(2), { timeout: 1_500 })

    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    await waitFor(() => expect(mocks.cancelSpeedTest).toHaveBeenCalledWith(active.id))
    await act(async () => {
      resolveLate({ ...collection, jobs: [], active: null })
      await Promise.resolve()
    })

    const progress = screen.getByRole('progressbar', { name: 'Controller speed test progress' })
    expect(progress.getAttribute('aria-valuetext')).toContain('cancelling')
  })

  it('reports a failed request with a Retry, without hiding the rest of the dashboard', async () => {
    mocks.speedTests.mockRejectedValueOnce(new Error('speed store unavailable'))
      .mockResolvedValue({ jobs: [], active: null, limits: { max_history: 3 }, test: plan(), disclosure: disclosure() })
    show()
    const speed = within(section('Speed test'))
    expect((await speed.findByRole('alert')).textContent).toContain('Speed test unavailable: speed store unavailable')
    expect(section('Internet')).toBeTruthy()

    fireEvent.click(speed.getByRole('button', { name: 'Retry' }))
    expect(await speed.findByText('No speed test has been run yet.')).toBeTruthy()
    expect(speed.queryByRole('alert')).toBeNull()
  })

  const usable = (id: string) => ({ usable: true, job_id: id as string | null, reason: '' })
  const unusable = (reason: string, id: string | null = null) => ({ usable: false, job_id: id, reason })

  it('compares the last test with the plan it ran under, as a whole share, and says what the alert does with it', async () => {
    const completed = running({
      id: '4'.repeat(32), state: 'completed', phase: 'complete', progress_percent: 100, finished_at: 3, measured_finished_at: 3, provider: 'Cloudflare', endpoint: 'https://speed.cloudflare.com',
      download_mbps: 399.95, upload_mbps: 50, contracted_download_mbps: 500, contracted_upload_mbps: 50, contracted_plan_revision: 7000,
    })
    const ranUnder = { download_mbps: 500, upload_mbps: 50, updated_at: 7000, updated_by: 'owner' }
    const cleared = { download_mbps: null, upload_mbps: null, updated_at: 9500, updated_by: 'owner' }
    const showWith = async (job: ReturnType<typeof running>, plan: typeof ranUnder | typeof cleared, evidence: ReturnType<typeof unusable>, share = /79% of the 500.Mbps plan/) => {
      mocks.speedTests.mockResolvedValueOnce({ jobs: [job], active: null, limits: { max_history: 3 }, contracted_plan: plan, below_plan_evidence: evidence })
      const view = show()
      expect((await screen.findByText(/^Last test/)).textContent).toMatch(share)
      return view
    }
    // The alert uses it and nothing was skipped: nothing to add.
    let view = await showWith(completed, ranUnder, usable(completed.id))
    expect(screen.queryByText(/below-plan alert/)).toBeNull()
    view.unmount()
    // The plan changed since: the shares are of the old plan, and the next step is a new test.
    view = await showWith(completed, { ...ranUnder, updated_at: 9000 }, unusable('The contracted plan changed after the latest completed test'))
    expect(screen.getByText(/These shares use the plan in force at .*not the current one\. Run a test under the current plan/)).toBeTruthy()
    view.unmount()
    // The plan cleared since.
    view = await showWith(completed, cleared, unusable('No internet plan is set'))
    expect(screen.getByText(/The plan has been cleared since this test.*Set a plan and run a new test/)).toBeTruthy()
    view.unmount()
    // No plan when it ran and none now: the next step is setting one.
    view = await showWith(running({ ...completed, contracted_download_mbps: null, contracted_upload_mbps: null, contracted_plan_revision: 0 }), cleared, unusable('No internet plan is set'), /400.Mbps down/)
    expect(screen.getByText(/No internet plan is set\. Set one in Settings → Site/)).toBeTruthy()
    view.unmount()
    // Under the plan in force, the controller decides freshness by its own clock and says why it waits.
    view = await showWith(completed, ranUnder, unusable('The latest completed speed test is more than 24 hours old; a stale test is never evidence', completed.id))
    expect(screen.getByText('The latest completed speed test is more than 24 hours old; a stale test is never evidence.')).toBeTruthy()
    view.unmount()
    // A decision about another test (one completed after this history was read) is never shown beside this one.
    await showWith(completed, ranUnder, unusable('The latest completed test measured no rate the plan sets', 'f'.repeat(32)))
    expect(screen.queryByText(/measured no rate/)).toBeNull()
  })

  it('follows a newest attempt that did not complete with the latest completed result the alert reads', async () => {
    const completed = running({
      id: '5'.repeat(32), state: 'completed', phase: 'complete', progress_percent: 100, finished_at: 3, measured_finished_at: 3, provider: 'Cloudflare', endpoint: 'https://speed.cloudflare.com',
      download_mbps: 180, upload_mbps: 45, contracted_download_mbps: 300, contracted_upload_mbps: 50, contracted_plan_revision: 7000,
    })
    const failed = running({ id: '6'.repeat(32), state: 'failed', phase: 'failed', finished_at: 4, error: 'upload timed out' })
    const plan = { download_mbps: 300, upload_mbps: 50, updated_at: 7000, updated_by: 'owner' }
    const showWith = (jobs: ReturnType<typeof running>[], evidence: ReturnType<typeof unusable>, contracted = plan) => {
      mocks.speedTests.mockResolvedValueOnce({ jobs, active: null, limits: { max_history: 3 }, contracted_plan: contracted, below_plan_evidence: evidence })
      return show()
    }
    let view = showWith([failed, completed], usable(completed.id))
    expect((await screen.findByText(/^Last test/)).textContent).toMatch(/did not complete: upload timed out/)
    expect(screen.getByText(/^Latest completed test/).textContent).toMatch(/60% of the 300.Mbps plan/)
    expect(screen.getByText(/The .* result qualifies for below-plan alerts\. The .* attempt did not finish\./)).toBeTruthy()
    view.unmount()

    // The controller does not count it (here, a finish later than its clock): the card never says it qualifies.
    view = showWith([failed, completed], unusable('The latest completed speed test has no usable finish time; check the controller clock', completed.id))
    await screen.findByText(/^Latest completed test/)
    expect(screen.queryByText(/qualifies for/)).toBeNull()
    expect(screen.getByText(/no usable finish time; check the controller clock\./)).toBeTruthy()
    view.unmount()

    // A completed test from before a plan change is not what the alert uses, even after a failed attempt.
    view = showWith([failed, completed], unusable('The contracted plan changed', completed.id), { ...plan, updated_at: 9000 })
    await screen.findByText(/^Latest completed test/)
    expect(screen.queryByText(/qualifies for/)).toBeNull()
    expect(screen.getByText(/Run a test under the current plan/)).toBeTruthy()
    view.unmount()

    // None of the fetched attempts completed: the card does not imply an older completion exists.
    showWith([failed], unusable('No completed speed test is in the retained history'))
    await screen.findByText(/^Last test/)
    expect(screen.queryByText(/^Latest completed test/)).toBeNull()
    expect(screen.getByText(/No completed test appears in these recent attempts\. The below-plan alert uses only completed tests/)).toBeTruthy()
  })
})
