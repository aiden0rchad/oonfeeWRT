import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import type { TopologyEdge, TopologySnapshot } from '../lib/api'
import { parseTopologyPositions, topologyLayoutKey } from './Topology.layout'

const api = {
  topology: vi.fn(),
  topologyHistory: vi.fn(),
  clients: vi.fn(),
  device: vi.fn(),
  deviceSeries: vi.fn(),
  wifiQuality: vi.fn(() => new Promise(() => {})),
  overhead: vi.fn(),
  stats: vi.fn(),
  lldpCapability: vi.fn(),
  changeLLDPCapability: vi.fn(),
}

vi.mock('../lib/api', () => ({ api }))

const { Topology, detailText, topologyEdgesAt } = await import('./Topology')

const at = 1_787_100_000_000
const edge = (id: number, parent: string, child: string, port: string, medium: TopologyEdge['medium'], confidence: TopologyEdge['confidence'], extra: Partial<TopologyEdge> = {}): TopologyEdge => ({
  id, parent_id: parent, child_id: child, parent_port: port, medium, confidence, valid_from: at - 100_000, last_seen: at,
  evidence: [{ kind: 'bridge_fdb', source: 'brctl.showmacs', device_id: 1, detail: { bridge: 'br-lan' } }], ambiguities: [], ...extra,
})
const phone = 'client:02:00:00:00:00:01'
const current: TopologySnapshot = {
  at,
  complete: true,
  truncated: false,
  gaps: [],
  nodes: [
    { id: 'synthetic:internet', kind: 'synthetic', name: 'Internet', synthetic: true },
    { id: 'device:1', kind: 'device', name: 'Gateway', device_id: 1, online: true, synthetic: false },
    { id: 'device:2', kind: 'device', name: 'Hall AP', device_id: 2, online: true, synthetic: false },
    { id: 'device:3', kind: 'device', name: 'Office switch', device_id: 3, online: true, synthetic: false },
    { id: 'device:4', kind: 'device', name: 'Garage AP', device_id: 4, online: false, synthetic: false },
    { id: phone, kind: 'client', name: 'Phone', mac: '02:00:00:00:00:01', online: true, synthetic: false },
    { id: 'client:02:00:00:00:00:02', kind: 'client', name: 'Laptop', mac: '02:00:00:00:00:02', online: true, synthetic: false },
    { id: 'client:02:00:00:00:00:03', kind: 'client', name: 'Tablet', mac: '02:00:00:00:00:03', online: true, synthetic: false },
    { id: 'client:02:00:00:00:00:04', kind: 'client', name: 'Printer', mac: '02:00:00:00:00:04', online: true, synthetic: false },
  ],
  edges: [
    edge(1, 'synthetic:internet', 'device:1', '', 'uplink', 'measured'),
    edge(2, 'device:1', 'device:2', 'lan2', 'wired', 'measured'),
    edge(3, 'device:1', 'device:3', 'lan1', 'wired', 'inferred'),
    edge(4, 'device:2', phone, 'phy0-ap0', 'wireless', 'measured'),
    edge(5, 'device:2', 'client:02:00:00:00:00:02', 'phy0-ap0', 'wireless', 'measured'),
    edge(6, 'device:2', 'client:02:00:00:00:00:03', 'phy0-ap0', 'wireless', 'measured'),
    edge(7, 'device:3', 'client:02:00:00:00:00:04', 'lan3', 'wired', 'ambiguous', {
      ambiguities: ['also learned on lan4 of Gateway'],
      evidence: [{ kind: 'bridge_fdb', source: 'brctl.showmacs', device_id: 3, detail: { port: { name: 'lan3', no: 3 } } }],
    }),
  ],
  last_known_edges: [edge(90, 'device:1', 'device:4', 'lan4', 'wired', 'measured', { valid_to: at - 3 * 3_600_000, last_seen: at - 3 * 3_600_000 })],
}
const partial = (gaps: string[]): TopologySnapshot => ({ ...current, complete: false, gaps })

const item = (name: RegExp) => screen.getByRole('treeitem', { name })
const pressOn = (key: string) => fireEvent.keyDown(document.activeElement!, { key })

beforeEach(() => {
  vi.resetAllMocks()
  localStorage.clear()
  window.history.replaceState(null, '', '/topology')
  api.topology.mockResolvedValue(current)
  api.topologyHistory.mockResolvedValue(current)
  api.clients.mockResolvedValue({ clients: [{ mac: '02:00:00:00:00:01', signal: -57 }], total: 1, limit: 5000, offset: 0 })
  api.device.mockResolvedValue({
    id: 2, mac: 'aa:bb:cc:dd:ee:02', name: 'Hall AP', host: '192.0.2.2', role: 'ap',
    functions: ['ap', 'switch'], adopted: true, adopted_at: 1, class: 'A', firmware: 'OpenWrt',
    last_seen: 2, poll_state: 'baseline', status: 'online', capabilities: null,
    interfaces: [], radios: [], stations: [],
  })
  api.deviceSeries.mockResolvedValue({ series: {} })
  api.overhead.mockRejectedValue(new Error('none'))
  api.stats.mockRejectedValue(new Error('none'))
  api.lldpCapability.mockResolvedValue({ device_id: 2, name: 'Hall AP', state: 'not_installed', requested_packages: ['lldpd'], added_packages: [] })
})

afterEach(() => {
  vi.useRealTimers()
})

it('renders nested evidence without JavaScript object placeholders', () => {
  const text = detailText({ attachment: { scope: 'physical', ports: ['lan1', 'lan3'] }, vlan: 3 })
  expect(text).toBe('attachment: {ports: [lan1, lan3], scope: physical} · vlan: 3')
})

it('uses half-open validity intervals', () => {
  const edges = [edge(1, 'a', 'b', '', 'wired', 'measured', { valid_from: 10, valid_to: 20 })]
  expect(topologyEdgesAt(edges, 10)).toHaveLength(1)
  expect(topologyEdgesAt(edges, 20)).toHaveLength(0)
})

describe('Topology map', () => {
  it('draws the snapshot as a tree with clients collapsed and nothing the snapshot lacks', async () => {
    render(<Topology />)
    const tree = await screen.findByRole('tree', { name: 'Network map' })
    // Three clients of one parent are one node; the single printer stands alone.
    expect(within(tree).getAllByRole('treeitem').map((node) => node.getAttribute('aria-label')!.split(',')[0]))
      .toEqual(['Internet', 'Gateway', 'Office switch', 'Printer', 'Hall AP', '3 clients'])
    const drawn = [...document.querySelectorAll('.topology-link')].flatMap((link) => link.getAttribute('data-edges')!.split(' '))
    expect(drawn.sort()).toEqual(['1', '2', '3', '4', '5', '6', '7'])
    // Line style says the evidence, readable without colour: the label carries a word or mark too.
    const confidence = (id: string) => document.querySelector(`.topology-link[data-edges="${id}"]`)!.getAttribute('data-confidence')
    expect([confidence('2'), confidence('3'), confidence('7')]).toEqual(['measured', 'inferred', 'ambiguous'])
    expect(screen.getByText('lan1').parentElement!.textContent).toBe('lan1inferred')
    expect(screen.getByText('lan3').parentElement!.textContent).toBe('lan3?')

    // The expired placement is not drawn: the device is listed with where it was last seen.
    expect(screen.queryByText('Garage AP')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: /Not currently placed/ }))
    const unplaced = screen.getByRole('list', { name: 'Not currently placed' })
    expect(within(unplaced).getByText('Garage AP')).toBeTruthy()
    // Its state is a word, not only the dot's colour.
    expect(within(unplaced).getByText('offline')).toBeTruthy()
    expect(within(unplaced).getByText(/^last on Gateway lan4, \d+ (h|d) ago$/)).toBeTruthy()
    expect(screen.queryByRole('button', { name: /sources? not observed|Coverage incomplete/ })).toBeNull()
  })

  it('walks the tree with the keyboard, expands a client group and opens the panel with Enter', async () => {
    render(<Topology />)
    await screen.findByRole('tree')
    const first = item(/^Internet/)
    expect(first.tabIndex).toBe(0)
    first.focus()
    pressOn('ArrowRight')
    await waitFor(() => expect(document.activeElement).toBe(item(/^Gateway/)))
    pressOn('ArrowRight')
    // Children are in port order: lan1 before lan2.
    await waitFor(() => expect(document.activeElement).toBe(item(/^Office switch/)))
    pressOn('ArrowDown')
    await waitFor(() => expect(document.activeElement).toBe(item(/^Hall AP/)))
    pressOn('ArrowRight')
    await waitFor(() => expect(document.activeElement).toBe(item(/^3 clients/)))
    expect(item(/^3 clients/).getAttribute('aria-expanded')).toBe('false')
    pressOn('ArrowRight')
    expect(item(/^3 clients/).getAttribute('aria-expanded')).toBe('true')
    pressOn('ArrowRight')
    await waitFor(() => expect(document.activeElement).toBe(item(/^Laptop/)))
    // Drawn under the group, but linked to the access point: the label names it, never an empty "linked to ,".
    expect(item(/^Laptop/).getAttribute('aria-label')).toBe('Laptop, Client, linked to Hall AP, on phy0-ap0, measured')
    pressOn('ArrowLeft')
    await waitFor(() => expect(document.activeElement).toBe(item(/^3 clients/)))
    pressOn('ArrowLeft')
    expect(screen.queryByRole('treeitem', { name: /^Laptop/ })).toBeNull()

    const plane = document.querySelector<HTMLElement>('.topology-plane')!
    const scale = () => plane.style.transform
    const before = scale()
    pressOn('+')
    expect(scale()).not.toBe(before)

    pressOn('ArrowLeft')
    await waitFor(() => expect(document.activeElement).toBe(item(/^Hall AP/)))
    pressOn('Enter')
    const panel = await screen.findByRole('dialog', { name: 'Hall AP' })
    await waitFor(() => expect(panel.contains(document.activeElement)).toBe(true))
  })

  it('opens a link with both ends, its evidence and alternatives, and gives focus back on close', async () => {
    render(<Topology />)
    await screen.findByRole('tree')
    fireEvent.click(screen.getByText('lan3'))
    const panel = await screen.findByRole('dialog', { name: 'Printer to Office switch' })
    expect(window.location.search).toBe('?open=link%3A7')
    expect(within(panel).getByRole('button', { name: 'Office switch' })).toBeTruthy()
    expect(within(panel).getByRole('button', { name: 'Printer' })).toBeTruthy()
    expect(within(panel).getByText('bridge_fdb')).toBeTruthy()
    expect(within(panel).getByText('via brctl.showmacs')).toBeTruthy()
    expect(within(panel).getByText('port: {name: lan3, no: 3}')).toBeTruthy()
    expect(within(panel).getByText('also learned on lan4 of Gateway')).toBeTruthy()

    fireEvent.click(within(panel).getByRole('button', { name: 'Close' }))
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(window.location.search).toBe('')
    await waitFor(() => expect(document.activeElement).toBe(item(/^Printer/)))
  })

  it('opens a deep link to a link on first load with focus in the panel', async () => {
    window.history.replaceState(null, '', '/topology?open=link:3')
    render(<Topology />)
    const panel = await screen.findByRole('dialog', { name: 'Office switch to Gateway' })
    await waitFor(() => expect(panel.contains(document.activeElement)).toBe(true))
    expect(document.querySelector('.topology-link[data-edges="3"]')!.getAttribute('data-highlighted')).toBe('true')
  })

  it('gives the same links as a table in tree order, each opening its panel', async () => {
    render(<Topology />)
    await screen.findByRole('tree')
    fireEvent.click(screen.getByRole('button', { name: 'View as table' }))
    const table = screen.getByRole('table', { name: 'Topology links' })
    const names = [...table.querySelectorAll<HTMLElement>('.topology-table-name')]
    expect(names.map((cell) => cell.textContent)).toEqual(['Gateway', 'Office switch', 'Printer', 'Hall AP', 'Laptop', 'Phone', 'Tablet'])
    const indent = (name: string) => parseFloat(names.find((cell) => cell.textContent === name)!.parentElement!.style.paddingInlineStart)
    expect(indent('Printer')).toBeGreaterThan(indent('Office switch'))
    expect(window.location.search).toBe('?view=table')
    fireEvent.click(names[5])
    const panel = await screen.findByRole('dialog', { name: 'Phone to Hall AP' })
    expect(within(panel).getByText('−57 dBm')).toBeTruthy()
  })

  it('notes incomplete coverage in the toolbar and lists every gap', async () => {
    api.topology.mockResolvedValue(partial(['device:2/lldp: unknown', 'edge:7: bridge port number could not be mapped']))
    render(<Topology />)
    fireEvent.click(await screen.findByRole('button', { name: '2 sources not observed' }))
    const popover = screen.getByRole('dialog', { name: 'Topology coverage' })
    expect(within(popover).getByText('device:2/lldp: unknown')).toBeTruthy()
    expect(within(popover).getByText('edge:7: bridge port number could not be mapped')).toBeTruthy()
  })
})

describe('Topology review actions', () => {
  it('offers the opt-in capability path without installing from Topology', async () => {
    const reviewCapabilities = vi.fn()
    api.topology.mockResolvedValue(partial([
      'device:1/brctl.showstp: source call failure: access/permission denied',
      'device:1/ip-4-neigh: source call failure: access/permission denied',
      'device:2/ip-6-neigh: source call failure: access/permission denied, decode/invalid data',
    ]))
    render(<Topology onReviewCapabilities={reviewCapabilities} />)

    const notice = await screen.findByRole('group', { name: 'Information: Bridge and neighbor sources' })
    expect(within(notice).getByText(/Topology evidence is unavailable on 2 routers/i)).toBeTruthy()
    const toggle = within(notice).getByText('More information about topology sources')
    const details = toggle.closest('details')
    expect(details?.open).toBe(false)
    const review = within(notice).getByRole('button', { name: 'Review optional capability' })
    expect(review.closest('.notice-disclosure')).toBeNull()
    fireEvent.click(toggle)
    expect(within(notice).getByText(/never runs automatically/i)).toBeTruthy()
    fireEvent.click(review)
    expect(reviewCapabilities).toHaveBeenCalledTimes(1)
    expect(api.topology).toHaveBeenCalledTimes(1)
  })

  it('offers the LLDP review for an LLDP gap and no access review for other failures', async () => {
    const reviewCapabilities = vi.fn()
    api.topology.mockResolvedValue(partial([
      'device:1/ip-4-neigh: source state is stale',
      'device:2/brctl.showstp: source call failure: unsupported operation',
      'device:5/lldp: source call failure: access/permission denied',
    ]))
    render(<Topology onReviewCapabilities={reviewCapabilities} />)
    const notice = await screen.findByRole('group', { name: 'Information: LLDP source' })
    expect(within(notice).getByText(/Wired peer and port evidence is unavailable on 1 router\./)).toBeTruthy()
    fireEvent.click(within(notice).getByRole('button', { name: 'Review LLDP capability' }))
    expect(reviewCapabilities).toHaveBeenCalledTimes(1)
    expect(screen.queryByRole('button', { name: 'Review optional capability' })).toBeNull()
  })
})

describe('Topology requests', () => {
  it('requests a bounded history interval and draws only the links of the selected instant', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    vi.setSystemTime(new Date('2026-08-19T12:00:00Z'))
    const transition = current.edges[1].valid_from
    api.topologyHistory.mockResolvedValueOnce({
      ...current,
      edges: [
        ...current.edges.filter((link) => link.id !== 2),
        { ...current.edges[1], id: 20, parent_port: 'lan5', valid_from: transition - 10_000, valid_to: transition },
        current.edges[1],
      ],
    })
    render(<Topology />)
    await screen.findByRole('tree', { name: 'Network map' })
    fireEvent.click(screen.getByRole('button', { name: 'History' }))
    await waitFor(() => expect(api.topologyHistory).toHaveBeenCalledTimes(1))
    const [from, to] = api.topologyHistory.mock.calls[0]
    expect(to - from).toBe(24 * 60 * 60 * 1000)
    await screen.findByRole('tree', { name: /^Network map at / })
    expect(screen.getByText('lan2')).toBeTruthy()
    expect(screen.queryByText('lan5')).toBeNull()
    fireEvent.change(screen.getByLabelText('Selected topology history time'), { target: { value: transition - 1 } })
    expect(screen.getByText('lan5')).toBeTruthy()
    expect(screen.queryByText('lan2')).toBeNull()
  })

  it('never shows a late response from an abandoned mode', async () => {
    let resolveHistory!: (value: TopologySnapshot) => void
    api.topologyHistory.mockReturnValueOnce(new Promise<TopologySnapshot>((resolve) => { resolveHistory = resolve }))
    render(<Topology />)
    await screen.findByRole('tree', { name: 'Network map' })
    fireEvent.click(screen.getByRole('button', { name: 'History' }))
    await waitFor(() => expect(api.topologyHistory).toHaveBeenCalledTimes(1))
    expect(screen.queryByRole('tree')).toBeNull()
    expect(screen.getByText('Loading topology…')).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: 'Current' }))
    await screen.findByRole('tree', { name: 'Network map' })
    resolveHistory({ ...current, edges: [] })
    await Promise.resolve()
    expect(screen.getByRole('tree', { name: 'Network map' })).toBeTruthy()
    expect(screen.getAllByRole('treeitem')).toHaveLength(6)
  })

  it('aborts topology requests abandoned by mode, range, or unmount changes', async () => {
    api.topology.mockReturnValue(new Promise(() => {}))
    api.topologyHistory.mockReturnValue(new Promise(() => {}))
    const view = render(<Topology />)
    await waitFor(() => expect(api.topology).toHaveBeenCalledTimes(1))
    const currentSignal = api.topology.mock.calls[0][1] as AbortSignal
    fireEvent.click(screen.getByRole('button', { name: 'History' }))
    await waitFor(() => expect(api.topologyHistory).toHaveBeenCalledTimes(1))
    expect(currentSignal.aborted).toBe(true)
    const firstHistorySignal = api.topologyHistory.mock.calls[0][2] as AbortSignal
    fireEvent.change(screen.getByLabelText('Topology history range'), { target: { value: '168' } })
    await waitFor(() => expect(api.topologyHistory).toHaveBeenCalledTimes(2))
    expect(firstHistorySignal.aborted).toBe(true)
    const secondHistorySignal = api.topologyHistory.mock.calls[1][2] as AbortSignal
    view.unmount()
    expect(secondHistorySignal.aborted).toBe(true)
  })

  it('keeps the map and says so when a refresh fails, but shows no old map for a failed new mode', async () => {
    api.topology.mockResolvedValueOnce(current).mockRejectedValueOnce(new Error('refresh failed'))
    api.topologyHistory.mockRejectedValueOnce(new Error('history unavailable'))
    render(<Topology />)
    await screen.findByRole('tree')
    fireEvent.click(screen.getByRole('button', { name: 'Refresh' }))
    // Only the failure is announced; the age beside it ticks without being read out again.
    expect((await screen.findByRole('alert')).textContent).toBe('Refresh failed: refresh failed.')
    expect(document.querySelector('.topology-freshness')?.textContent).toMatch(/Showing the map from .+Retry$/)
    expect(screen.getByRole('tree')).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: 'History' }))
    expect((await screen.findByRole('alert')).textContent).toMatch(/history unavailable — no graph is available for this request/)
    expect(screen.queryByRole('tree')).toBeNull()
  })

  it('reaches the full retained range and applies an accessible bounded custom range', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    vi.setSystemTime(new Date('2026-08-20T12:00:00Z'))
    render(<Topology />)
    await waitFor(() => expect(api.topology).toHaveBeenCalledTimes(1))
    fireEvent.click(screen.getByRole('button', { name: 'History' }))
    await waitFor(() => expect(api.topologyHistory).toHaveBeenCalledTimes(1))
    fireEvent.change(screen.getByLabelText('Topology history range'), { target: { value: '744' } })
    await waitFor(() => expect(api.topologyHistory).toHaveBeenCalledTimes(2))
    const [retainedFrom, retainedTo] = api.topologyHistory.mock.calls[1]
    expect(retainedTo - retainedFrom).toBe(31 * 24 * 60 * 60 * 1000)

    fireEvent.change(screen.getByLabelText('Topology history range'), { target: { value: 'custom' } })
    const fromInput = screen.getByLabelText('Custom topology history start') as HTMLInputElement
    const toInput = screen.getByLabelText('Custom topology history end') as HTMLInputElement
    fireEvent.change(fromInput, { target: { value: '2026-08-01T08:00' } })
    fireEvent.change(toInput, { target: { value: '2026-08-20T08:00' } })
    fireEvent.click(screen.getByRole('button', { name: 'Apply custom range' }))
    await waitFor(() => expect(api.topologyHistory).toHaveBeenCalledTimes(3))
    expect(api.topologyHistory.mock.calls[2].slice(0, 2)).toEqual([new Date('2026-08-01T08:00').getTime(), new Date('2026-08-20T08:00').getTime()])
    fireEvent.change(fromInput, { target: { value: '2026-07-01T08:00' } })
    fireEvent.click(screen.getByRole('button', { name: 'Apply custom range' }))
    expect(screen.getByRole('alert').textContent).toMatch(/cannot exceed 31 days/)
    expect(api.topologyHistory).toHaveBeenCalledTimes(3)
  })
})

describe('Topology arrangement saved in this browser', () => {
  const account = '7:owner'
  const controller = 'site-test'
  const key = () => topologyLayoutKey(account, controller)!
  const where = (node: HTMLElement) => ({ x: parseFloat(node.style.left), y: parseFloat(node.style.top) })

  it('saves keyboard moves for this account, restores them, and resets only this layout', async () => {
    const view = render(<Topology userKey={account} controllerKey={controller} />)
    await screen.findByRole('tree')
    const automatic = where(item(/^Hall AP/))
    fireEvent.click(screen.getByRole('button', { name: 'Arrange layout' }))
    fireEvent.keyDown(item(/^Arrange Hall AP/), { key: 'ArrowRight' })
    fireEvent.keyDown(item(/^Arrange Hall AP/), { key: 'ArrowLeft', shiftKey: true })
    expect(where(item(/^Arrange Hall AP/))).toEqual({ x: automatic.x + 18, y: automatic.y })
    expect(screen.getByText('Layout saved in this browser.')).toBeTruthy()
    expect(api.device).not.toHaveBeenCalled()

    const otherKey = topologyLayoutKey('8:reader', controller)!
    localStorage.setItem(otherKey, JSON.stringify({ other: { x: 160, y: 160 } }))
    view.unmount()
    render(<Topology userKey={account} controllerKey={controller} />)
    await screen.findByRole('tree')
    expect(where(item(/^Hall AP/))).toEqual({ x: automatic.x + 18, y: automatic.y })
    fireEvent.click(screen.getByRole('button', { name: 'Reset layout' }))
    expect(where(item(/^Hall AP/))).toEqual(automatic)
    expect(localStorage.getItem(key())).toBeNull()
    expect(localStorage.getItem(otherKey)).not.toBeNull()
  })

  it('removes a layout saved for the old node sizes instead of applying it', async () => {
    const legacy = `oonfeewrt:topology-layout:v1:${JSON.stringify([window.location.origin, controller, account, 'current'])}`
    localStorage.setItem(legacy, JSON.stringify({ 'device:2': { x: 900, y: 600, unplaced: false } }))
    render(<Topology userKey={account} controllerKey={controller} />)
    await screen.findByRole('tree')
    expect(localStorage.getItem(legacy)).toBeNull()
    expect(where(item(/^Hall AP/))).not.toEqual({ x: 900 - 92, y: 600 - 22 })
    expect(screen.getByRole('button', { name: 'Reset layout' })).toHaveProperty('disabled', true)
  })

  it('saves a finished drag, drops a cancelled one, and a drag never opens the panel', async () => {
    render(<Topology userKey={account} controllerKey={controller} />)
    await screen.findByRole('tree')
    fireEvent.click(screen.getByRole('button', { name: 'Arrange layout' }))
    const node = item(/^Arrange Hall AP/)
    const automatic = where(node)
    fireEvent.pointerDown(node, { button: 0, pointerId: 9, clientX: 100, clientY: 100 })
    fireEvent.pointerMove(node, { pointerId: 9, clientX: 180, clientY: 140 })
    expect(where(node)).toEqual({ x: automatic.x + 80, y: automatic.y + 40 })
    fireEvent.pointerCancel(node, { pointerId: 9 })
    expect(where(node)).toEqual(automatic)
    expect(localStorage.getItem(key())).toBeNull()

    fireEvent.pointerDown(node, { button: 0, pointerId: 10, clientX: 100, clientY: 100 })
    fireEvent.pointerMove(node, { pointerId: 10, clientX: 180, clientY: 140 })
    fireEvent.pointerUp(node, { pointerId: 10 })
    fireEvent.click(node)
    const saved = parseTopologyPositions(localStorage.getItem(key()))['device:2']
    expect(saved).toEqual({ x: automatic.x + 92 + 80, y: automatic.y + 22 + 40 })
    expect(screen.queryByRole('dialog')).toBeNull()
  })

  // The tree draws its own focus ring while walked from the keyboard; a drag that follows (whose node stops the
  // pointer press from reaching the tree) still ends it.
  it('drops the keyboard focus ring when a drag starts after arrowing', async () => {
    render(<Topology userKey={account} controllerKey={controller} />)
    const tree = await screen.findByRole('tree')
    fireEvent.click(screen.getByRole('button', { name: 'Arrange layout' }))
    const node = item(/^Arrange Hall AP/)
    fireEvent.keyDown(node, { key: 'ArrowRight' })
    expect(tree.dataset.keyboard).toBe('true')
    fireEvent.pointerDown(node, { button: 0, pointerId: 11, clientX: 100, clientY: 100 })
    expect(tree.dataset.keyboard).toBeUndefined()
    fireEvent.pointerUp(node, { pointerId: 11 })
  })

  it('keeps arranging usable when storage is denied, and says the layout is not saved', async () => {
    const write = vi.spyOn(localStorage, 'setItem').mockImplementation(() => { throw new Error('denied') })
    try {
      render(<Topology userKey={account} controllerKey={controller} />)
      await screen.findByRole('tree')
      fireEvent.click(screen.getByRole('button', { name: 'Arrange layout' }))
      const automatic = where(item(/^Arrange Hall AP/))
      fireEvent.change(screen.getByLabelText('Node to arrange'), { target: { value: 'device:2' } })
      fireEvent.click(screen.getByRole('button', { name: 'Move selected node left' }))
      expect(where(item(/^Arrange Hall AP/))).toEqual({ x: automatic.x - 24, y: automatic.y })
      expect(screen.getByText(/This browser could not save the layout/)).toBeTruthy()
    } finally {
      write.mockRestore()
    }
  })

  it('accepts only sane saved coordinates, scoped by account, controller and mode', () => {
    expect(topologyLayoutKey()).toBeNull()
    expect(key()).not.toBe(topologyLayoutKey('8:reader', controller))
    expect(key()).not.toBe(topologyLayoutKey(account, 'different-site'))
    expect(key()).not.toBe(topologyLayoutKey(account, controller, 'history'))
    for (const raw of [null, 'bad JSON', '[]', 'null', '{"bad":{"x":-1,"y":5}}']) expect(parseTopologyPositions(raw)).toEqual({})
    expect(parseTopologyPositions(JSON.stringify({
      okay: { x: 300, y: 100, extra: 'discard' }, bad: { x: '300', y: 100 }, huge: { x: 300_000, y: 100 },
    }))).toEqual({ okay: { x: 300, y: 100 } })
  })
})
