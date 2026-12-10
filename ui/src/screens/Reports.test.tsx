import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { Reports } from './Reports'

const mocks = vi.hoisted(() => ({ dashboard: vi.fn(), stats: vi.fn(), routerReport: vi.fn(), clientReport: vi.fn(), roamReport: vi.fn() }))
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

const figure = (average: number | null, observed: number, expected: number, peak = average) => ({ average, peak, observed, expected, samples: observed * 5, interval_seconds: 300 })

function routerReport(from: number, to: number, overrides: Record<string, unknown> = {}) {
  return {
    from, to, resolution: '5m', bucket_seconds: 300, history_start: from - 86_400,
    routers: [{
      device_id: 7, name: '=HYPERLINK("https://example.invalid")', adopted_at: 1, paused_at: null,
      availability: { value: 6 / 7, observed: 1_764, expected: 2_016, interval_seconds: 300, polls: 8_800, answered: 8_000, silent: 252 },
      poll_round_trip_ms: figure(42.25, 1_700, 2_016, 180),
      memory_pct: figure(41.04, 1_764, 2_016, 52),
      interfaces: [{ key: 'wan', rx_bps: figure(1_000, 1_764, 2_016, 4_000), tx_bps: figure(null, 0, 2_016) }],
    }],
    ...overrides,
  }
}

async function routerRow(label: string) {
  const found = await screen.findByRole('row', { name: new RegExp(`^${label}\\b`) })
  return within(found).getAllByRole('cell').map((cell) => cell.textContent)
}

const laptop = 'aa:bb:cc:00:00:0a'
const desk = 'aa:bb:cc:00:00:0b'
function clientReport(from: number, to: number, overrides: Record<string, unknown> = {}) {
  const hour = 3_600_000
  return {
    from, to, history_start_ms: (from - 86_400) * 1000, pruned_through_ms: null, truncated: false, clients_truncated: false,
    clients: [
      { mac: laptop, name: 'Laptop', state: 'measured', availability: { value: 0.75, present_ms: 3 * hour, absent_ms: hour, observed_ms: 4 * hour, expected_ms: 6 * hour },
        roams: 5, fast_roams: 2, disconnects: 1 },
      { mac: desk, name: 'Desk PC', state: 'unknown', reason: 'No Wi-Fi association line is retained for this client',
        availability: { value: null, present_ms: 0, absent_ms: 0, observed_ms: 0, expected_ms: 6 * hour }, roams: 0, fast_roams: 0, disconnects: 0 },
    ],
    ...overrides,
  }
}
function roamReport(from: number, to: number, overrides: Record<string, unknown> = {}) {
  const roam = (at: number, fast: boolean) => ({ at_ms: at, client_mac: laptop, client_name: 'Laptop', from_device_id: 2, from_name: 'Hall AP', from_iface: 'phy1-ap0',
    to_device_id: 3, to_name: 'Office AP', to_iface: 'phy1-ap0', fast_transition: fast })
  return {
    from, to, history_start_ms: (from - 86_400) * 1000, pruned_through_ms: null, truncated: false, total: 2, limit: 200,
    roams: [roam((to - 60) * 1000, true), roam((to - 7200) * 1000, false)],
    pairs: [{ from_device_id: 2, from_name: 'Hall AP', to_device_id: 3, to_name: 'Office AP', roams: 2, fast: 1 }],
    ...overrides,
  }
}

describe('Reports', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    window.history.replaceState(null, '', '/reports')
    mocks.dashboard.mockResolvedValue(dashboard())
    mocks.stats.mockImplementation((kind, device_id, key, from) => Promise.resolve({
      kind, device_id, key, resolution: '5m', points: [{ ts: from, avg: 1, min: 1, max: 1, cnt: 2 }],
    }))
    mocks.routerReport.mockImplementation((from: number, to: number) => Promise.resolve(routerReport(from, to, { routers: [] })))
    mocks.clientReport.mockImplementation((from: number, to: number) => Promise.resolve(clientReport(from, to)))
    mocks.roamReport.mockImplementation((from: number, to: number) => Promise.resolve(roamReport(from, to)))
  })
  it('reads a wired client as unknown, never away, and gives each measured client its observed time', async () => {
    render(<Reports />)
    const table = await screen.findByRole('table', { name: 'Client availability' })
    const cells = (name: RegExp) => within(within(table).getByRole('row', { name })).getAllByRole('cell').map((cell) => cell.textContent)
    expect((await within(table).findAllByRole('row')).length).toBe(3)
    expect(cells(/^Laptop/).slice(0, 5)).toEqual([`Laptop, ${laptop}`, '75.00%', '4 h observed of 7 d', '5 (2 fast)', '1'])
    const wired = cells(/^Desk PC/)
    expect(wired.slice(1, 4)).toEqual(['Unknown', '—', '—'])
    expect(wired.join(' ')).not.toMatch(/0%|0\.00%/)
    expect(screen.getByRole('region', { name: 'Clients' }).textContent).toMatch(/Wired clients read Unknown, never away/)
    expect(screen.getByRole('region', { name: 'Clients' }).textContent).not.toMatch(/Retention has removed/)
  })
  it('keeps both counts on a phone row and the MAC address behind its Details disclosure', async () => {
    vi.stubGlobal('matchMedia', (query: string) => ({
      matches: query.includes('max-width'), media: query, addEventListener: () => {}, removeEventListener: () => {},
    }))
    try {
      render(<Reports />)
      const table = await screen.findByRole('table', { name: 'Client availability' })
      const laptopEl = within(table).getByRole('row', { name: /^Laptop/ })
      const laptopRow = within(laptopEl)
      expect(laptopEl.textContent).toMatch(/5\u00a0recorded roams \(2 fast\) · 1\u00a0disconnect/)
      fireEvent.click(laptopRow.getByRole('button', { name: 'Details of Laptop' }))
      const details = await screen.findByRole('dialog', { name: /Details · Laptop/ })
      expect(within(details).getByText(laptop)).toBeTruthy()
      // A wired client has no counts but still offers its MAC address.
      const deskRow = within(within(table).getByRole('row', { name: /^Desk PC/ }))
      expect(deskRow.queryByText(/recorded roam/)).toBeNull()
      expect(deskRow.getByRole('button', { name: 'Details of Desk PC' })).toBeTruthy()
    } finally {
      vi.unstubAllGlobals()
    }
  })
  it('says when retention reaches into the period, and that the removed time is a gap', async () => {
    mocks.clientReport.mockImplementation((from: number, to: number) => Promise.resolve(clientReport(from, to, { truncated: true, pruned_through_ms: (from + 3600) * 1000 })))
    mocks.roamReport.mockImplementation((from: number, to: number) => Promise.resolve(roamReport(from, to, { truncated: true, pruned_through_ms: (from + 3600) * 1000 })))
    render(<Reports />)
    for (const name of ['Clients', 'Roaming']) {
      const region = screen.getByRole('region', { name })
      await waitFor(() => expect(region.textContent).toMatch(/Retention has removed association history up to .*; time before it is a gap, not counted as present or away\./))
    }
  })
  it('lists roams per access-point pair and one by one, and narrows both to one client', async () => {
    mocks.roamReport.mockImplementation((from: number, to: number, client: string) => Promise.resolve(roamReport(from, to, client ? {} : { total: 350 })))
    render(<Reports />)
    const pairs = await screen.findByRole('table', { name: 'Roams by access-point pair' })
    expect(within(within(pairs).getByRole('row', { name: /^Hall AP → Office AP/ })).getAllByRole('cell').map((cell) => cell.textContent))
      .toEqual(['Hall AP → Office AP', '2', '1'])
    const timeline = screen.getByRole('table', { name: 'Roaming timeline' })
    const kinds = within(timeline).getAllByRole('row').slice(1).map((r) => within(r).getAllByRole('cell').at(-1)?.textContent)
    expect(kinds).toEqual(['Fast transition', 'No fast transition logged'])
    expect(screen.getByText('Newest 2 of 350')).toBeTruthy()
    // Only clients that roamed in the period are offered.
    const picker = await screen.findByRole('combobox', { name: 'Client' }) as HTMLSelectElement
    await waitFor(() => expect([...picker.options].map((option) => option.textContent)).toEqual(['All clients', 'Laptop']))
    fireEvent.change(picker, { target: { value: laptop } })
    await waitFor(() => expect(mocks.roamReport).toHaveBeenLastCalledWith(expect.any(Number), expect.any(Number), laptop))
    expect(window.location.search).toContain(`roamer=${encodeURIComponent(laptop)}`)
    await waitFor(() => expect(screen.queryByText('Newest 2 of 350')).toBeNull())
    expect(screen.getAllByText('2 roams').length).toBe(2)
  })
  it('reports a client report failure on its own, leaving the WAN report standing', async () => {
    mocks.clientReport.mockRejectedValue(new Error('association history unavailable'))
    render(<Reports />)
    expect((await row('Average latency'))[1]).toBe('1.0\u00a0ms')
    expect(await screen.findByText(/association history unavailable/)).toBeTruthy()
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
    // No adopted router in this fixture, so the file holds the WAN part alone and says so.
    expect(screen.getByRole('button', { name: 'Export WAN CSV' }).hasAttribute('disabled')).toBe(false)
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
    await screen.findByText(/No gateway WAN data yet/)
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
    await waitFor(() => expect(screen.queryByText(/No gateway WAN data yet/)).toBeNull())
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
      fireEvent.click(screen.getByRole('button', { name: 'Export WAN CSV' }))
      const csv = await (createURL.mock.calls[0][0] as Blob).text()
      expect(csv).toContain('"9.999","sample-weighted mean","1","2016","300","1","10"')
      expect(csv).toContain('"0.9999","sample-weighted mean","1","2016","300","1","1"')
      expect(csv).toContain('"100.01","sample-weighted mean","1","2016","300","1","100"')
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
  it('shows each router figure beside its own coverage, unpolled time as coverage rather than downtime', async () => {
    mocks.routerReport.mockImplementation((from: number, to: number) => Promise.resolve(routerReport(from, to)))
    render(<Reports />)
    expect(await routerRow('Availability')).toEqual(['Availability, =HYPERLINK("https://example.invalid")', '85.71%',
      '8,000 / 8,800 polls answered · 252 windows without replies', '1,764 / 2,016 × 5\u00a0min'])
    expect(await routerRow('Poll round trip')).toEqual(['Poll round trip, =HYPERLINK("https://example.invalid")', '42.3\u00a0ms', 'Peak 180\u00a0ms', '1,700 / 2,016 × 5\u00a0min'])
    expect((await routerRow('Memory in use')).slice(1, 3)).toEqual(['41%', 'Peak 52%'])
    expect((await routerRow('Send on wan')).slice(1)).toEqual(['No samples in this period', 'No usable readings for this figure in the period', '0 / 2,016 × 5\u00a0min'])
    const section = screen.getByRole('region', { name: 'Routers' })
    expect(section.textContent).not.toMatch(/latency/i)
    expect(section.textContent).toMatch(/unpolled time is a gap, never downtime/)
  })
  it('tells no history apart from no eligible interval and from nothing stored', async () => {
    const empty = { value: null, observed: 0, expected: 0, interval_seconds: 300, polls: 0, answered: 0, silent: 0 }
    mocks.routerReport.mockImplementation((from: number, to: number) => {
      const base = routerReport(from, to)
      return Promise.resolve({ ...base, routers: [{ ...base.routers[0], availability: empty, poll_round_trip_ms: figure(null, 0, 0) }] })
    })
    render(<Reports />)
    expect((await routerRow('Availability')).slice(1, 3)).toEqual(['No eligible intervals', 'The period ends before this router was adopted or recording began'])
    mocks.routerReport.mockImplementation((from: number, to: number) => {
      const base = routerReport(from, to, { history_start: null })
      return Promise.resolve({ ...base, routers: [{ ...base.routers[0], availability: empty }] })
    })
    fireEvent.click(screen.getByRole('button', { name: 'Refresh' }))
    await waitFor(async () => expect((await routerRow('Availability'))[1]).toBe('No history yet'))
  })
  it('says where poll history starts, and claims nothing about history while the request is pending or failed', async () => {
    let resolve: (value: unknown) => void = () => {}
    mocks.routerReport.mockImplementation(() => new Promise((done) => { resolve = done }))
    render(<Reports />)
    await row('Average latency')
    expect(screen.getByRole('region', { name: 'Routers' }).textContent).not.toMatch(/history|count from the earliest/)
    const [from, to] = mocks.routerReport.mock.calls[0] as [number, number]
    await act(async () => resolve(routerReport(from, to, { history_start: from - 3 * 86_400 })))
    expect((await screen.findByText(/count from the earliest poll record kept,/)).textContent).toMatch(/; earlier time is not counted\./)
    mocks.routerReport.mockRejectedValue(new Error('router history unavailable'))
    fireEvent.click(screen.getByRole('button', { name: 'Refresh' }))
    expect(await screen.findByText(/router history unavailable/)).toBeTruthy()
    expect(screen.getByRole('region', { name: 'Routers' }).textContent).not.toMatch(/no history yet|count from the earliest/i)
    mocks.routerReport.mockImplementation((from: number, to: number) => Promise.resolve(routerReport(from, to, { history_start: null })))
    fireEvent.click(screen.getByRole('button', { name: 'Refresh' }))
    expect(await screen.findByText(/have no history yet/)).toBeTruthy()
  })
  it('holds export until the router report settles too, and names the part a failure leaves', async () => {
    let resolve: (value: unknown) => void = () => {}
    mocks.routerReport.mockImplementation(() => new Promise((done) => { resolve = done }))
    render(<Reports />)
    await row('Average latency')
    expect((screen.getByRole('button', { name: 'Export CSV' }) as HTMLButtonElement).disabled).toBe(true)
    const [from, to] = mocks.routerReport.mock.calls[0] as [number, number]
    await act(async () => resolve(routerReport(from, to)))
    await waitFor(() => expect((screen.getByRole('button', { name: 'Export CSV' }) as HTMLButtonElement).disabled).toBe(false))
    mocks.routerReport.mockRejectedValue(new Error('router history unavailable'))
    fireEvent.click(screen.getByRole('button', { name: 'Refresh' }))
    expect(((await screen.findByRole('button', { name: 'Export WAN CSV' })) as HTMLButtonElement).disabled).toBe(false)
  })
  it('names the router part alone when every WAN request fails', async () => {
    mocks.stats.mockRejectedValue(new Error('collection unavailable'))
    mocks.routerReport.mockImplementation((from: number, to: number) => Promise.resolve(routerReport(from, to)))
    render(<Reports />)
    await routerRow('Availability')
    expect(((await screen.findByRole('button', { name: 'Export router CSV' })) as HTMLButtonElement).disabled).toBe(false)
  })
  it('exports router figures with their coverage and aggregation, and keeps the formula guard on router names', async () => {
    mocks.routerReport.mockImplementation((from: number, to: number) => Promise.resolve(routerReport(from, to)))
    const createURL = vi.spyOn(URL, 'createObjectURL').mockReturnValue('blob:fixture-report')
    const click = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})
    try {
      render(<Reports />)
      await routerRow('Availability')
      await row('Average latency')
      fireEvent.click(screen.getByRole('button', { name: 'Export CSV' }))
      const csv = await (createURL.mock.calls[0][0] as Blob).text()
      expect(csv.split('\r\n')[0]).toBe('"metric","unit","source","from_utc","to_utc","value","aggregation","observed_intervals",' +
        '"expected_intervals","interval_seconds","samples","previous_value","previous_observed_intervals",' +
        '"previous_expected_intervals","previous_interval_seconds","interface"')
      const name = '"\'=HYPERLINK(""https://example.invalid"")"'
      expect(csv).toMatch(new RegExp(`^"Availability","%",${name.replace(/[()]/g, '\\$&')},"[^"]+","[^"]+","85\\.71428571428571",` +
        `"mean of the answered share of each polled 5-minute window","1764","2016","300","8800","","","","",""\\r$`, 'm'))
      expect(csv).toContain(`"Poll round trip","ms",${name}`)
      expect(csv).toMatch(/"Send on wan","B\/s",.*,"","sample-weighted mean","0","2016","300","0","","","","","wan"\r\n/)
      expect(csv).toMatch(/^"Average latency","ms","Gateway",.*,"sample-weighted mean","1","2016","300","2",/m)
      expect(csv).not.toContain(',"=HYPERLINK')
    } finally { createURL.mockRestore(); click.mockRestore() }
  })
  it('reports a router report failure on its own, leaving the WAN report standing', async () => {
    mocks.routerReport.mockRejectedValue(new Error('router history unavailable'))
    render(<Reports />)
    expect((await row('Average latency'))[1]).toBe('1.0\u00a0ms')
    expect(await screen.findByText(/router history unavailable/)).toBeTruthy()
  })
  it('narrows the router table and its export to the picked router, kept in the link', async () => {
    mocks.routerReport.mockImplementation((from: number, to: number) => {
      const base = routerReport(from, to)
      const second = { ...base.routers[0], device_id: 9, name: 'Lounge router', interfaces: [] }
      return Promise.resolve({ ...base, routers: [base.routers[0], second] })
    })
    const createURL = vi.spyOn(URL, 'createObjectURL').mockReturnValue('blob:fixture-report')
    const click = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})
    try {
      render(<Reports />)
      await screen.findByRole('row', { name: /^Availability\b.*Lounge router/ })
      await row('Average latency')
      fireEvent.change(screen.getByRole('combobox', { name: 'Router' }), { target: { value: '9' } })
      expect(window.location.search).toBe('?router=9')
      const section = screen.getByRole('region', { name: 'Routers' })
      expect(within(section).getAllByRole('row', { name: /^Availability\b/ }).map((r) => r.textContent)).toEqual([expect.stringContaining('Lounge router')])
      fireEvent.click(screen.getByRole('button', { name: 'Export CSV' }))
      const csv = await (createURL.mock.calls[0][0] as Blob).text()
      expect(csv).toContain('"Availability","%","Lounge router"')
      expect(csv).not.toContain('HYPERLINK')
    } finally { createURL.mockRestore(); click.mockRestore() }
  })
})
