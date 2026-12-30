import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import type { RadiosResponse } from '../lib/api'

const api = {
  radios: vi.fn(),
  stats: vi.fn(),
  scanRadio: vi.fn(),
}

const live = { watch: vi.fn() }

vi.mock('../lib/api', () => ({ api }))
vi.mock('../lib/live', () => ({ live }))

const { Radios } = await import('./Radios')
const { ChannelAnalyser } = await import('./ChannelAnalyser')

const response: RadiosResponse = {
  generated_at: 1_787_100_000_000,
  gaps: [],
  devices: [{
    device_id: 7,
    name: 'Gateway AP',
    status: { observed_at: 1_787_099_940_000, last_poll_at: 1_787_099_940_000,
      last_poll_ok: true, consecutive_failures: 0, stale: false },
    radios: [{
      radio_key: 'radio0',
      up: true,
      band: '5g',
      configured_channel: 'auto',
      htmode: 'VHT80',
      current_mhz: 5180,
      current_channel: 36,
      inventory_observed_at: 1_787_099_940_000,
      channels_observed_at: 1_787_099_940_000,
      stale: false,
      interfaces: [{ name: 'phy0-ap0', mode: 'ap' }, { name: 'phy0-ap1', mode: 'ap' }],
      channels_known: true,
      channels: [
        { band: '5g', channel: 36, mhz: 5180, state: 'in-use', availability: 'enabled', in_use: true, restricted: false, dfs: null, excluded: null, flags: [] },
        { band: '5g', channel: 44, mhz: 5220, state: 'enabled', availability: 'enabled', in_use: false, restricted: false, dfs: null, excluded: null, flags: [] },
        { band: '5g', channel: 52, mhz: 5260, state: 'restricted', availability: 'restricted', in_use: false, restricted: true, dfs: null, excluded: null, flags: ['NO-IR'] },
        { band: '5g', channel: 60, mhz: 5300, state: 'unknown', availability: 'unknown', in_use: false, restricted: false, dfs: null, excluded: null, flags: [] },
      ],
      scan_capability: 'present',
      latest_observations: [],
      suggested: { channel: 44, mhz: 5220, score: 91.2, basis: 'scan-v1 spectral overlap',
        scan_id: 2, observed_at: 1_787_099_940_000 },
    }],
  }],
}

beforeEach(() => {
  vi.useRealTimers()
  vi.clearAllMocks()
  api.radios.mockResolvedValue(response)
  api.stats.mockImplementation(async (kind: string) => ({
    device_id: 7, kind, key: 'radio0', resolution: '5m',
    points: kind === 'radio_utilization_pct' ? [{ ts: Math.floor(Date.now() / 1000) - 60, avg: 23.4, min: 20, max: 25, cnt: 5 }] : [],
  }))
  api.scanRadio.mockResolvedValue({ scan: { id: 3, status: 'completed' }, observations: [] })
  live.watch.mockImplementation(() => vi.fn())
})

afterEach(() => vi.useRealTimers())

describe('Radios', () => {
  it('draws one strip per band with the bonded channel in use, hides columns no radio reports, and says why', async () => {
    render(<Radios />)
    expect((await screen.findAllByText(/Gateway AP/)).length).toBeGreaterThan(0)
    expect(screen.queryAllByRole('heading', { level: 1 })).toHaveLength(0) // the shell owns the page's h1

    const strip = screen.getByRole('list', { name: /^5\sGHz channels$/ })
    const tick = (channel: string) => within(strip).getByText(channel)
    expect(tick('36').getAttribute('data-state')).toBe('in-use')
    expect(tick('36').getAttribute('aria-label')).toMatch(/^Channel 36 · 5,?180\sMHz, in use by Gateway AP radio0/)
    // VHT80 on channel 36 occupies 5170–5250 MHz: channel 44 lies under the block, 52 does not.
    expect(tick('44').getAttribute('data-covered')).toBe('true')
    expect(tick('52').getAttribute('data-state')).toBe('restricted')
    expect(tick('52').hasAttribute('data-covered')).toBe(false)
    expect(tick('60').getAttribute('data-state')).toBe('unknown')

    expect(screen.getByText('DFS state is not reported by these radios.')).toBeTruthy()
    const why = screen.getByRole('button', { name: 'Why? About channel states' })
    fireEvent.click(why)
    expect(why.getAttribute('aria-expanded')).toBe('true')
    expect(screen.getByText(/cannot prove which restricted channels require DFS/i)).toBeTruthy()
    expect(screen.queryByText(/Radio coverage is partial/)).toBeNull()

    const table = screen.getByRole('table', { name: 'Per-radio observability' })
    await waitFor(() => expect(within(table).getByText('23%')).toBeTruthy())
    const headers = within(table).getAllByRole('columnheader').map((header) => header.textContent)
    expect(headers).toEqual(expect.arrayContaining(['Radio', 'Utilization', 'Suggested', 'RF scan']))
    expect(headers).not.toContain('Interference')
    expect(headers).not.toContain('Signal')
    expect(screen.getByText(/Interference, RX \/ TX airtime, Retry \/ fail and Signal are hidden: no radio has reported them/)).toBeTruthy()
    const suggestion = within(table).getByText('Ch 44 · 91.2')
    // A suggestion is advice only: the one control in its cell opens the evidence; nothing applies it.
    const cell = suggestion.closest('td')!
    expect(within(cell).getAllByRole('button').map((button) => button.getAttribute('aria-label'))).toEqual(['Suggested channel for Gateway AP radio0'])
    fireEvent.click(within(cell).getByRole('button'))
    expect(screen.getByRole('dialog', { name: 'Suggested channel · Gateway AP radio0' })).toBeTruthy()
    expect(screen.getByText(/Based on scan .*scan-v1 spectral overlap/)).toBeTruthy()
    for (const [, , , from, to] of api.stats.mock.calls) {
      expect(to - from).toBe(20 * 60)
    }
  })

  it('summarizes partial radio coverage and discloses source gaps', async () => {
    api.radios.mockResolvedValueOnce({
      ...response,
      gaps: [
        'device:7/radio0: channel list unavailable',
        'device:8/radio1: inventory is stale',
      ],
    })

    render(<Radios />)

    expect(await screen.findByText(/Radio coverage is partial: 2 source gaps are recorded/i)).toBeTruthy()
    const why = screen.getByRole('button', { name: 'Why? About radio coverage' })
    expect(why.getAttribute('aria-expanded')).toBe('false')
    fireEvent.click(why)
    expect(why.getAttribute('aria-expanded')).toBe('true')
    const details = screen.getByRole('dialog', { name: 'Radio coverage' })
    expect(within(details).getByText(/missing data is not rendered as zero/i)).toBeTruthy()
    expect(within(details).getByText('device:7/radio0: channel list unavailable')).toBeTruthy()
    expect(within(details).getByText('device:8/radio1: inventory is stale')).toBeTruthy()
    expect(within(details).getByText(/refresh controller access only for a reported permission denial/)).toBeTruthy()
    expect(within(details).getByText(/refreshing cannot make an unsupported source available/)).toBeTruthy()
    expect(api.scanRadio).not.toHaveBeenCalled()
  })

  it('distinguishes an initial inventory failure from an empty radio fleet', async () => {
    api.radios.mockRejectedValueOnce(new Error('inventory offline'))

    render(<Radios />)

    expect(await screen.findByText(/inventory offline — no radio inventory has loaded/)).toBeTruthy()
    expect(screen.queryByRole('table', { name: 'Per-radio observability' })).toBeNull()
    expect(screen.queryByRole('list', { name: /^5\sGHz channels$/ })).toBeNull()
    expect(screen.queryByText('No radios match these filters.')).toBeNull()
    expect(screen.queryByText(/showing the last successful radio state/)).toBeNull()
    expect(api.stats).not.toHaveBeenCalled()
  })

  it('keeps a disabled radio with legacy null interfaces renderable', async () => {
    const disabled = structuredClone(response)
    ;(disabled.devices[0].radios[0] as unknown as { interfaces: null }).interfaces = null
    api.radios.mockResolvedValueOnce(disabled)

    render(<Radios />)

    expect((await screen.findAllByText(/Gateway AP/)).length).toBeGreaterThan(0)
    expect(screen.queryByRole('button', { name: 'Scan…' })).toBeNull()
    expect(screen.queryByRole('columnheader', { name: 'RF scan' })).toBeNull()
    expect(screen.getByText(/RF scan is hidden: this radio cannot be scanned/)).toBeTruthy()
  })

  it('retains and labels exact last-good inventory and metrics after a refresh failure', async () => {
    render(<Radios />)
    const table = await screen.findByRole('table', { name: 'Per-radio observability' })
    await waitFor(() => expect(within(table).getByText('23%')).toBeTruthy())

    api.radios.mockRejectedValueOnce(new Error('inventory refresh failed'))
    fireEvent.click(screen.getByRole('button', { name: 'Refresh' }))

    expect(await screen.findByText(/inventory refresh failed — showing the last successful/)).toBeTruthy()
    expect(screen.getAllByText('Gateway AP').length).toBeGreaterThan(0)
    expect(within(table).getByText('23%')).toBeTruthy()
    expect(screen.getAllByText(/Last known · refresh failed/).length).toBeGreaterThan(0)
    expect(screen.queryByText('Radio inventory could not load.')).toBeNull()
  })

  it('updates successful metrics while retaining only each failed metric last-good', async () => {
    let refreshing = false
    api.stats.mockImplementation(async (kind: string) => {
      const point = (avg: number) => ({
        device_id: 7, kind, key: 'radio0', resolution: '5m',
        points: [{ ts: Math.floor(Date.now() / 1000) - 60, avg, min: avg, max: avg, cnt: 1 }],
      })
      if (kind === 'radio_utilization_pct') return point(refreshing ? 31 : 23)
      if (kind === 'radio_interference_pct') {
        if (refreshing) throw new Error('interference source offline')
        return point(11)
      }
      return { device_id: 7, kind, key: 'radio0', resolution: '5m', points: [] }
    })

    render(<Radios />)
    const table = await screen.findByRole('table', { name: 'Per-radio observability' })
    await waitFor(() => expect(within(table).getByText('23%')).toBeTruthy())
    expect(within(table).getByText('11%')).toBeTruthy()

    refreshing = true
    fireEvent.click(screen.getByRole('button', { name: 'Refresh' }))

    await waitFor(() => expect(within(table).getByText('31%')).toBeTruthy())
    expect(within(table).getByText('11%')).toBeTruthy()
    expect(within(table).getByText('Last known · refresh failed')).toBeTruthy()
    expect(screen.getByText(/1 radio metric request failed to refresh/)).toBeTruthy()
  })

  it('does not let an older refresh replace a newer response', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    let resolveOld!: (value: RadiosResponse) => void
    let resolveNew!: (value: RadiosResponse) => void
    const oldRefresh = new Promise<RadiosResponse>((resolve) => { resolveOld = resolve })
    const newRefresh = new Promise<RadiosResponse>((resolve) => { resolveNew = resolve })
    api.radios
      .mockResolvedValueOnce(response)
      .mockReturnValueOnce(oldRefresh)
      .mockReturnValueOnce(newRefresh)

    let unmount = () => {}
    try {
      ;({ unmount } = render(<Radios />))
      await waitFor(() => expect(screen.getAllByText('Gateway AP').length).toBeGreaterThan(0))

      fireEvent.click(screen.getByRole('button', { name: 'Refresh' }))
      expect(api.radios).toHaveBeenCalledTimes(2)
      await act(async () => {
        vi.advanceTimersByTime(5 * 60 * 1000)
      })
      expect(api.radios).toHaveBeenCalledTimes(3)

      const newest = structuredClone(response)
      newest.devices[0].name = 'Newest AP'
      await act(async () => { resolveNew(newest) })
      await waitFor(() => expect(screen.getAllByText('Newest AP').length).toBeGreaterThan(0))

      const stale = structuredClone(response)
      stale.devices[0].name = 'Stale AP'
      await act(async () => { resolveOld(stale) })
      expect(screen.queryByText('Stale AP')).toBeNull()
      expect(screen.getAllByText('Newest AP').length).toBeGreaterThan(0)
    } finally {
      unmount()
      vi.useRealTimers()
    }
  })

  it('focuses and traps the confirmation, requires acknowledgement, then restores focus', async () => {
    render(<Radios />)
    const trigger = await screen.findByRole('button', { name: 'Scan…' }) as HTMLButtonElement
    trigger.focus()
    fireEvent.click(trigger)
    const dialog = screen.getByRole('dialog', { name: /Scan Gateway AP · radio0/ })
    // Focus from script lands on the dialog's heading (which draws no ring), not on the full-screen backdrop.
    const heading = within(dialog).getByRole('heading', { name: /Scan Gateway AP · radio0/ })
    await waitFor(() => expect(document.activeElement).toBe(heading))
    const run = screen.getByRole('button', { name: 'Run one scan' }) as HTMLButtonElement
    expect(run.disabled).toBe(true)
    fireEvent.keyDown(dialog, { key: 'Tab', shiftKey: true })
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Cancel' }))
    fireEvent.click(screen.getByRole('checkbox'))
    expect(run.disabled).toBe(false)
    fireEvent.click(run)
    await waitFor(() => expect(api.scanRadio).toHaveBeenCalledWith(7, 'radio0', true))
    expect(api.scanRadio).toHaveBeenCalledTimes(1)
    await waitFor(() => expect(document.activeElement).toBe(trigger))
    expect(screen.getByRole('status').textContent).toMatch(/scan completed/)
  })

  it('keeps a failed scan perceivable inside a pointer-blocking modal', async () => {
    api.scanRadio.mockRejectedValueOnce(new Error('device refused the scan'))
    render(<Radios />)
    fireEvent.click(await screen.findByRole('button', { name: 'Scan…' }))
    const dialog = screen.getByRole('dialog', { name: /Scan Gateway AP · radio0/ }) as HTMLDivElement
    expect(dialog.style.position).toBe('fixed')
    expect(dialog.previousElementSibling?.hasAttribute('inert')).toBe(true)
    fireEvent.click(screen.getByRole('checkbox'))
    const run = screen.getByRole('button', { name: 'Run one scan' })
    fireEvent.click(run)

    const alert = await screen.findByRole('alert')
    expect(alert.textContent).toMatch(/Scan failed: device refused the scan/)
    expect(screen.getByRole('dialog')).toBe(dialog)
    await waitFor(() => expect(document.activeElement).toBe(alert))
  })

  it('labels a 23-hour-old rollup stale while keeping its exact evidence', async () => {
    api.stats.mockImplementation(async (kind: string) => ({
      device_id: 7, kind, key: 'radio0', resolution: '5m',
      points: kind === 'radio_utilization_pct'
        ? [{ ts: Math.floor(Date.now() / 1000) - 23 * 3600, avg: 37, min: 37, max: 37, cnt: 1 }]
        : [],
    }))
    render(<Radios />)
    const table = await screen.findByRole('table', { name: 'Per-radio observability' })
    await waitFor(() => expect(within(table).getByText('Stale')).toBeTruthy())
    expect(within(table).getByText('37%')).toBeTruthy()
  })

  it('does not claim DFS is unreported for a 2.4 GHz-only view', async () => {
    const two = structuredClone(response)
    const radio = two.devices[0].radios[0]
    radio.band = '2g'; radio.htmode = 'HT20'; radio.current_channel = 6; radio.current_mhz = 2437
    radio.channels = [{ band: '2g', channel: 6, mhz: 2437, state: 'in-use', availability: 'enabled', in_use: true, restricted: false, dfs: null, excluded: null, flags: [] }]
    api.radios.mockResolvedValue(two)
    render(<Radios />)
    await screen.findByRole('table', { name: 'Per-radio observability' })
    expect(screen.queryByText(/DFS state is not reported/)).toBeNull()
  })

  it('keeps the suggestion reachable below 720 px as text in a details popover, with no apply control', async () => {
    vi.stubGlobal('matchMedia', (query: string) => ({ matches: true, media: query, addEventListener: () => {}, removeEventListener: () => {} }))
    try {
      render(<Radios />)
      // Utilization is reported and the row's second fact is the RF scan, so the suggestion shares Details with it.
      const trigger = await screen.findByRole('button', { name: 'Details for Gateway AP radio0' })
      fireEvent.click(trigger)
      expect(screen.getByRole('dialog', { name: 'Details · Gateway AP radio0' })).toBeTruthy()
      const panel = screen.getByText(/Channel 44, score 91\.2\. Based on scan .*scan-v1 spectral overlap/).closest('div')!
      expect(within(panel).queryAllByRole('button', { name: /apply|use|set/i })).toHaveLength(0)
      expect(api.scanRadio).not.toHaveBeenCalled()
    } finally {
      vi.unstubAllGlobals()
    }
  })

  // A list row draws the channel and one more fact (the RF scan where a radio can be scanned, else utilization), so
  // Details carries every other reported reading, whether or not the table's fit at this width would have kept it.
  it('puts every reading a list row does not draw behind its Details below 720 px', async () => {
    vi.stubGlobal('matchMedia', (query: string) => ({ matches: true, media: query, addEventListener: () => {}, removeEventListener: () => {} }))
    const reading = (kinds: Record<string, number>) => api.stats.mockImplementation(async (kind: string) => ({
      device_id: 7, kind, key: 'radio0', resolution: '5m',
      points: kind in kinds ? [{ ts: Math.floor(Date.now() / 1000) - 60, avg: kinds[kind], min: kinds[kind], max: kinds[kind], cnt: 5 }] : [],
    }))
    const readings = async () => {
      fireEvent.click(await screen.findByRole('button', { name: 'Details for Gateway AP radio0' }))
      const dialog = screen.getByRole('dialog', { name: 'Details · Gateway AP radio0' })
      return within(dialog).getAllByRole('listitem').map((item) => item.textContent)
    }
    try {
      // The second fact is the RF scan: utilization is read in Details, with the signal.
      reading({ radio_utilization_pct: 23.4, radio_signal_avg_dbm: -61 })
      const view = render(<Radios />)
      const scanned = await readings()
      expect(scanned).toHaveLength(2)
      expect(scanned[0]).toMatch(/^Utilization23/)
      expect(scanned[1]).toMatch(/^Signal.*61/)
      view.unmount()

      // Only a signal, on a radio that cannot be scanned: the row shows utilization (unknown), Details the signal.
      const unscanned = structuredClone(response)
      unscanned.devices[0].radios[0].scan_capability = 'absent'
      api.radios.mockResolvedValue(unscanned)
      reading({ radio_signal_avg_dbm: -61 })
      render(<Radios />)
      const signalOnly = await readings()
      expect(signalOnly).toHaveLength(1)
      expect(signalOnly[0]).toMatch(/^Signal.*61/)
    } finally {
      vi.unstubAllGlobals()
    }
  })

  // A list row's fact slot is one line and the row holds one 44 px target, so a radio that can be scanned shows the
  // scan's state in the row and its Scan… in Details. Scan… there closes Details, opens the same confirmation, and
  // focus comes back to Details when the confirmation is cancelled.
  it('runs a scan from Details below 720 px, not from the row', async () => {
    vi.stubGlobal('matchMedia', (query: string) => ({ matches: true, media: query, addEventListener: () => {}, removeEventListener: () => {} }))
    try {
      render(<Radios />)
      const details = await screen.findByRole('button', { name: 'Details for Gateway AP radio0' })
      const list = details.closest('.dg')!
      expect(within(list as HTMLElement).queryByRole('button', { name: 'Scan…' })).toBeNull()
      fireEvent.click(details)
      const panel = screen.getByRole('dialog', { name: 'Details · Gateway AP radio0' })
      expect(within(panel).getByText(/^(No scan is stored\.|Latest scan )/)).toBeTruthy()
      fireEvent.click(within(panel).getByRole('button', { name: 'Scan…' }))
      expect(details.getAttribute('aria-expanded')).toBe('false')
      expect(screen.getByRole('dialog', { name: /Scan Gateway AP · radio0/ })).toBeTruthy()
      fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
      await waitFor(() => expect(document.activeElement).toBe(details))
      expect(api.scanRadio).not.toHaveBeenCalled()
    } finally {
      vi.unstubAllGlobals()
    }
  })

  // The page crosses 720 px while the confirmation is open: the list row whose Details opened it is drawn again as a
  // table row. Cancel then returns focus to that radio's Scan… in the table, not to the detached Details button.
  it('returns focus to the same radio when the layout changed under the scan confirmation', async () => {
    let narrow = true
    const listeners = new Set<() => void>()
    vi.stubGlobal('matchMedia', (query: string) => ({
      get matches() { return narrow }, media: query,
      addEventListener: (_: string, fn: () => void) => listeners.add(fn),
      removeEventListener: (_: string, fn: () => void) => listeners.delete(fn),
    }))
    try {
      render(<Radios />)
      const details = await screen.findByRole('button', { name: 'Details for Gateway AP radio0' })
      fireEvent.click(details)
      const panel = screen.getByRole('dialog', { name: 'Details · Gateway AP radio0' })
      fireEvent.click(within(panel).getByRole('button', { name: 'Scan…' }))
      act(() => {
        narrow = false
        listeners.forEach((fn) => fn())
      })
      expect(details.isConnected).toBe(false)
      fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
      const row = (await screen.findByRole('table', { name: 'Per-radio observability' })).querySelector('[data-scan-radio="7/radio0"]')!
      await waitFor(() => expect(document.activeElement).toBe(within(row as HTMLElement).getByRole('button', { name: 'Scan…' })))
    } finally {
      vi.unstubAllGlobals()
    }
  })

  // Two access points with the same name: focus goes back to the radio whose Scan… was pressed, found by device and
  // radio key, when the page narrows under the confirmation and the row is drawn again in the list.
  it('returns focus to the right one of two same-named radios when the page narrows under the confirmation', async () => {
    const twins = structuredClone(response)
    twins.devices.push({ ...structuredClone(response.devices[0]), device_id: 8 })
    api.radios.mockResolvedValue(twins)
    let narrow = false
    const listeners = new Set<() => void>()
    vi.stubGlobal('matchMedia', (query: string) => ({
      get matches() { return narrow }, media: query,
      addEventListener: (_: string, fn: () => void) => listeners.add(fn),
      removeEventListener: (_: string, fn: () => void) => listeners.delete(fn),
    }))
    try {
      render(<Radios />)
      const table = await screen.findByRole('table', { name: 'Per-radio observability' })
      const second = table.querySelector<HTMLElement>('[data-scan-radio="8/radio0"]')!
      fireEvent.click(within(second).getByRole('button', { name: 'Scan…' }))
      act(() => {
        narrow = true
        listeners.forEach((fn) => fn())
      })
      fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
      await waitFor(() => expect(document.activeElement)
        .toBe(document.querySelector('.radios-list-state[data-scan-radio="8/radio0"] .details-popover-trigger')))
    } finally {
      vi.unstubAllGlobals()
    }
  })

  it('does not tell the operator to scan from a column that has no Scan button', async () => {
    const noScan = structuredClone(response)
    const radio = noScan.devices[0].radios[0]
    radio.suggested = undefined
    radio.scan_capability = 'absent'
    radio.latest_scan = { id: 1, status: 'completed', started_at: 1_787_099_000_000, finished_at: 1_787_099_100_000 } as never
    api.radios.mockResolvedValue(noScan)
    render(<Radios />)
    await screen.findByRole('table', { name: 'Per-radio observability' })
    expect(screen.queryByRole('button', { name: 'Scan…' })).toBeNull()
    expect(screen.queryByText(/run a scan from the RF scan column/)).toBeNull()
    expect(screen.getByText(/Suggested channels appear after an RF scan, and this radio cannot be scanned now/)).toBeTruthy()
  })

  it('says where a bare HT40 channel is cut short: in the tick name, tooltip and a visible line', async () => {
    const two = structuredClone(response)
    const radio = two.devices[0].radios[0]
    radio.band = '2g'; radio.htmode = 'HT40'; radio.current_channel = 6; radio.current_mhz = 2437
    radio.channels = [{ band: '2g', channel: 6, mhz: 2437, state: 'in-use', availability: 'enabled', in_use: true, restricted: false, dfs: null, excluded: null, flags: [] }]
    api.radios.mockResolvedValue(two)
    render(<Radios />)
    const tick = within(await screen.findByRole('list', { name: /^2\.4\sGHz channels$/ })).getByText('6')
    expect(tick.getAttribute('aria-label')).toMatch(/40\sMHz channel whose secondary side is not reported, so only the primary 20 MHz is drawn/)
    expect(tick.getAttribute('title')).toMatch(/40\sMHz channel whose secondary side is not reported/)
    expect(screen.getByText(/is on a 40\sMHz channel whose secondary side is not reported, so only the primary 20 MHz is drawn/)).toBeTruthy()
  })

  it('names the reported width of a 6 GHz 320 MHz channel whose block is not established, not 40 MHz', async () => {
    const two = structuredClone(response)
    const radio = two.devices[0].radios[0]
    // Channel 33 lies in both 320 MHz channelisations.
    radio.band = '6g'; radio.htmode = 'EHT320'; radio.current_channel = 33; radio.current_mhz = 6115
    radio.channels = [{ band: '6g', channel: 33, mhz: 6115, state: 'in-use', availability: 'enabled', in_use: true, restricted: false, dfs: null, excluded: null, flags: [] }]
    api.radios.mockResolvedValue(two)
    render(<Radios />)
    expect(await screen.findByText(/is on a 320 MHz channel whose position in the band is not established, so only the primary 20 MHz is drawn/)).toBeTruthy()
    expect(screen.queryByText(/40 MHz channel/)).toBeNull()
  })

  it('names DFS in a tick only on 5 GHz', async () => {
    const two = structuredClone(response)
    const radio = two.devices[0].radios[0]
    radio.band = '2g'; radio.htmode = 'HT20'; radio.current_channel = 6; radio.current_mhz = 2437
    radio.channels = [{ band: '2g', channel: 6, mhz: 2437, state: 'in-use', availability: 'enabled', in_use: true, restricted: false, dfs: null, excluded: null, flags: [] }]
    api.radios.mockResolvedValue(two)
    const { unmount } = render(<Radios />)
    const tick = within(await screen.findByRole('list', { name: /^2\.4\sGHz channels$/ })).getByText('6')
    expect(tick.getAttribute('aria-label')).not.toMatch(/DFS/)
    unmount()
    api.radios.mockResolvedValue(response)
    render(<Radios />)
    expect(within(await screen.findByRole('list', { name: /^5\sGHz channels$/ })).getByText('36').getAttribute('aria-label')).toMatch(/DFS unknown/)
  })

  it('closes a row popover with Escape and returns focus to its trigger', async () => {
    render(<Radios />)
    const table = await screen.findByRole('table', { name: 'Per-radio observability' })
    const trigger = await within(table).findByRole('button', { name: 'Suggested channel for Gateway AP radio0' })
    trigger.focus()
    fireEvent.click(trigger)
    expect(screen.getByRole('dialog', { name: /Suggested channel/ })).toBeTruthy()
    fireEvent.keyDown(trigger, { key: 'ArrowDown' })
    expect(screen.getByRole('dialog', { name: /Suggested channel/ })).toBeTruthy()
    fireEvent.keyDown(trigger, { key: 'Escape' })
    await waitFor(() => expect(screen.queryByRole('dialog', { name: /Suggested channel/ })).toBeNull())
    await waitFor(() => expect(document.activeElement).toBe(trigger))
  })

  it('keeps the readings of columns that gave way reachable as text, and names them in the note', async () => {
    const width = vi.spyOn(HTMLElement.prototype, 'clientWidth', 'get').mockReturnValue(700)
    try {
      api.stats.mockImplementation(async (kind: string) => ({
        device_id: 7, kind, key: 'radio0', resolution: '5m',
        points: [{ ts: Math.floor(Date.now() / 1000) - 60, avg: kind === 'radio_signal_avg_dbm' ? -67 : 12, min: 0, max: 0, cnt: 5 }],
      }))
      render(<Radios />)
      const table = await screen.findByRole('table', { name: 'Per-radio observability' })
      await waitFor(() => expect(within(table).queryByRole('columnheader', { name: 'Signal' })).toBeNull())
      expect(screen.getByText(/are hidden at this width: open Readings beside the radio's name/)).toBeTruthy()
      fireEvent.click(await within(table).findByRole('button', { name: 'Readings for Gateway AP radio0' }))
      const panel = screen.getByRole('dialog', { name: 'Readings · Gateway AP radio0' })
      expect(within(panel).getByText(/67.*dBm/)).toBeTruthy()
      expect(within(panel).queryAllByRole('button')).toHaveLength(1) // its own Close
    } finally {
      width.mockRestore()
    }
  })

  it('lets a closed popover trigger behave as any cell control: Escape returns focus to the row', async () => {
    render(<Radios />)
    const table = await screen.findByRole('table', { name: 'Per-radio observability' })
    const trigger = await within(table).findByRole('button', { name: 'Suggested channel for Gateway AP radio0' })
    trigger.focus()
    fireEvent.keyDown(trigger, { key: 'Escape' })
    expect(document.activeElement).toBe(trigger.closest('tr'))
  })

  it('does not offer a scan for configured Wi-Fi with no runtime interface', async () => {
    const absent = structuredClone(response)
    absent.devices[0].radios[0].interfaces = [{ name: '', mode: 'ap' }]
    api.radios.mockResolvedValue(absent)
    render(<Radios />)
    await screen.findByRole('table', { name: 'Per-radio observability' })
    expect(screen.queryByRole('button', { name: 'Scan…' })).toBeNull()
  })

  it('focuses every shown device, releases focus, and refreshes after one rollup window', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    const second = structuredClone(response.devices[0])
    second.device_id = 8
    second.name = 'Second AP'
    const focused = { ...response, devices: [response.devices[0], second] }
    api.radios.mockResolvedValue(focused)
    const releases = [vi.fn(), vi.fn()]
    live.watch.mockImplementationOnce(() => releases[0]).mockImplementationOnce(() => releases[1])

    const view = render(<Radios />)
    await waitFor(() => expect(live.watch.mock.calls.map(([id]) => id)).toEqual([7, 8]))
    const before = api.radios.mock.calls.length
    await act(async () => {
      vi.advanceTimersByTime(5 * 60 * 1000)
      await Promise.resolve()
    })
    await waitFor(() => expect(api.radios.mock.calls.length).toBeGreaterThan(before))
    view.unmount()
    expect(releases[0]).toHaveBeenCalledTimes(1)
    expect(releases[1]).toHaveBeenCalledTimes(1)
    vi.useRealTimers()
  })
})

describe('ChannelAnalyser heat strip', () => {
  it('leaves no tooltip hide timer behind when it unmounts with one pending', () => {
    vi.useFakeTimers()
    const radio = structuredClone(response.devices[0].radios[0])
    radio.latest_scan = { id: 9, radio: { device_id: 7, radio_key: 'radio0' }, status: 'completed', started_at: 1, finished_at: 2, detail: {} }
    radio.analysis = {
      basis: 'scan-v2 congestion', unlisted: 0, scan_id: 9, observed_at: Date.now(),
      channels: [
        { band: '5g', channel: 36, mhz: 5180, availability: 'enabled', networks: 1, overlapping: 1, strongest_dbm: -50, unknown_signal: 0, widths: [], unknown_width: 0, congestion: 40 },
        { band: '5g', channel: 44, mhz: 5220, availability: 'enabled', networks: 0, overlapping: 0, unknown_signal: 0, widths: [], unknown_width: 0, congestion: 0 },
      ],
    }
    const view = render(<ChannelAnalyser radios={[{ id: '7/radio0', deviceName: 'Gateway AP', radio, canScan: true }]} why={null} />)
    const cell = screen.getByRole('option', { name: /^Channel 44/ })
    fireEvent.mouseEnter(cell)
    fireEvent.mouseLeave(cell)
    // The pointer has left the cell: the tooltip's hide is pending.
    expect(vi.getTimerCount()).toBeGreaterThan(0)
    view.unmount()
    expect(vi.getTimerCount()).toBe(0)
  })
})
