import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { Dashboard, DashboardMetric, Device, Point, Series } from '../lib/api'
import { ReachabilityStrip, Statistics } from './Statistics'
import { alignChartPoints } from '../components/Chart'

const apiMocks = vi.hoisted(() => ({
  dashboard: vi.fn(),
  devices: vi.fn(),
  deviceSeries: vi.fn(),
  stats: vi.fn(),
  speedTests: vi.fn(),
}))

vi.mock('../lib/api', async (importOriginal) => {
  const original = await importOriginal<typeof import('../lib/api')>()
  return { ...original, api: { ...original.api, ...apiMocks } }
})

vi.mock('../components/Chart', async (importOriginal) => ({
  // The real bucket aligner; only the uPlot canvas is replaced.
  alignChartPoints: (await importOriginal<typeof import('../components/Chart')>()).alignChartPoints,
  TimeChart: ({ label, points }: { label: string; points: Array<{ avg: number | null }> }) => (
    <div
      data-testid={`chart-${label}`}
      data-missing={points.filter((point) => point.avg == null).length}
      data-observed={points.filter((point) => point.avg != null).length}
    >
      {label} chart
    </div>
  ),
  ago: () => 'recently',
  fmt: {
    bytesPerSec: (value: number) => `${value} B/s`,
    percent: (value: number) => `${value}%`,
    plain: (value: number) => String(value),
    dbm: (value: number) => `${value} dBm`,
  },
}))

const device: Device = {
  id: 7,
  mac: '02:00:00:00:00:07',
  name: 'Office gateway',
  host: '192.0.2.1',
  role: 'gateway',
  adopted: true,
  adopted_at: 1_700_000_000_000,
  class: 'router',
  firmware: 'OpenWrt 24.10',
  last_seen: 1_700_000_000_000,
  poll_state: 'ready',
  status: 'online',
}

function metric(kind: string): DashboardMetric {
  return {
    kind,
    unit: '',
    meaning: kind,
    status: 'fresh',
    value: 1,
    as_of: 1_700_000_000_000,
    points: [],
  }
}

function dashboard(seriesKey: string | null = 'wan-proof-key'): Dashboard {
  return {
    devices: { total: 1, online: 1, offline: 0, pending: 0, paused: 0, unknown: 0 },
    wireless_clients: 0,
    wireless_clients_complete: true,
    known_devices: 0,
    active_devices: 0,
    upstream_devices: 0,
    unscoped_devices: 0,
    scoped_counts_known: true,
    gateway_uplinks: [{ device_id: 7, name: 'Office gateway', state: 'up' }],
    focused_devices: 0,
    quiesced_devices: 0,
    recent_events: [],
    recent_alert_events: [],
    series_count: 1,
    access_points: [],
    wan: {
      target: '1.1.1.1',
      probe: 'icmp',
      freshness: 'fresh',
      as_of: 1_700_000_000_000,
      gateway: {
        device_id: 7,
        name: 'Office gateway',
        route_interface: 'pppoe-wan',
        series_key: seriesKey,
      },
      resolution: '5m',
      bucket_ms: 300_000,
      from: 1_699_999_700_000,
      to: 1_700_000_000_000,
      metrics: {
        download_bps: metric('iface_rx_bps'),
        upload_bps: metric('iface_tx_bps'),
        latency_ms: metric('site_wan_latency_ms'),
        loss_pct: metric('site_wan_loss_pct'),
        reachable: metric('site_wan_up'),
      },
    },
  }
}

function storedSeries(kind: string, deviceID: number, key: string, from: number, to: number): Series {
  const resolution = to - from > 7 * 24 * 60 * 60 ? '1h' : '5m'
  const step = resolution === '1h' ? 3_600 : 300
  const ts = Math.ceil(from / step) * step
  return {
    device_id: deviceID,
    kind,
    key,
    resolution,
    points: ts < to ? [{ ts, avg: 1, min: 1, max: 1, cnt: 1 }] : [],
  }
}

describe('Statistics', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    window.history.replaceState(null, '', '/statistics')
    apiMocks.dashboard.mockResolvedValue(dashboard())
    apiMocks.devices.mockResolvedValue({ devices: [device] })
    apiMocks.deviceSeries.mockResolvedValue({ series: { sys_load1: [''] } })
    apiMocks.stats.mockImplementation(storedSeries)
    apiMocks.speedTests.mockResolvedValue({
      jobs: [], active: null, limits: { max_history: 500 },
      contracted_plan: { download_mbps: null, upload_mbps: null, updated_at: 0, updated_by: '' },
    })
  })

  it('requests WAN traffic only with the server-proved series key', async () => {
    render(<Statistics />)

    expect(await screen.findByRole('heading', { name: 'Internet history' })).toBeTruthy()
    await waitFor(() => expect(apiMocks.stats).toHaveBeenCalledWith(
      'iface_rx_bps',
      7,
      'wan-proof-key',
      expect.any(Number),
      expect.any(Number),
    ))
    expect(apiMocks.stats).toHaveBeenCalledWith(
      'iface_tx_bps',
      7,
      'wan-proof-key',
      expect.any(Number),
      expect.any(Number),
    )
    // Device selection and its catalogue load commit separately from WAN queries.
    await waitFor(() => expect(apiMocks.deviceSeries).toHaveBeenCalledWith(7))
    expect(apiMocks.stats.mock.calls.some((call) => call[2] === 'pppoe-wan')).toBe(false)

    const downloadCall = apiMocks.stats.mock.calls.find((call) => call[0] === 'iface_rx_bps')
    expect(downloadCall?.[4] - downloadCall?.[3]).toBe(6 * 60 * 60)
    expect(screen.getByRole('button', { name: '6 hours' }).getAttribute('aria-pressed')).toBe('true')
  })

  it('renders proved WAN history while waiting for the selected device catalogue', async () => {
    let resolveCatalog!: (value: { series: Record<string, string[]> }) => void
    apiMocks.deviceSeries.mockReturnValueOnce(new Promise((resolve) => { resolveCatalog = resolve }))

    render(<Statistics />)

    await waitFor(() => expect(apiMocks.deviceSeries).toHaveBeenCalledWith(7))
    await waitFor(() => expect(screen.getByTestId('chart-Download traffic').getAttribute('data-observed')).toBe('1'))
    expect(apiMocks.stats).toHaveBeenCalledWith(
      'iface_rx_bps', 7, 'wan-proof-key', expect.any(Number), expect.any(Number),
    )
    expect(apiMocks.stats.mock.calls.some((call) => call[2] === 'pppoe-wan')).toBe(false)
    expect(apiMocks.stats.mock.calls.some((call) => call[0] === 'sys_load1')).toBe(false)
    expect(screen.queryByTestId('chart-Load average')).toBeNull()

    await act(async () => { resolveCatalog({ series: { sys_load1: [''] } }) })

    await waitFor(() => expect(apiMocks.stats).toHaveBeenCalledWith(
      'sys_load1', 7, '', expect.any(Number), expect.any(Number),
    ))
    await waitFor(() => expect(screen.getByTestId('chart-Load average').getAttribute('data-observed')).toBe('1'))
    expect(screen.getByTestId('chart-Download traffic').getAttribute('data-observed')).toBe('1')
  })

  it('keeps partial history neutral, with the misreading caveat on screen and the detail behind popovers', async () => {
    render(<Statistics />)
    await waitFor(() => expect(screen.getByTestId('chart-Download traffic').getAttribute('data-observed')).toBe('1'))
    expect(screen.getByText('Blank intervals are missing observations, not zero traffic or downtime.')).toBeTruthy()
    expect(screen.getAllByText('History gaps').length).toBeGreaterThan(0)
    expect(screen.queryByRole('alert')).toBeNull()

    fireEvent.click(screen.getByRole('button', { name: 'What is this? Download traffic' }))
    const what = screen.getByRole('dialog', { name: 'Download traffic' })
    expect(what.textContent).toMatch(/1 of \d+ completed intervals have stored samples/)
    expect(what.textContent).toContain('blank space does not mean zero activity or downtime')
    expect(what.textContent).toContain('bits per second')

    fireEvent.click(screen.getByRole('button', { name: 'Why? About these charts' }))
    const why = screen.getByRole('dialog', { name: 'About these charts' })
    expect(why.textContent).toContain('Keep the controller running and its devices reachable')
    expect(why.textContent).toContain('Past gaps cannot be filled retrospectively')
  })

  it('puts the latest reading and its age in each chart header, flagging an old one', async () => {
    const now = Math.floor(Date.now() / 1000)
    apiMocks.dashboard.mockResolvedValue(dashboard(null))
    apiMocks.stats.mockImplementation((kind: string, deviceID: number, key: string, from: number, to: number) => {
      const series = storedSeries(kind, deviceID, key, from, to)
      // Latency is current; loss stopped being stored two hours ago.
      const ts = kind === 'site_wan_loss_pct' ? Math.floor((now - 2 * 3600) / 300) * 300 : Math.floor(now / 300) * 300 - 300
      const value = kind === 'site_wan_latency_ms' ? 18.25 : kind === 'site_wan_loss_pct' ? 0.25 : 1
      return Promise.resolve({ ...series, points: [{ ts, avg: value, min: value, max: value, cnt: 3 }] })
    })
    render(<Statistics />)

    const latency = (await screen.findByRole('heading', { name: 'ICMP latency' })).closest('article')!
    await waitFor(() => expect(latency.querySelector('.statistics-latest strong')?.textContent).toBe('18.3\u00a0ms'))
    expect(latency.querySelector('time')?.textContent).toMatch(/^(now|\d+ s ago|\d+ min ago)$/)
    expect(latency.textContent).not.toContain('Updated')

    const loss = screen.getByRole('heading', { name: 'ICMP loss' }).closest('article')!
    expect(loss.querySelector('.statistics-latest strong')?.textContent).toBe('0.3%')
    expect(loss.querySelector('time')?.textContent).toMatch(/^Updated (1|2) h ago$/)
  })

  it('opens on the range in the link, and a slower answer for an older range never replaces the newer one', async () => {
    window.history.replaceState(null, '', '/statistics?range=7d')
    const pending: Array<{ span: number; resolve: () => void }> = []
    apiMocks.stats.mockImplementation((kind: string, deviceID: number, key: string, from: number, to: number) =>
      new Promise<Series>((resolve) => {
        pending.push({ span: to - from, resolve: () => resolve(storedSeries(kind, deviceID, key, from, to)) })
      }))
    render(<Statistics />)

    expect(screen.getByRole('button', { name: '7 days' }).getAttribute('aria-pressed')).toBe('true')
    await waitFor(() => expect(pending.some((request) => request.span === 7 * 86400)).toBe(true))

    fireEvent.click(screen.getByRole('button', { name: '24 hours' }))
    expect(window.location.search).toBe('?range=24h')
    await waitFor(() => expect(pending.some((request) => request.span === 86400)).toBe(true))

    await act(async () => { pending.filter((request) => request.span === 86400).forEach((request) => request.resolve()) })
    await act(async () => { pending.filter((request) => request.span === 7 * 86400).forEach((request) => request.resolve()) })

    // 24 hours of five-minute intervals is 287 or 288; the late 7-day answer would claim about 2,016.
    const download = screen.getByRole('heading', { name: 'Download traffic' }).closest('article')!
    await waitFor(() => expect(download.textContent).toContain('History gaps'))
    fireEvent.click(screen.getByRole('button', { name: 'What is this? Download traffic' }))
    expect(screen.getByRole('dialog', { name: 'Download traffic' }).textContent).toMatch(/1 of 28[78] completed intervals/)
  })

  it('does not invent a WAN interface when the dashboard has no exact series match', async () => {
    apiMocks.dashboard.mockResolvedValue(dashboard(null))

    render(<Statistics />)

    expect(await screen.findByText(/WAN throughput is unavailable because the route-interface name/)).toBeTruthy()
    await waitFor(() => expect(apiMocks.stats).toHaveBeenCalledWith(
      'site_wan_latency_ms',
      7,
      '',
      expect.any(Number),
      expect.any(Number),
    ))
    expect(apiMocks.stats.mock.calls.some((call) => call[0] === 'iface_rx_bps' || call[0] === 'iface_tx_bps')).toBe(false)
    expect(screen.queryByRole('heading', { name: 'Download traffic' })).toBeNull()
    expect(screen.queryByRole('heading', { name: 'Upload traffic' })).toBeNull()
    expect(screen.getByText(/ICMP history remains independent/)).toBeTruthy()
  })

  it('keeps successful metrics visible when one stored-series request fails', async () => {
    apiMocks.dashboard.mockResolvedValue(dashboard(null))
    apiMocks.stats.mockImplementation((kind, deviceID, key, from, to) => {
      if (kind === 'site_wan_loss_pct') return Promise.reject(new Error('rollup unavailable'))
      return Promise.resolve(storedSeries(kind, deviceID, key, from, to))
    })

    render(<Statistics />)

    expect(await screen.findByText(/1 Internet metric request failed/)).toBeTruthy()
    expect(screen.getByText(/Refresh failed: rollup unavailable/)).toBeTruthy()
    expect(screen.getByTestId('chart-ICMP latency').textContent).toContain('ICMP latency chart')
    expect(screen.getByText(/Successful series are current/)).toBeTruthy()
  })

  it.each(['gateway', 'interface'] as const)('does not relabel old WAN data after a %s change and failed refresh', async (change) => {
    render(<Statistics />)
    await waitFor(() => expect(screen.getByTestId('chart-Download traffic').getAttribute('data-observed')).toBe('1'))
    await waitFor(() => expect((screen.getByRole('button', { name: 'Refresh' }) as HTMLButtonElement).disabled).toBe(false))

    const next = dashboard(change === 'interface' ? 'new-wan-key' : 'wan-proof-key')
    if (change === 'gateway') {
      next.wan.gateway = { ...next.wan.gateway!, device_id: 8, name: 'Replacement gateway' }
    } else {
      next.wan.gateway = { ...next.wan.gateway!, route_interface: 'new-wan-key' }
    }
    apiMocks.dashboard.mockResolvedValue(next)
    let rejectSource!: (reason: Error) => void
    const replacement = new Promise<Series>((_resolve, reject) => { rejectSource = reject })
    apiMocks.stats.mockImplementation((kind, deviceID, key, from, to) =>
      deviceID === 8 || key === 'new-wan-key' ? replacement : storedSeries(kind, deviceID, key, from, to))

    fireEvent.click(screen.getByRole('button', { name: 'Refresh' }))
    await waitFor(() => expect(apiMocks.stats).toHaveBeenCalledWith(
      'iface_rx_bps', next.wan.gateway!.device_id, next.wan.gateway!.series_key,
      expect.any(Number), expect.any(Number),
    ))
    expect(screen.getByTestId('chart-Download traffic').getAttribute('data-observed')).toBe('0')
    expect(screen.getByTestId('chart-Upload traffic').getAttribute('data-observed')).toBe('0')
    expect(screen.getByTestId('chart-ICMP latency').getAttribute('data-observed')).toBe(change === 'gateway' ? '0' : '1')
    expect(screen.getByRole('img', { name: /^ICMP reachability:/ }).getAttribute('aria-label')).toContain(
      change === 'gateway' ? 'no stored buckets' : '1 all-reply bucket',
    )

    rejectSource(new Error('replacement source unavailable'))
    await screen.findByText(new RegExp(`${change === 'gateway' ? 5 : 2} Internet metric requests failed`))
    expect(screen.getByTestId('chart-Download traffic').getAttribute('data-observed')).toBe('0')
    expect(screen.getByTestId('chart-Upload traffic').getAttribute('data-observed')).toBe('0')
    expect(screen.queryByText(/Last successful response retained/)).toBeNull()
  })

  it('does not reuse percentage history when the memory source changes to bytes', async () => {
    apiMocks.deviceSeries.mockResolvedValue({ series: { sys_mem_pct: [''] } })
    render(<Statistics />)
    await waitFor(() => expect(screen.getByTestId('chart-Memory in use').getAttribute('data-observed')).toBe('1'))
    await waitFor(() => expect((screen.getByRole('button', { name: 'Refresh' }) as HTMLButtonElement).disabled).toBe(false))

    apiMocks.deviceSeries.mockResolvedValue({ series: { sys_mem_used: [''] } })
    let rejectSource!: (reason: Error) => void
    const replacement = new Promise<Series>((_resolve, reject) => { rejectSource = reject })
    apiMocks.stats.mockImplementation((kind, deviceID, key, from, to) =>
      kind === 'sys_mem_used' ? replacement : storedSeries(kind, deviceID, key, from, to))
    fireEvent.click(screen.getByRole('button', { name: 'Refresh' }))
    await waitFor(() => expect(apiMocks.stats).toHaveBeenCalledWith(
      'sys_mem_used', 7, '', expect.any(Number), expect.any(Number),
    ))
    expect(screen.getByTestId('chart-Memory in use').getAttribute('data-observed')).toBe('0')
    rejectSource(new Error('memory source unavailable'))
    await screen.findByText(/Refresh failed: memory source unavailable/)
    expect(screen.getByTestId('chart-Memory in use').getAttribute('data-observed')).toBe('0')
    expect(screen.queryByText(/Last successful response retained/)).toBeNull()
  })

  it('retains recorded data when a refresh fails for the same source', async () => {
    render(<Statistics />)
    await waitFor(() => expect(screen.getByTestId('chart-Download traffic').getAttribute('data-observed')).toBe('1'))
    await waitFor(() => expect((screen.getByRole('button', { name: 'Refresh' }) as HTMLButtonElement).disabled).toBe(false))
    apiMocks.stats.mockRejectedValue(new Error('temporary storage failure'))
    fireEvent.click(screen.getByRole('button', { name: 'Refresh' }))

    await screen.findByText(/5 Internet metric requests failed/)
    expect(screen.getByTestId('chart-Download traffic').getAttribute('data-observed')).toBe('1')
    expect(screen.getByRole('img', { name: /^ICMP reachability:/ }).getAttribute('aria-label')).toContain('1 all-reply bucket')
    expect(screen.getAllByText(/Last successful response retained/).length).toBeGreaterThan(0)
  })
})

describe('alignChartPoints', () => {
  it('inserts explicit null buckets instead of turning missing evidence into zero', () => {
    const observed: Point[] = [
      { ts: 0, avg: 12, min: 10, max: 14, cnt: 2 },
      { ts: 600, avg: 18, min: 17, max: 19, cnt: 2 },
    ]
    const aligned = alignChartPoints(observed, [0, 1_200], '5m')

    expect(aligned.map((point) => point.ts)).toEqual([0, 300, 600, 900])
    expect(aligned.map((point) => point.avg)).toEqual([12, null, 18, null])
    expect(aligned[1]).toEqual({ ts: 300, avg: null, min: null, max: null, cnt: 0 })
  })
})

describe('ReachabilityStrip', () => {
  it('distinguishes mixed replies from all-replied, no-reply, and missing buckets', () => {
    const points: Point[] = [
      { ts: 0, avg: 1, min: 1, max: 1, cnt: 3 },
      { ts: 300, avg: 0.5, min: 0, max: 1, cnt: 2 },
      { ts: 600, avg: 0, min: 0, max: 0, cnt: 3 },
    ]

    render(<ReachabilityStrip
      loaded={{
        data: {
          device_id: 7,
          kind: 'site_wan_up',
          key: '',
          resolution: '5m',
          points,
        },
        range: '24h',
        window: [0, 1_200],
      }}
      requestedRange="24h"
      loading={false}
    />)

    expect(screen.getByRole('img').getAttribute('aria-label')).toBe(
      'ICMP reachability: 1 all-reply bucket, 1 mixed-reply bucket, 1 no-reply bucket, and 1 missing bucket.',
    )
    expect(screen.getByText('All replied · 1')).toBeTruthy()
    expect(screen.getByText('Mixed replies · 1')).toBeTruthy()
    expect(screen.getByText('No replies · 1')).toBeTruthy()
    expect(screen.getByText('Missing · 1')).toBeTruthy()
  })
})
