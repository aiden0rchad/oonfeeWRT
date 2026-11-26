import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { SwitchPortsView } from './SwitchPorts'
import { ApiError } from '../lib/api'
import type { SwitchPort, SwitchPortsResult } from '../lib/api'

const mocks = vi.hoisted(() => ({ switchPorts: vi.fn(), setPortOrder: vi.fn(), stats: vi.fn() }))
vi.mock('../lib/api', async (original) => ({ ...(await original<typeof import('../lib/api')>()), api: mocks }))
vi.mock('uplot', () => ({ default: class { setSize() {} destroy() {} } }))

const port = (name: string, link: SwitchPort['link'], extra: Partial<SwitchPort> = {}): SwitchPort => ({
  key: name, name, interface: name, link, wan: false, rx_bytes: null, tx_bytes: null, rx_rate: null, tx_rate: null, trend: [],
  connected_to: [], speed_mbps: null, duplex: null, faults: [], transitions: null, expected_speed_mbps: null,
  alert_setting: { speed_mbps: null, expect_empty: false, ghost_opt_out: false, revision: 0, changed_at: null }, ...extra,
})
const result = (ports: SwitchPort[], extra: Partial<SwitchPortsResult> = {}): SwitchPortsResult => ({
  device_id: 5, device_name: 'Core switch', device_mac: '02:00:00:00:28:01', kind: 'dsa', state: 'ok', reason: 'Every port’s link state was read.', read_at: 1_800_000_000,
  paused: false, interval_seconds: 300, stale_after_seconds: 900, ports,
  order: { custom: false, revision: 0, changed_at: null, missing: [] }, port_alert_rules: [], ...extra,
})

describe('SwitchPortsView', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    mocks.stats.mockImplementation((kind: string, device_id: number, key: string) => Promise.resolve({ device_id, kind, key, resolution: '5m', points: [] }))
  })

  it('draws a port with no reported state as unknown with its reason, and lists only the states present', async () => {
    mocks.switchPorts.mockResolvedValue(result([
      port('lan1', 'up', { rx_rate: 1000, tx_rate: 500 }),
      port('lan2', 'unknown', { link_reason: 'The router listed this port without its link state.' }),
    ], { state: 'partial', reason: '1 of 2 ports have no known link state; each says why.' }))
    render(<SwitchPortsView deviceID={5} />)
    const unknown = await screen.findByRole('option', { name: 'lan2, unknown' })
    expect(unknown.getAttribute('data-link')).toBe('unknown')
    expect(screen.getByRole('button', { name: 'Unknown: The router listed this port without its link state.' })).toBeTruthy()
    expect(screen.getByText('Schematic: order by name, not physical position')).toBeTruthy()
    const legend = within(screen.getByRole('list', { name: 'Legend' }))
    expect(legend.getByText('Link up')).toBeTruthy()
    expect(legend.getByText('Unknown')).toBeTruthy()
    expect(legend.queryByText('No link')).toBeNull()
  })

  it('moves along the panel with the arrow keys and selects with Enter, selecting the row too', async () => {
    mocks.switchPorts.mockResolvedValue(result([port('lan1', 'up'), port('lan2', 'down'), port('lan3', 'down')]))
    render(<SwitchPortsView deviceID={5} />)
    const panel = await screen.findByRole('listbox', { name: 'Ports' })
    fireEvent.focus(panel)
    fireEvent.keyDown(panel, { key: 'ArrowRight' })
    fireEvent.keyDown(panel, { key: 'Enter' })
    expect(screen.getByRole('option', { name: 'lan2, no link' }).getAttribute('aria-selected')).toBe('true')
    expect(screen.getByRole('button', { name: 'lan2', pressed: true })).toBeTruthy()
    expect(screen.getByRole('region', { name: 'lan2 history' })).toBeTruthy()
  })

  it('shows every row again when a port the filter hides is picked on the drawing', async () => {
    mocks.switchPorts.mockResolvedValue(result([port('lan1', 'up'), port('lan2', 'down')]))
    render(<SwitchPortsView deviceID={5} />)
    const panel = await screen.findByRole('listbox', { name: 'Ports' })
    fireEvent.click(within(screen.getByRole('group', { name: 'Filter table' })).getByRole('button', { name: /Link up/ }))
    expect(screen.queryByRole('button', { name: 'lan2' })).toBeNull()
    fireEvent.focus(panel)
    fireEvent.keyDown(panel, { key: 'ArrowRight' })
    fireEvent.keyDown(panel, { key: 'Enter' })
    expect(screen.getByRole('button', { name: 'lan2', pressed: true })).toBeTruthy()
    expect(screen.getByText('Showing all ports, so lan2 is in the table.')).toBeTruthy()
  })

  it('saves a corrected order with the revision it opened on, and offers no editor without the role', async () => {
    mocks.switchPorts.mockResolvedValue(result([port('lan1', 'up'), port('lan2', 'down')], { order: { custom: false, revision: 3, changed_at: null, missing: [] } }))
    const { unmount } = render(<SwitchPortsView deviceID={5} />)
    await screen.findByRole('listbox', { name: 'Ports' })
    expect(screen.queryByRole('button', { name: 'Change port order' })).toBeNull()
    unmount()
    mocks.setPortOrder.mockResolvedValue({ changed: true, order: ['lan2', 'lan1'], revision: 4 })
    render(<SwitchPortsView deviceID={5} canOrder />)
    fireEvent.click(await screen.findByRole('button', { name: 'Change port order' }))
    fireEvent.click(screen.getByRole('button', { name: 'Move lan2 earlier' }))
    fireEvent.click(screen.getByRole('button', { name: 'Save order' }))
    await waitFor(() => expect(mocks.setPortOrder).toHaveBeenCalledWith(5, ['lan2', 'lan1'], 3, '02:00:00:00:28:01'))
    await waitFor(() => expect(mocks.switchPorts).toHaveBeenCalledTimes(3))
  })

  it('retries a refused reset as a reset, and only once the order now saved has been loaded', async () => {
    const custom = (revision: number) => ({ order: { custom: true, revision, changed_at: 1_800_000_000, missing: [] } })
    mocks.switchPorts.mockResolvedValueOnce(result([port('lan2', 'down'), port('lan1', 'up')], custom(3)))
    let answer: (r: SwitchPortsResult) => void = () => {}
    mocks.switchPorts.mockReturnValueOnce(new Promise<SwitchPortsResult>((resolve) => { answer = resolve }))
    mocks.setPortOrder.mockRejectedValueOnce(new ApiError(409, 'the port order was changed since this editor was opened'))
    mocks.setPortOrder.mockResolvedValueOnce({ changed: true, order: [], revision: 6 })
    render(<SwitchPortsView deviceID={5} canOrder />)
    fireEvent.click(await screen.findByRole('button', { name: 'Change port order' }))
    fireEvent.click(screen.getByRole('button', { name: 'Reset to name order' }))
    await screen.findByText(/Loading the order now saved/)
    expect(screen.queryByRole('button', { name: 'Reset to name order anyway' })).toBeNull()
    answer(result([port('lan1', 'up'), port('lan2', 'down')], custom(5)))
    fireEvent.click(await screen.findByRole('button', { name: 'Reset to name order anyway' }))
    await waitFor(() => expect(mocks.setPortOrder).toHaveBeenLastCalledWith(5, [], 5, '02:00:00:00:28:01'))
  })

  it('shows a port as unknown once the freshness the controller gave it runs out, even while a refresh is pending', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
    let clock = 1_000_000
    const now = vi.spyOn(performance, 'now').mockImplementation(() => clock)
    try {
      mocks.switchPorts.mockResolvedValueOnce(result([port('lan1', 'up', { fresh_for_seconds: 10, speed_mbps: 100, duplex: 'half' }), port('lan2', 'down', { fresh_for_seconds: 600 })]))
      mocks.switchPorts.mockReturnValue(new Promise(() => {}))
      render(<SwitchPortsView deviceID={5} />)
      await screen.findByRole('option', { name: 'lan1, link up, 100\u00a0Mbps half duplex' })
      clock += 16_000
      act(() => { vi.advanceTimersByTime(5_000) })
      expect(screen.getByRole('option', { name: 'lan1, unknown' })).toBeTruthy()
      expect(screen.getByRole('option', { name: 'lan2, no link' })).toBeTruthy()
    } finally {
      now.mockRestore()
      vi.useRealTimers()
    }
  })

  it('says a history refresh failed, with Retry, even when the answer before it was empty', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
    try {
      mocks.switchPorts.mockResolvedValue(result([port('lan1', 'up')]))
      render(<SwitchPortsView deviceID={5} />)
      fireEvent.click(await screen.findByRole('option', { name: /^lan1/ }))
      await screen.findByText(/Nothing was recorded for lan1/)
      mocks.stats.mockRejectedValue(new Error('controller unreachable'))
      act(() => { vi.advanceTimersByTime(5 * 60_000) })
      expect((await screen.findAllByText(/The latest read of this chart failed/)).length).toBeGreaterThan(0)
      expect(screen.queryByText(/Nothing was recorded for lan1/)).toBeNull()
      expect(screen.getAllByRole('button', { name: 'Retry' }).length).toBeGreaterThan(0)
      // Announced through the history section's one live region, mounted before the failure.
      expect(within(screen.getByRole('region', { name: 'lan1 history' })).getByRole('status').textContent)
        .toMatch(/^Latest read failed, earlier one shown: link, speed, receive errors/)
    } finally {
      vi.useRealTimers()
    }
  })
})
