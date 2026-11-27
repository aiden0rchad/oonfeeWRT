import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import type { TopologyEdge, TopologyLayout, TopologySnapshot } from '../lib/api'
import { readBrowserLayout } from './Topology.layout'

const api = {
  topology: vi.fn(),
  topologyHistory: vi.fn(),
  topologyLayout: vi.fn(),
  saveTopologyLayout: vi.fn(),
  setTopologyPin: vi.fn(),
  removeTopologyPin: vi.fn(),
  clients: vi.fn(),
  device: vi.fn(),
  deviceSeries: vi.fn(),
  wifiQuality: vi.fn(() => new Promise(() => {})),
  overhead: vi.fn(),
  stats: vi.fn(),
  lldpCapability: vi.fn(),
  changeLLDPCapability: vi.fn(),
}
class ApiError extends Error {
  constructor(public status: number, message: string, public body?: unknown) { super(message) }
}

vi.mock('../lib/api', () => ({ api, ApiError }))

const { Topology, detailText, topologyEdgesAt } = await import('./Topology')
const { live } = await import('../lib/live')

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
const layoutAt = (mode: TopologyLayout['mode'], revision: number, positions: TopologyLayout['positions'], by = ''): TopologyLayout =>
  ({ mode, revision, positions, updated_at: revision ? at : 0, updated_by: by })
const conflict = (layout: TopologyLayout) =>
  new ApiError(409, 'someone else saved the shared layout', { code: 'layout_changed', error: 'changed', layout })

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
  api.topologyLayout.mockImplementation((mode: TopologyLayout['mode']) => Promise.resolve(layoutAt(mode, 0, {})))
  // The server stores what it is sent and moves the revision on, as one shared layout per site.
  api.saveTopologyLayout.mockImplementation((mode: TopologyLayout['mode'], revision: number, positions: TopologyLayout['positions']) =>
    Promise.resolve(layoutAt(mode, revision + 1, positions, 'owner')))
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

describe('Topology layout shared per site', () => {
  const account = '7:owner'
  // The keys browsers kept their own arrangements under before layouts were shared; the controller slot was never
  // filled.
  const keyOf = (version: 1 | 2, user = account, mode = 'current') =>
    `oonfeewrt:topology-layout:v${version}:${JSON.stringify([window.location.origin, '', user, mode])}`
  const key = () => keyOf(2)
  const where = (node: HTMLElement) => ({ x: parseFloat(node.style.left), y: parseFloat(node.style.top) })
  // A node's style places its corner; the layout stores its centre.
  const centre = (corner: { x: number; y: number }) => ({ x: corner.x + 92, y: corner.y + 22 })
  const moved = 'The arrangement this browser had saved is now the shared layout: everyone on this site sees it.'
  // A browser's arrangement becomes the shared one only by the reader's choice.
  const choose = async () => fireEvent.click(await screen.findByRole('button', { name: 'Replace shared layout' }))

  it('saves keyboard moves one after another to the shared layout and resets it for everyone', async () => {
    render(<Topology userKey={account} />)
    await screen.findByRole('tree')
    await waitFor(() => expect(api.topologyLayout).toHaveBeenCalledWith('current'))
    const automatic = where(item(/^Hall AP/))
    fireEvent.click(screen.getByRole('button', { name: 'Arrange layout' }))
    fireEvent.keyDown(item(/^Arrange Hall AP/), { key: 'ArrowRight' })
    fireEvent.keyDown(item(/^Arrange Hall AP/), { key: 'ArrowLeft', shiftKey: true })
    expect(where(item(/^Arrange Hall AP/))).toEqual({ x: automatic.x + 18, y: automatic.y })
    await screen.findByText('Layout saved for everyone on this site.')
    // The second move waits for the first save and is made from the revision it returned: never a self-conflict.
    expect(api.saveTopologyLayout.mock.calls.map(([, revision]) => revision)).toEqual([0, 1])
    expect(api.saveTopologyLayout.mock.calls[1][2]['device:2']).toEqual(centre({ x: automatic.x + 18, y: automatic.y }))
    expect(localStorage.length).toBe(0)
    expect(api.device).not.toHaveBeenCalled()

    fireEvent.click(screen.getByRole('button', { name: 'Done arranging' }))
    fireEvent.click(screen.getByRole('button', { name: 'Reset shared layout' }))
    expect(where(item(/^Hall AP/))).toEqual(automatic)
    await screen.findByText('Automatic layout restored for everyone on this site.')
    expect(api.saveTopologyLayout).toHaveBeenLastCalledWith('current', 2, {})
  })

  it('draws the layout someone else saved, in every browser', async () => {
    api.topologyLayout.mockResolvedValue(layoutAt('current', 4, { 'device:2': { x: 900, y: 600 } }, 'bob'))
    render(<Topology />)
    await screen.findByRole('tree')
    await waitFor(() => expect(where(item(/^Hall AP/))).toEqual({ x: 900 - 92, y: 600 - 22 }))
    expect(screen.getByRole('button', { name: 'Reset shared layout' })).toHaveProperty('disabled', false)
  })

  it('refuses a move made over a layout someone saved since, and shows theirs instead', async () => {
    api.saveTopologyLayout.mockRejectedValueOnce(conflict(layoutAt('current', 2, { 'device:2': { x: 700, y: 500 } }, 'bob')))
    render(<Topology />)
    await screen.findByRole('tree')
    await waitFor(() => expect(api.topologyLayout).toHaveBeenCalled())
    fireEvent.click(screen.getByRole('button', { name: 'Arrange layout' }))
    fireEvent.keyDown(item(/^Arrange Hall AP/), { key: 'ArrowDown' })
    await screen.findByText(/^bob saved the shared layout at .+, after this map was read, and their layout is shown\. Make the move again/)
    expect(screen.getByText('Your move was not saved.')).toBeTruthy()
    expect(where(item(/^Arrange Hall AP/))).toEqual({ x: 700 - 92, y: 500 - 22 })
    // The next move is made from their revision.
    fireEvent.keyDown(item(/^Arrange Hall AP/), { key: 'ArrowRight' })
    await waitFor(() => expect(api.saveTopologyLayout).toHaveBeenLastCalledWith('current', 2, { 'device:2': { x: 724, y: 500 } }))
  })

  it('never sends a queued move from a revision someone else saved while its own save was being answered', async () => {
    let answer!: (layout: TopologyLayout) => void
    api.saveTopologyLayout.mockImplementationOnce(() => new Promise<TopologyLayout>((resolve) => { answer = resolve }))
    render(<Topology />)
    await screen.findByRole('tree')
    await waitFor(() => expect(api.topologyLayout).toHaveBeenCalled())
    fireEvent.click(screen.getByRole('button', { name: 'Arrange layout' }))
    fireEvent.keyDown(item(/^Arrange Hall AP/), { key: 'ArrowRight' })
    fireEvent.keyDown(item(/^Arrange Hall AP/), { key: 'ArrowRight' })
    // The first save, from revision 0, is not answered yet; the second move waits behind it. Meanwhile bob saves
    // revision 2, and a round trip through History reads it.
    const bob = layoutAt('current', 2, { 'device:3': { x: 400, y: 400 } }, 'bob')
    api.topologyLayout.mockImplementation((mode: TopologyLayout['mode']) => Promise.resolve(mode === 'current' ? bob : layoutAt(mode, 0, {})))
    api.saveTopologyLayout.mockImplementation((mode: TopologyLayout['mode'], revision: number, positions: TopologyLayout['positions']) =>
      revision === 2 ? Promise.resolve(layoutAt(mode, 3, positions, 'owner')) : Promise.reject(conflict(bob)))
    fireEvent.click(screen.getByRole('button', { name: 'History' }))
    await waitFor(() => expect(api.topologyLayout).toHaveBeenCalledWith('history'))
    fireEvent.click(screen.getByRole('button', { name: 'Current' }))
    await waitFor(() => expect(where(item(/^Hall AP/))).not.toEqual({ x: 0, y: 0 }))
    await act(async () => { await Promise.resolve() })
    // The first save's answer arrives late: revision 1. The queued move was drawn on it, so it goes from 1, and the
    // controller refuses it over bob's 2 rather than writing over his layout.
    await act(async () => answer(layoutAt('current', 1, { 'device:2': { x: 0, y: 0 } }, 'owner')))
    await screen.findByText(/^bob saved the shared layout at .+, after this map was read, and their layout is shown\./)
    expect(api.saveTopologyLayout.mock.calls.map(([, revision]) => revision)).toEqual([0, 1])
  })

  it("chains this browser's own saves: three moves go from revisions 0, 1 and 2, never conflicting with each other", async () => {
    const answers: ((layout: TopologyLayout) => void)[] = []
    api.saveTopologyLayout.mockImplementation(() => new Promise<TopologyLayout>((resolve) => { answers.push(resolve) }))
    render(<Topology />)
    await screen.findByRole('tree')
    await waitFor(() => expect(api.topologyLayout).toHaveBeenCalled())
    fireEvent.click(screen.getByRole('button', { name: 'Arrange layout' }))
    fireEvent.keyDown(item(/^Arrange Hall AP/), { key: 'ArrowRight' })
    fireEvent.keyDown(item(/^Arrange Hall AP/), { key: 'ArrowRight' })
    await act(async () => answers[0](layoutAt('current', 1, {}, 'owner')))
    await waitFor(() => expect(answers).toHaveLength(2))
    // The third move is made while the second is on its way, on the revision the first returned.
    fireEvent.keyDown(item(/^Arrange Hall AP/), { key: 'ArrowRight' })
    await act(async () => answers[1](layoutAt('current', 2, {}, 'owner')))
    await waitFor(() => expect(answers).toHaveLength(3))
    expect(api.saveTopologyLayout.mock.calls.map(([, revision]) => revision)).toEqual([0, 1, 2])
  })

  it('sends a drag from the revision it began on, so a layout read during it is refused rather than overwritten', async () => {
    api.topologyLayout.mockImplementation((mode: TopologyLayout['mode']) => Promise.resolve(layoutAt(mode, mode === 'current' ? 1 : 0, {}, 'owner')))
    render(<Topology />)
    await screen.findByRole('tree')
    await waitFor(() => expect(api.topologyLayout).toHaveBeenCalledWith('current'))
    // Back from History, the Current layout is read again; the read is slow, and the drag starts on revision 1.
    let arrive!: (layout: TopologyLayout) => void
    fireEvent.click(screen.getByRole('button', { name: 'History' }))
    await waitFor(() => expect(api.topologyLayout).toHaveBeenCalledWith('history'))
    api.topologyLayout.mockImplementationOnce(() => new Promise<TopologyLayout>((resolve) => { arrive = resolve }))
    fireEvent.click(screen.getByRole('button', { name: 'Current' }))
    await screen.findByRole('tree', { name: 'Network map' })
    fireEvent.click(screen.getByRole('button', { name: 'Arrange layout' }))
    const node = item(/^Arrange Hall AP/)
    fireEvent.pointerDown(node, { button: 0, pointerId: 11, clientX: 100, clientY: 100 })
    fireEvent.pointerMove(node, { pointerId: 11, clientX: 180, clientY: 140 })
    // bob's revision 2, which moved the same node, arrives mid-drag.
    const bob = layoutAt('current', 2, { 'device:2': { x: 700, y: 500 } }, 'bob')
    api.saveTopologyLayout.mockRejectedValueOnce(conflict(bob))
    await act(async () => arrive(bob))
    fireEvent.pointerUp(item(/^Arrange Hall AP/), { pointerId: 11 })
    await screen.findByText(/^bob saved the shared layout at .+, after this map was read, and their layout is shown\./)
    expect(api.saveTopologyLayout.mock.calls.map(([, revision]) => revision)).toEqual([1])
  })

  it("never makes this browser's arrangement the shared one unasked, and forgets the copy once it is", async () => {
    localStorage.setItem(key(), JSON.stringify({ 'device:2': { x: 640, y: 320 } }))
    const view = render(<Topology userKey={account} />)
    // Its key never named the controller, so it is offered even onto a layout nobody has saved.
    await screen.findByRole('group', { name: 'Information: Arrangement saved in this browser' })
    expect(api.saveTopologyLayout).not.toHaveBeenCalled()
    await choose()
    await screen.findByText(moved)
    expect(api.saveTopologyLayout).toHaveBeenCalledWith('current', 0, { 'device:2': { x: 640, y: 320 } })
    expect(localStorage.getItem(key())).toBeNull()
    view.unmount()
    api.topologyLayout.mockResolvedValue(layoutAt('current', 1, { 'device:2': { x: 640, y: 320 } }, 'owner'))
    render(<Topology userKey={account} />)
    await screen.findByRole('tree')
    await waitFor(() => expect(where(item(/^Hall AP/))).toEqual({ x: 640 - 92, y: 320 - 22 }))
    expect(api.saveTopologyLayout).toHaveBeenCalledTimes(1)
  })

  it("keeps this browser's arrangement when someone saved first, and lets the reader choose", async () => {
    localStorage.setItem(key(), JSON.stringify({ 'device:2': { x: 640, y: 320 } }))
    api.saveTopologyLayout.mockRejectedValueOnce(conflict(layoutAt('current', 1, { 'device:3': { x: 400, y: 400 } }, 'bob')))
    render(<Topology userKey={account} />)
    await choose()
    await screen.findByText(/^bob saved the shared layout at .+, after this map was read, and their layout is shown\. This browser keeps its arrangement/)
    expect(localStorage.getItem(key())).not.toBeNull()
    const notice = screen.getByRole('group', { name: 'Information: Arrangement saved in this browser' })
    fireEvent.click(within(notice).getByRole('button', { name: 'Replace shared layout' }))
    await screen.findByText(moved)
    expect(api.saveTopologyLayout).toHaveBeenLastCalledWith('current', 1, { 'device:2': { x: 640, y: 320 } })
    expect(localStorage.getItem(key())).toBeNull()
  })

  it('lets a viewer see the shared layout but not change it, and leaves their browser copy alone', async () => {
    localStorage.setItem(key(), JSON.stringify({ 'device:2': { x: 640, y: 320 } }))
    const reason = 'Your account is read-only. Arranging the shared map and pinning need an Operator, Admin or Owner.'
    render(<Topology userKey={account} editAccess={{ canWrite: false, reason }} />)
    await screen.findByRole('tree')
    await screen.findByRole('group', { name: 'Information: Arrangement saved in this browser' })
    expect(screen.getByRole('button', { name: 'Arrange layout' })).toHaveProperty('disabled', true)
    expect(api.saveTopologyLayout).not.toHaveBeenCalled()
    expect(localStorage.getItem(key())).not.toBeNull()
  })

  it('moves the placed nodes of an arrangement made for the old node sizes, and keeps what it could not move', async () => {
    localStorage.setItem(keyOf(1), JSON.stringify({
      'device:2': { x: 900, y: 600, unplaced: false },
      'device:4': { x: 40, y: 40, unplaced: true },
    }))
    render(<Topology userKey={account} />)
    await choose()
    await screen.findByText(`${moved} 1 entry could not be moved and stay in this browser.`)
    expect(api.saveTopologyLayout).toHaveBeenCalledWith('current', 0, { 'device:2': { x: 900, y: 600 } })
    expect(where(item(/^Hall AP/))).toEqual({ x: 900 - 92, y: 600 - 22 })
    // Only what could not be moved stays, so the moved node is never offered again.
    expect(JSON.parse(localStorage.getItem(keyOf(1))!)).toEqual({ 'device:4': { x: 40, y: 40, unplaced: true } })
    expect(readBrowserLayout(account)).toBeNull()
  })

  it("keeps this browser's copy when another tab changed it while it was being moved", async () => {
    localStorage.setItem(key(), JSON.stringify({ 'device:2': { x: 640, y: 320 } }))
    const newer = JSON.stringify({ 'device:2': { x: 200, y: 200 } })
    api.saveTopologyLayout.mockImplementationOnce((mode: TopologyLayout['mode'], revision: number, positions: TopologyLayout['positions']) => {
      localStorage.setItem(key(), newer)
      return Promise.resolve(layoutAt(mode, revision + 1, positions, 'owner'))
    })
    render(<Topology userKey={account} />)
    await choose()
    await screen.findByText(`${moved} This browser's copy changed in another tab meanwhile, so it was kept.`)
    expect(localStorage.getItem(key())).toBe(newer)
  })

  it('keeps the shared layout and the browser copy when the controller does not confirm a move-over, and says so once read', async () => {
    localStorage.setItem(key(), JSON.stringify({ 'device:2': { x: 640, y: 320 } }))
    api.saveTopologyLayout.mockRejectedValueOnce(new Error('network down'))
    api.topologyLayout.mockImplementationOnce((mode: TopologyLayout['mode']) => Promise.resolve(layoutAt(mode, 0, {})))
      .mockRejectedValueOnce(new Error('still down'))
    render(<Topology userKey={account} />)
    await choose()
    await screen.findByText(/^The controller did not confirm it \(network down\)\. The shared layout could not be read again either/)
    expect(localStorage.getItem(key())).not.toBeNull()
    // The map goes back to what the controller last confirmed: here, still nothing saved.
    await waitFor(() => expect(where(item(/^Hall AP/))).not.toEqual({ x: 640 - 92, y: 320 - 22 }))
    // A later read succeeds: the notice says the map shows the controller's layout now, not to refresh.
    fireEvent.click(screen.getByRole('button', { name: 'Refresh' }))
    await screen.findByText(/^The controller did not confirm it \(network down\)\. The map shows the shared layout as the controller has it now/)
    expect(api.saveTopologyLayout).toHaveBeenCalledTimes(1)
    await choose()
    await waitFor(() => expect(localStorage.getItem(key())).toBeNull())
    expect(api.saveTopologyLayout).toHaveBeenLastCalledWith('current', 0, { 'device:2': { x: 640, y: 320 } })
  })

  it('saves a finished drag, drops a cancelled one, and a drag never opens the panel', async () => {
    render(<Topology />)
    await screen.findByRole('tree')
    await waitFor(() => expect(api.topologyLayout).toHaveBeenCalled())
    fireEvent.click(screen.getByRole('button', { name: 'Arrange layout' }))
    const node = item(/^Arrange Hall AP/)
    const automatic = where(node)
    fireEvent.pointerDown(node, { button: 0, pointerId: 9, clientX: 100, clientY: 100 })
    fireEvent.pointerMove(node, { pointerId: 9, clientX: 180, clientY: 140 })
    expect(where(node)).toEqual({ x: automatic.x + 80, y: automatic.y + 40 })
    fireEvent.pointerCancel(node, { pointerId: 9 })
    expect(where(node)).toEqual(automatic)
    expect(api.saveTopologyLayout).not.toHaveBeenCalled()

    fireEvent.pointerDown(node, { button: 0, pointerId: 10, clientX: 100, clientY: 100 })
    fireEvent.pointerMove(node, { pointerId: 10, clientX: 180, clientY: 140 })
    fireEvent.pointerUp(node, { pointerId: 10 })
    fireEvent.click(node)
    expect(api.saveTopologyLayout.mock.calls[0][2]['device:2']).toEqual(centre({ x: automatic.x + 80, y: automatic.y + 40 }))
    expect(screen.queryByRole('dialog')).toBeNull()
    await screen.findByText('Layout saved for everyone on this site.')
  })

  // The tree draws its own focus ring while walked from the keyboard; a drag that follows (whose node stops the
  // pointer press from reaching the tree) still ends it.
  it('drops the keyboard focus ring when a drag starts after arrowing', async () => {
    render(<Topology />)
    const tree = await screen.findByRole('tree')
    await waitFor(() => expect(api.topologyLayout).toHaveBeenCalled())
    fireEvent.click(screen.getByRole('button', { name: 'Arrange layout' }))
    const node = item(/^Arrange Hall AP/)
    fireEvent.keyDown(node, { key: 'ArrowRight' })
    expect(tree.dataset.keyboard).toBe('true')
    fireEvent.pointerDown(node, { button: 0, pointerId: 11, clientX: 100, clientY: 100 })
    expect(tree.dataset.keyboard).toBeUndefined()
    fireEvent.pointerUp(node, { pointerId: 11 })
    await screen.findByText('Layout saved for everyone on this site.')
  })

  it('keeps arranging usable when a save fails, and says the layout is not saved', async () => {
    api.saveTopologyLayout.mockRejectedValueOnce(new ApiError(500, 'could not save the topology layout'))
    render(<Topology />)
    await screen.findByRole('tree')
    await waitFor(() => expect(api.topologyLayout).toHaveBeenCalled())
    fireEvent.click(screen.getByRole('button', { name: 'Arrange layout' }))
    const automatic = where(item(/^Arrange Hall AP/))
    fireEvent.change(screen.getByLabelText('Node to arrange'), { target: { value: 'device:2' } })
    fireEvent.click(screen.getByRole('button', { name: 'Move selected node left' }))
    expect(where(item(/^Arrange Hall AP/))).toEqual({ x: automatic.x - 24, y: automatic.y })
    await screen.findByText(/^The controller did not confirm it \(could not save the topology layout\)/)
    expect(screen.getByText('Your move may not have been saved.')).toBeTruthy()
  })

  it("reads a browser's old arrangement only with an account, scoped by account and mode, and only sane entries", () => {
    expect(readBrowserLayout()).toBeNull()
    localStorage.setItem(key(), JSON.stringify({
      okay: { x: 300, y: 100, extra: 'discard' }, bad: { x: '300', y: 100 }, huge: { x: 300_000, y: 100 }, 'a\nb': { x: 1, y: 1 },
    }))
    const found = readBrowserLayout(account)!
    expect(found.positions).toEqual({ okay: { x: 300, y: 100 } })
    expect(found.skipped).toBe(3)
    expect(readBrowserLayout('8:reader')).toBeNull()
    expect(readBrowserLayout(account, 'history')).toBeNull()
    for (const raw of ['bad JSON', '[]', 'null', '{"bad":{"x":-1,"y":5}}']) {
      localStorage.setItem(key(), raw)
      expect(readBrowserLayout(account)).toBeNull()
    }
  })
})

describe('Topology pins', () => {
  // The seeded contradiction: the gateway's bridge table places the office switch on Gateway lan1 (inferred), an
  // operator pinned it to Hall AP lan5. The server draws the pin alone and returns the FDB edge as contradicting.
  const fdb = current.edges.find((link) => link.id === 3)!
  const pinnedLink = edge(-11, 'device:2', 'device:3', 'lan5', 'unknown', 'pinned', {
    evidence: [{ kind: 'manual', source: 'operator_pin', detail: { pinned_by: 'alice', pin_id: 11 } }], last_seen: undefined,
  })
  const pinned: TopologySnapshot = {
    ...current,
    edges: [...current.edges.filter((link) => link.id !== 3), pinnedLink],
    pins: [{
      id: 11, child_id: 'device:3', parent_id: 'device:2', parent_port: 'lan5', created_at: at - 50_000, created_by: 'alice',
      state: 'contradicted', port_unverified: false, edge_id: -11, agreeing: [], contradicting: [fdb], stale: [], loop: [],
    }],
  }

  it('draws a pin as stated, never measured, says plainly that the routers disagree, and unpinning restores them', async () => {
    api.topology.mockResolvedValueOnce(pinned).mockResolvedValue(current)
    api.removeTopologyPin.mockResolvedValue({ removed: pinned.pins![0] })
    render(<Topology />)
    await screen.findByRole('tree')
    const link = document.querySelector('.topology-link[data-edges="-11"]')!
    expect(link.getAttribute('data-confidence')).toBe('pinned')
    expect(link.getAttribute('data-disputed')).toBe('true')
    expect(screen.getByText('pinned, disputed')).toBeTruthy()
    expect(document.querySelector('.topology-link[data-edges="3"]')).toBeNull()
    expect(item(/^Office switch/).getAttribute('aria-label')).toMatch(/linked to Hall AP, on lan5, pinned by operator, disputed by what the routers report/)
    expect(screen.getByText(/A pin disagrees/).closest('div')!.textContent)
      .toMatch(/Office switch is pinned to Hall AP lan5 by alice; the routers report Gateway lan1 \(inferred\)\./)
    expect(within(screen.getByRole('group', { name: 'Link evidence' })).getByText('Pinned by operator')).toBeTruthy()

    fireEvent.click(screen.getByText('pinned, disputed'))
    const panel = await screen.findByRole('dialog', { name: 'Office switch to Hall AP' })
    expect(within(panel).getByText('A different connection')).toBeTruthy()
    expect(within(panel).getByText('Gateway lan1 (inferred: bridge_fdb via brctl.showmacs)')).toBeTruthy()
    expect(within(panel).queryByText('Last seen')).toBeNull()
    fireEvent.click(within(panel).getByRole('button', { name: 'Remove pin' }))
    await screen.findByText('Pin removed: the map draws what the routers report for Office switch. No router was contacted.')
    expect(api.removeTopologyPin).toHaveBeenCalledWith(11, at - 50_000)
    await waitFor(() => expect(document.querySelector('.topology-link[data-edges="3"]')?.getAttribute('data-confidence')).toBe('inferred'))
    expect(screen.queryByText(/A pin disagrees/)).toBeNull()
  })

  it('announces an unpin only from a map read after it, never from a read begun before', async () => {
    let resolveEarlier!: (value: TopologySnapshot) => void
    api.topology
      .mockResolvedValueOnce(pinned)
      .mockReturnValueOnce(new Promise<TopologySnapshot>((resolve) => { resolveEarlier = resolve }))
      .mockResolvedValue(current)
    api.removeTopologyPin.mockResolvedValue({ removed: pinned.pins![0] })
    window.history.replaceState(null, '', '/topology?open=link:-11')
    render(<Topology />)
    const panel = await screen.findByRole('dialog', { name: 'Office switch to Hall AP' })
    // A refresh is in flight when the pin is removed; its answer, from before the removal, arrives last.
    fireEvent.click(screen.getByRole('button', { name: 'Refresh' }))
    fireEvent.click(within(panel).getByRole('button', { name: 'Remove pin' }))
    await screen.findByText('Pin removed: the map draws what the routers report for Office switch. No router was contacted.')
    expect(document.querySelector('.topology-link[data-edges="3"]')?.getAttribute('data-confidence')).toBe('inferred')
    resolveEarlier(pinned)
    await new Promise((resolve) => setTimeout(resolve, 0))
    expect(document.querySelector('.topology-link[data-edges="-11"]')).toBeNull()
    expect(screen.queryByText(/A pin disagrees/)).toBeNull()
  })

  it('puts no measured signal beside a pinned client, and counts it apart from reported clients', async () => {
    // The phone is associated with Hall AP (signal -57 dBm there); an operator pinned it to the gateway.
    const phoneAtAP = current.edges.find((link) => link.id === 4)!
    api.topology.mockResolvedValue({
      ...current,
      edges: [
        ...current.edges.filter((link) => link.id !== 4),
        edge(-12, 'device:1', phone, '', 'unknown', 'pinned', {
          evidence: [{ kind: 'manual', source: 'operator_pin', detail: { pin_id: 12 } }], last_seen: undefined,
        }),
      ],
      pins: [{
        id: 12, child_id: phone, parent_id: 'device:1', created_at: at, created_by: 'alice', state: 'contradicted',
        port_unverified: false, edge_id: -12, agreeing: [], contradicting: [phoneAtAP], stale: [], loop: [],
      }],
    })
    render(<Topology />)
    await screen.findByText(/A pin disagrees/)
    await waitFor(() => expect(api.clients).toHaveBeenCalled())
    expect(screen.queryByText('-57 dBm')).toBeNull()
    expect(item(/^Gateway/).getAttribute('aria-label')).toMatch(/1 pinned client/)
    expect(item(/^Hall AP/).getAttribute('aria-label')).toMatch(/2 clients/)
  })

  it('shows pins on the current map only, never in history', async () => {
    api.topology.mockResolvedValue(pinned)
    api.topologyHistory.mockResolvedValue(current)
    render(<Topology />)
    await screen.findByText(/A pin disagrees/)
    fireEvent.click(screen.getByRole('button', { name: 'History' }))
    await screen.findByRole('tree', { name: /^Network map at / })
    expect(screen.queryByText(/A pin disagrees/)).toBeNull()
    expect(document.querySelector('.topology-link[data-confidence="pinned"]')).toBeNull()
  })

  it("pins a client from its panel, and a viewer gets the reason instead of the form", async () => {
    const printerPin = { id: 12, child_id: 'client:02:00:00:00:00:04', parent_id: 'device:2', parent_port: 'lan4', created_at: at, created_by: 'owner' }
    api.setTopologyPin.mockResolvedValue({ pin: printerPin, changed: true })
    // The map read after the pin holds it.
    api.topology.mockResolvedValueOnce(current).mockResolvedValue({
      ...current,
      pins: [{ ...printerPin, state: 'unobserved', port_unverified: false, edge_id: -12, agreeing: [], contradicting: [], stale: [], loop: [] }],
    })
    window.history.replaceState(null, '', '/topology?open=client:02:00:00:00:00:04')
    const view = render(<Topology />)
    const panel = await screen.findByRole('dialog', { name: 'Printer' })
    fireEvent.change(within(panel).getByLabelText('Connects to'), { target: { value: 'device:2' } })
    fireEvent.change(within(panel).getByLabelText('Port (optional)'), { target: { value: ' lan4 ' } })
    fireEvent.click(within(panel).getByRole('button', { name: 'Pin here' }))
    await screen.findByText("Pinned: the map draws Printer under Hall AP lan4 as an operator's statement. No router was contacted.")
    expect(api.setTopologyPin).toHaveBeenCalledWith('client:02:00:00:00:00:04', 'device:2', 'lan4')
    await waitFor(() => expect(api.topology).toHaveBeenCalledTimes(2))
    view.unmount()

    const reason = 'Your account is read-only. Arranging the shared map and pinning need an Operator, Admin or Owner.'
    render(<Topology editAccess={{ canWrite: false, reason }} />)
    const readOnly = await screen.findByRole('dialog', { name: 'Printer' })
    expect(within(readOnly).queryByRole('button', { name: 'Pin here' })).toBeNull()
    expect(within(readOnly).getByText(reason)).toBeTruthy()
  })

  it('pins a device no router places from the list, without opening its polling panel', async () => {
    const watch = vi.spyOn(live, 'watch').mockImplementation(() => () => {})
    api.setTopologyPin.mockResolvedValue({ pin: { id: 13, child_id: 'device:4', parent_id: 'device:1', parent_port: 'lan4', created_at: at, created_by: 'owner' }, changed: true })
    render(<Topology />)
    await screen.findByRole('tree')
    fireEvent.click(screen.getByRole('button', { name: /^Not currently placed/ }))
    fireEvent.click(screen.getByRole('button', { name: 'Pin Garage AP' }))
    const panel = await screen.findByRole('dialog', { name: 'Garage AP' })
    fireEvent.change(within(panel).getByLabelText('Connects to'), { target: { value: 'device:1' } })
    fireEvent.change(within(panel).getByLabelText('Port (optional)'), { target: { value: 'lan4' } })
    fireEvent.click(within(panel).getByRole('button', { name: 'Pin here' }))
    await waitFor(() => expect(api.setTopologyPin).toHaveBeenCalledWith('device:4', 'device:1', 'lan4'))
    await waitFor(() => expect(api.topology).toHaveBeenCalledTimes(2))
    expect(watch).not.toHaveBeenCalled()
    expect(api.device).not.toHaveBeenCalled()
    watch.mockRestore()
  })

  it('pins a recorded client no router places, opened by the address, and closes for a client the controller lacks', async () => {
    const offMap = 'client:02:00:00:00:00:99'
    api.clients.mockImplementation(async (q?: { mac?: string }) => q?.mac === '02:00:00:00:00:99'
      ? { clients: [{ mac: '02:00:00:00:00:99', name: 'Garage camera' }], total: 1, limit: 5000, offset: 0 }
      : { clients: [], total: 0, limit: 5000, offset: 0 })
    api.setTopologyPin.mockResolvedValue({ pin: { id: 13, child_id: offMap, parent_id: 'device:2', parent_port: '', created_at: at, created_by: 'owner' }, changed: true })
    window.history.replaceState(null, '', `/topology?open=${encodeURIComponent(offMap)}`)
    const view = render(<Topology />)
    const panel = await screen.findByRole('dialog', { name: 'Garage camera' })
    expect(within(panel).getByText('Not currently placed')).toBeTruthy()
    expect(document.querySelector(`[data-map-id="${offMap}"]`)).toBeNull()
    fireEvent.change(within(panel).getByLabelText('Connects to'), { target: { value: 'device:2' } })
    fireEvent.click(within(panel).getByRole('button', { name: 'Pin here' }))
    await waitFor(() => expect(api.setTopologyPin).toHaveBeenCalledWith(offMap, 'device:2', ''))
    view.unmount()

    window.history.replaceState(null, '', `/topology?open=${encodeURIComponent('client:02:00:00:00:00:98')}`)
    render(<Topology />)
    await screen.findByRole('tree')
    await waitFor(() => expect(new URLSearchParams(window.location.search).get('open') ?? '').toBe(''))
    expect(screen.queryByRole('dialog')).toBeNull()
  })

  it('keeps a recorded client panel open through a failed lookup, and Retry opens the client', async () => {
    const offMap = 'client:02:00:00:00:00:99'
    let lookups = 0
    api.clients.mockImplementation(async (q?: { mac?: string }) => {
      if (q?.mac && lookups++ === 0) throw new Error('network down')
      return { clients: [{ mac: '02:00:00:00:00:99', name: 'Garage camera' }], total: 1, limit: 5000, offset: 0 }
    })
    window.history.replaceState(null, '', `/topology?open=${encodeURIComponent(offMap)}`)
    render(<Topology />)
    const waiting = await screen.findByRole('dialog', { name: '02:00:00:00:00:99' })
    const failure = await within(waiting).findByRole('alert')
    expect(failure.textContent).toContain('network down')
    expect(new URLSearchParams(window.location.search).get('open')).toBe(offMap)
    fireEvent.click(within(failure).getByRole('button', { name: 'Retry' }))
    await screen.findByRole('dialog', { name: 'Garage camera' })
  })
})

describe('Topology layout bounds', () => {
  it('refuses exactly what the controller refuses, on the cases both sides check', async () => {
    const { readFileSync } = await import('node:fs')
    const { topologyLayoutBytes, topologyLayoutProblem } = await import('./Topology.layout')
    // The suite runs from ui/, beside the Go module.
    const fixture = JSON.parse(readFileSync(`${process.cwd()}/../internal/store/testdata/topology_layout_bounds.json`, 'utf8')) as {
      cases: { name: string; count: number; char: string; times: number; pad?: number; x?: number; y?: number; valid: boolean; bytes: number }[]
    }
    for (const c of fixture.cases) {
      const positions: Record<string, { x: number; y: number }> = {}
      for (let i = 0; i < c.count; i++) {
        positions[c.char.repeat(c.times) + String(i).padStart(4, '0') + (i === 0 ? 'a'.repeat(c.pad ?? 0) : '')] = { x: c.x ?? 20_000, y: c.y ?? 20_000 }
      }
      expect({ name: c.name, valid: topologyLayoutProblem(positions) == null }).toEqual({ name: c.name, valid: c.valid })
      expect({ name: c.name, bytes: topologyLayoutBytes(positions) }).toEqual({ name: c.name, bytes: c.bytes })
    }
  })
})

describe('Topology tunnels', () => {
  const wgPeer = (device: number, key: string, endpoint: string) => ({ kind: 'wireguard_peer', source: 'wg.show', device_id: device,
    detail: { interface: 'wg0', public_key: key, endpoint, allowed_ips: ['10.44.0.2/32'], latest_handshake: 0 } })
  const tunnelled: TopologySnapshot = {
    ...current,
    tunnels: [
      { id: 'wg:1:wg0:AAAA', child_id: 'device:2', child_name: 'Hall AP', parent_id: 'device:1', parent_device_id: 1, parent_port: 'wg0',
        medium: 'tunnel', confidence: 'inferred', resolved: true, last_seen: at, ambiguities: [], evidence: [
          wgPeer(1, 'AAAAkey', '192.0.2.2:51820'),
          { kind: 'tunnel_endpoint_address', source: 'wg.show', device_id: 1, detail: { summary: "The peer's endpoint 192.0.2.2 is Hall AP's address on wan." } },
          { kind: 'tunnel_allowed_ip', source: 'wg.show', device_id: 1, detail: { summary: "The peer's allowed IP 10.44.0.2/32 is the address of Hall AP's WireGuard interface wg0." } },
        ] },
      { id: 'wg:1:wg0:BBBB', child_id: 'tunnel:1:wg0:BBBB', child_name: 'Unresolved peer', parent_id: 'device:1', parent_device_id: 1, parent_port: 'wg0',
        medium: 'tunnel', confidence: 'ambiguous', resolved: false, last_seen: at, reason: 'the peer has no endpoint yet',
        ambiguities: ['the far end of this tunnel is unresolved: the peer has no endpoint yet'], evidence: [wgPeer(1, 'BBBBkey', '')] },
      // A client folded into the clients group: the group is not the far end, so no route is drawn to it.
      { id: 'wg:1:wg0:CCCC', child_id: phone, child_name: 'Phone', parent_id: 'device:1', parent_device_id: 1, parent_port: 'wg0',
        medium: 'tunnel', confidence: 'inferred', resolved: true, last_seen: at, ambiguities: [], evidence: [wgPeer(1, 'CCCCkey', '192.0.2.4:51820')] },
    ],
    wireguard: [
      { device_id: 1, state: 'peers', read_at: at / 1000 },
      { device_id: 3, state: 'unavailable', reason: 'The router has no /usr/bin/wg, so WireGuard cannot be read.' },
    ],
  }

  it('draws a resolved tunnel apart from the tree, keeps an unresolved one a leaf, and never calls either measured', async () => {
    api.topology.mockResolvedValue(tunnelled)
    render(<Topology />)
    const tree = await screen.findByRole('tree', { name: 'Network map' })
    // The tree is the same: a tunnel is not a placement.
    expect(within(tree).getAllByRole('treeitem')).toHaveLength(6)
    const drawn = [...document.querySelectorAll('.topology-link')].flatMap((link) => link.getAttribute('data-edges')!.split(' '))
    expect(drawn.sort()).toEqual(['1', '2', '3', '4', '5', '6', '7'])
    // One route, to the resolved router peer, and one leaf for the unresolved peer. The phone is folded into its
    // group, so nothing is drawn to the group; its row is in the list.
    expect(document.querySelectorAll('.topology-tunnel:not([data-resolved="false"])')).toHaveLength(1)
    expect(document.querySelectorAll('.topology-tunnel[data-resolved="false"]')).toHaveLength(1)
    expect(document.querySelector('.topology-tunnel-label[data-resolved="false"]')!.textContent).toBe('wg0 · 1 unresolved')
    const list = screen.getByRole('region', { name: 'WireGuard tunnels' })
    expect(within(list).getByText('Hall AP')).toBeTruthy()
    expect(within(list).getByText('Phone')).toBeTruthy()
    expect(within(list).getByText('Far end unresolved')).toBeTruthy()
    expect(within(list).getByText(/no \/usr\/bin\/wg/)).toBeTruthy()
    expect(list.textContent).not.toMatch(/(?<!not )measured/i)

    fireEvent.click(within(list).getByRole('button', { name: /Far end unresolved/ }))
    const panel = await screen.findByRole('dialog', { name: 'Unresolved peer via Gateway wg0' })
    expect(within(panel).getByText(/Why unresolved:/).parentElement!.textContent).toContain('the peer has no endpoint yet')
    expect(within(panel).getByText('Far end not known')).toBeTruthy()
    expect(within(panel).getByText(/Not a measured connection/)).toBeTruthy()
  })

  it('says why a resolved tunnel is not drawn and expands the client group that hides its far end', async () => {
    api.topology.mockResolvedValue(tunnelled)
    render(<Topology />)
    const list = await screen.findByRole('region', { name: 'WireGuard tunnels' })
    fireEvent.click(within(list).getByRole('button', { name: /Phone/ }))
    const panel = await screen.findByRole('dialog', { name: 'Phone via Gateway wg0' })
    expect(panel.textContent).toContain('Not drawn on the map: Phone is inside a collapsed client group.')
    // Opened from the list, the arrows walk the list, not a map mark.
    expect(panel.textContent).not.toMatch(/peers on this mark/)
    fireEvent.click(within(panel).getByRole('button', { name: 'Expand client group' }))
    await waitFor(() => expect(document.querySelectorAll('.topology-tunnel:not([data-resolved="false"])')).toHaveLength(2))
    expect(screen.getByRole('dialog', { name: 'Phone via Gateway wg0' }).textContent).not.toMatch(/Not drawn on the map/)
  })

  it('opens a resolved tunnel with every clue, and shows no tunnel in history', async () => {
    api.topology.mockResolvedValue(tunnelled)
    api.topologyHistory.mockResolvedValue(current)
    render(<Topology />)
    const list = await screen.findByRole('region', { name: 'WireGuard tunnels' })
    fireEvent.click(within(list).getByRole('button', { name: /Hall AP/ }))
    const panel = await screen.findByRole('dialog', { name: 'Hall AP via Gateway wg0' })
    expect(within(panel).getByText("Endpoint is the far router's address")).toBeTruthy()
    expect(within(panel).getByText("Allowed IP is the far router's tunnel address")).toBeTruthy()
    expect(within(panel).getByText('Inferred from WireGuard state')).toBeTruthy()
    expect(panel.textContent).not.toMatch(/(?<!not a )measured/i)

    fireEvent.click(screen.getByRole('button', { name: 'History' }))
    await screen.findByRole('tree', { name: /^Network map at / })
    expect(screen.queryByRole('region', { name: 'WireGuard tunnels' })).toBeNull()
    expect(document.querySelector('.topology-tunnel')).toBeNull()
  })

  it('counts every router whose tunnels could not be read, never "0 peers" for them', async () => {
    api.topology.mockResolvedValue({ ...current, tunnels: [], wireguard: [
      { device_id: 1, state: 'unavailable', reason: 'The router has no /usr/bin/wg, so WireGuard cannot be read.' },
      { device_id: 2, state: 'unavailable', reason: 'The router refused the read.' },
    ] })
    const { unmount } = render(<Topology />)
    let list = await screen.findByRole('region', { name: 'WireGuard tunnels' })
    expect(list.textContent).toContain('Tunnels could not be read on any router')
    expect(list.textContent).not.toMatch(/0 peers/)
    unmount()

    // Peers read, but the endpoint and allowed-IP reads refused (the Phase 33 ACL): its peers are missing too.
    api.topology.mockResolvedValue({ ...current, tunnels: [], wireguard: [
      { device_id: 1, state: 'peers', read_at: 1, routes_reason: 'The router refused the endpoint reads.' },
      { device_id: 2, state: 'unavailable', reason: 'The router refused the read.' },
    ] })
    const second = render(<Topology />)
    list = await screen.findByRole('region', { name: 'WireGuard tunnels' })
    expect(list.textContent).toContain('Tunnels could not be read on any router')
    second.unmount()

    // One router read and empty, one failed: no "0 peers", and the section stays for a read still pending.
    api.topology.mockResolvedValue({ ...current, tunnels: [], wireguard: [
      { device_id: 1, state: 'no_peers', read_at: 1 },
      { device_id: 2, state: 'not_read' },
    ] })
    render(<Topology />)
    list = await screen.findByRole('region', { name: 'WireGuard tunnels' })
    expect(list.textContent).toContain('No peers found on the routers that could be read; tunnels could not be read on 1 router')
    expect(list.textContent).not.toMatch(/0 peers/)
  })
})
