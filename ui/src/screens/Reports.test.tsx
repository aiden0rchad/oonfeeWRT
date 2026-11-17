import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { Reports } from './Reports'

const mocks = vi.hoisted(() => ({ dashboard: vi.fn(), stats: vi.fn() }))
vi.mock('../lib/api', () => ({ api: mocks }))

function dashboard(key: string | null = 'observed-wan') {
  return { wan: { target: '1.1.1.1', gateway: { name: 'Gateway', device_id: 7, series_key: key } } }
}

const metricNames = ['Observed reachability', 'Average latency', 'Average packet loss', 'Average download', 'Average upload']

/** The cells of one metric's row, as the reader sees them: [metric, this period, change, coverage, prior coverage]. */
async function row(metric: string) {
  const found = await screen.findByRole('row', { name: new RegExp(`^${metric}`) })
  return within(found).getAllByRole('cell').map((cell) => cell.textContent)
}

async function column(index: number) {
  return Promise.all(metricNames.map(async (metric) => (await row(metric))[index]))
}

describe('Reports', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    window.history.replaceState(null, '', '/reports')
    mocks.dashboard.mockResolvedValue(dashboard())
    mocks.stats.mockImplementation((kind, device_id, key, from) => Promise.resolve({
      kind, device_id, key, resolution: '5m', points: [{ ts: from, avg: 1, min: 1, max: 1, cnt: 2 }],
    }))
  })
  it('compares stored observations from the proven gateway without guessing an interface', async () => {
    render(<Reports />)
    expect(await row('Observed reachability')).toEqual(['Observed reachability', '100.00%', 'No change', '1 / 2,016 intervals', '1 / 2,016 intervals'])
    expect(mocks.stats).toHaveBeenCalledTimes(10)
    expect(mocks.stats).toHaveBeenCalledWith('iface_rx_bps', 7, 'observed-wan', expect.any(Number), expect.any(Number))
    expect(await column(3)).toEqual(Array(5).fill('1 / 2,016 intervals'))
    expect(screen.getByText(/^Gateway · /).textContent).toMatch(/compared with the preceding 7 days$/)
    expect(screen.getByText('Completed intervals only')).toBeTruthy()
    expect(screen.getByText('Unknown is not downtime')).toBeTruthy()
    expect(screen.getByRole('button', { name: 'Export CSV' }).hasAttribute('disabled')).toBe(false)
  })
  it('opens on the period in the link', async () => {
    window.history.replaceState(null, '', '/reports?range=30d')
    render(<Reports />)
    expect(screen.getByRole('button', { name: '30 days' }).getAttribute('aria-pressed')).toBe('true')
    expect((await row('Average latency'))[3]).toBe('1 / 8,640 intervals')
  })
  it('does not invent traffic sources or query without a gateway', async () => {
    mocks.dashboard.mockResolvedValue(dashboard(null))
    const view = render(<Reports />)
    expect((await row('Average download'))[1]).toBe('Not measured')
    expect((await row('Average upload'))[1]).toBe('Not measured')
    expect(mocks.stats).toHaveBeenCalledTimes(6)
    expect(screen.getByText(/Average download and Average upload: no verified WAN interface series/)).toBeTruthy()
    view.unmount()
    mocks.stats.mockClear()
    mocks.dashboard.mockResolvedValue({ wan: { gateway: null } })
    render(<Reports />)
    await screen.findByText(/No gateway evidence yet/)
    expect(mocks.stats).not.toHaveBeenCalled()
    expect(screen.getByRole('button', { name: 'Export CSV' }).hasAttribute('disabled')).toBe(true)
  })
  it('shows errors independently rather than presenting an unavailable report as zero', async () => {
    mocks.stats.mockRejectedValue(new Error('collection unavailable'))
    render(<Reports />)
    expect(await column(1)).toEqual(Array(5).fill('Not loaded'))
    expect(screen.getByText('All five metrics could not load: collection unavailable.')).toBeTruthy()
    expect(screen.getByText('Prior period unavailable for all five metrics: collection unavailable.')).toBeTruthy()
    expect(screen.getByRole('button', { name: 'Export CSV' }).hasAttribute('disabled')).toBe(true)
  })
  it('discards a previous period request that completes after a new selection', async () => {
    let resolveOld!: (value: unknown) => void
    mocks.dashboard.mockReturnValueOnce(new Promise((resolve) => { resolveOld = resolve }))
    render(<Reports />)
    fireEvent.click(screen.getByRole('button', { name: '24 hours' }))
    expect(window.location.search).toBe('?range=24h')
    expect(await column(3)).toEqual(Array(5).fill('1 / 288 intervals'))
    await act(async () => { resolveOld({ wan: { gateway: null } }) })
    await waitFor(() => expect(screen.queryByText(/No gateway evidence yet/)).toBeNull())
    expect((await row('Average latency'))[3]).toBe('1 / 288 intervals')
  })
  it.each([
    ['30 days', 30, '8,640'], ['Refresh', 7, '2,016'],
  ] as const)('invalidates the previous report immediately after %s until fresh data is ready', async (selection, expectedDays, expectedIntervals) => {
    const createURL = vi.spyOn(URL, 'createObjectURL').mockReturnValue('blob:fixture-report')
    const click = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})
    try {
      render(<Reports />)
      await row('Average latency')
      let resolveNext!: (value: unknown) => void
      mocks.dashboard.mockReturnValueOnce(new Promise((resolve) => { resolveNext = resolve }))

      fireEvent.click(screen.getByRole('button', { name: selection }))
      const exportButton = screen.getByRole('button', { name: 'Export CSV' })
      expect(exportButton.hasAttribute('disabled')).toBe(true)
      expect(screen.queryByRole('row', { name: /^Average latency/ })).toBeNull()
      fireEvent.click(exportButton)
      expect(createURL).not.toHaveBeenCalled()

      await act(async () => { resolveNext(dashboard()) })
      expect(await column(3)).toEqual(Array(5).fill(`1 / ${expectedIntervals} intervals`))
      expect(exportButton.hasAttribute('disabled')).toBe(false)
      fireEvent.click(exportButton)
      const csv = await (createURL.mock.calls[0][0] as Blob).text()
      const csvRow = csv.split(/\r?\n/)[1].split(',')
      expect(Date.parse(JSON.parse(csvRow[4])) - Date.parse(JSON.parse(csvRow[3]))).toBe(expectedDays * 86_400_000)
    } finally { createURL.mockRestore(); click.mockRestore() }
  })
  it('replaces positive, negative, and exact zero comparisons at display precision without rounding CSV values', async () => {
    const values: Record<string, [number, number]> = {
      site_wan_up: [0.900001, 0.9], site_wan_latency_ms: [9.999, 10], site_wan_loss_pct: [0.9999, 1],
      iface_rx_bps: [100.01, 100], iface_tx_bps: [100, 100],
    }
    const calls = new Map<string, number>()
    mocks.stats.mockImplementation((kind, device_id, key, from) => {
      const index = calls.get(kind) ?? 0
      calls.set(kind, index + 1)
      const value = values[kind][index % 2]
      return Promise.resolve({ kind, device_id, key, resolution: '5m', points: [{ ts: from, avg: value, min: value, max: value, cnt: 1 }] })
    })
    const createURL = vi.spyOn(URL, 'createObjectURL').mockReturnValue('blob:fixture-report')
    const click = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})
    try {
      render(<Reports />)
      // 100.01 B/s and 100 B/s are both "800 bps" at three significant figures: no change, however small the raw delta.
      expect(await column(2)).toEqual(Array(5).fill('No change'))
      fireEvent.click(screen.getByRole('button', { name: 'Export CSV' }))
      const csv = await (createURL.mock.calls[0][0] as Blob).text()
      expect(csv).toContain('"9.999","1","2016","1","10"')
      expect(csv).toContain('"0.9999","1","2016","1","1"')
      expect(csv).toContain('"100.01","1","2016","1","100"')
    } finally { createURL.mockRestore(); click.mockRestore() }
  })
  it('keeps meaningful positive and negative comparison signs, rates in bits per second', async () => {
    const values: Record<string, [number, number]> = {
      site_wan_up: [0.91, 0.9], site_wan_latency_ms: [9.9, 10], site_wan_loss_pct: [1.2, 1],
      iface_rx_bps: [102, 100], iface_tx_bps: [99, 100],
    }
    const calls = new Map<string, number>()
    mocks.stats.mockImplementation((kind, device_id, key, from) => {
      const index = calls.get(kind) ?? 0
      calls.set(kind, index + 1)
      const value = values[kind][index % 2]
      return Promise.resolve({ kind, device_id, key, resolution: '5m', points: [{ ts: from, avg: value, min: value, max: value, cnt: 1 }] })
    })
    render(<Reports />)
    expect(await column(2)).toEqual(['+1.00\u00a0pp', '−0.1\u00a0ms', '+0.2\u00a0pp', '+16\u00a0bps', '−8\u00a0bps'])
    expect((await row('Average download'))[1]).toBe('816\u00a0bps')
  })
})
