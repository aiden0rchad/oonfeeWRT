import { beforeEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import type { CablingProposals, RackLayout, TopologyEdge, TopologySnapshot } from '../lib/api'

const api = {
  topology: vi.fn(),
  topologyHistory: vi.fn(),
  topologyLayout: vi.fn(),
  rack: vi.fn(),
  rackWithProposals: vi.fn(),
  saveRack: vi.fn(),
  removeRack: vi.fn(),
  clients: vi.fn(),
  device: vi.fn(() => new Promise(() => {})),
  deviceSeries: vi.fn(),
  wifiQuality: vi.fn(() => new Promise(() => {})),
}
class ApiError extends Error {
  constructor(public status: number, message: string, public body?: unknown) { super(message) }
}
vi.mock('../lib/api', () => ({ api, ApiError }))
const live = { watch: vi.fn(() => () => {}), on: vi.fn(() => () => {}) }
vi.mock('../lib/live', () => ({ live }))

const { Topology } = await import('./Topology')

const at = 1_787_100_000_000
const edge = (id: number, parent: string, child: string, port: string, confidence: TopologyEdge['confidence']): TopologyEdge => ({
  id, parent_id: parent, child_id: child, parent_port: port, medium: 'wired', confidence, valid_from: at - 100_000, last_seen: at,
  evidence: [{ kind: 'bridge_fdb', source: 'brctl.showmacs', device_id: 1, detail: {} }], ambiguities: confidence === 'ambiguous' ? ['also on lan9'] : [],
})
const snapshot: TopologySnapshot = {
  at, complete: true, truncated: false, gaps: [],
  nodes: [
    { id: 'synthetic:internet', kind: 'synthetic', name: 'Internet', synthetic: true },
    { id: 'device:1', kind: 'device', name: 'Gateway', device_id: 1, online: true, synthetic: false },
    { id: 'device:2', kind: 'device', name: 'Core switch', device_id: 2, online: true, synthetic: false },
    { id: 'device:3', kind: 'device', name: 'Annex switch', device_id: 3, online: true, synthetic: false },
    { id: 'device:4', kind: 'device', name: 'Hall AP', device_id: 4, online: true, synthetic: false },
    { id: 'client:02:00:00:00:00:01', kind: 'client', name: 'Laptop', mac: '02:00:00:00:00:01', online: true, synthetic: false },
  ],
  edges: [
    edge(1, 'synthetic:internet', 'device:1', 'wan', 'measured'),
    edge(2, 'device:1', 'device:2', 'lan1', 'measured'),
    edge(3, 'device:2', 'device:3', 'lan6', 'ambiguous'),
    edge(4, 'device:3', 'device:4', 'eth0.1', 'inferred'),
    edge(5, 'device:2', 'client:02:00:00:00:00:01', 'lan3', 'measured'),
  ],
}
const stored: RackLayout = {
  revision: 2, updated_at: at - 3_600_000, updated_by: 'alice',
  rack: { name: 'Studio rack', height_u: 12, slots: [
    { node_id: 'device:1', label: 'Gateway', position_u: 11, height_u: 1 },
    { node_id: 'device:2', label: 'Core switch', position_u: 8, height_u: 2 },
    { node_id: 'device:3', label: 'Annex switch', position_u: 6, height_u: 1 },
    { node_id: 'device:9', label: 'Patch switch', position_u: 2, height_u: 1 },
  ] },
}
const empty: RackLayout = { revision: 0, rack: null, updated_at: 0, updated_by: '' }

beforeEach(() => {
  vi.resetAllMocks()
  window.history.replaceState(null, '', '/topology?view=rack')
  api.topology.mockResolvedValue(snapshot)
  api.topologyLayout.mockImplementation((mode: string) => Promise.resolve({ mode, revision: 0, positions: {}, updated_at: 0, updated_by: '' }))
  api.clients.mockResolvedValue({ clients: [], total: 0, limit: 5000, offset: 0 })
  api.device.mockReturnValue(new Promise(() => {}))
  api.wifiQuality.mockReturnValue(new Promise(() => {}))
  live.watch.mockReturnValue(() => {})
  live.on.mockReturnValue(() => {})
})

describe('Rack drawing', () => {
  it('draws entered slots as entered, links between racked devices in their own style, and lists the rest', async () => {
    api.rack.mockResolvedValue(stored)
    render(<Topology />)
    await screen.findByRole('heading', { name: /Rack: Studio rack/ })
    expect(screen.getByText(/Every position and height here was typed in\. Last saved by alice/)).toBeTruthy()
    expect(screen.getByText(/cannot detect where a device sits/)).toBeTruthy()
    // Only links with both ends in the rack are drawn, each keeping its confidence; the inferred one leaves the rack.
    const drawn = [...document.querySelectorAll('.rack-link')].map((link) => [link.getAttribute('data-edges'), link.getAttribute('data-confidence')])
    expect(drawn).toEqual([['2', 'measured'], ['3', 'ambiguous']])
    const inside = screen.getByRole('region', { name: /Links in the rack/ })
    expect(within(inside).getAllByRole('button').map((row) => row.textContent)).toEqual([
      expect.stringMatching(/^Core switch to Gateway lan1.*Measured/),
      expect.stringMatching(/^Annex switch to Core switch lan6.*Ambiguous/),
    ])
    const leaving = screen.getByRole('region', { name: /Links leaving the rack/ })
    expect(within(leaving).getAllByRole('button').map((row) => row.textContent)).toEqual([
      expect.stringMatching(/^Gateway to Internet wan · Internet is outside the rack.*Measured/),
      expect.stringMatching(/^Hall AP to Annex switch eth0\.1 · Hall AP is outside the rack.*Inferred/),
    ])
    expect(screen.queryByText(/Laptop/)).toBeNull()
    // The removed device keeps its slot and name, with no link.
    expect(screen.getByText(/One slot holds a device that is no longer adopted: Patch switch \(U2\)/)).toBeTruthy()
    expect(document.querySelector('.rack-slot[data-removed="true"]')!.textContent).toMatch(/Patch switch · no longer adopted/)
    // Every slot is reachable by keyboard as text, entered spans included; the removed device's slot is not a button.
    const slots = screen.getByRole('region', { name: /Slots as entered/ })
    expect(within(slots).getAllByRole('listitem').map((row) => row.textContent)).toEqual([
      'GatewayU11 · entered, 1 U', 'Core switchU8–9 · entered, 2 U', 'Annex switchU6 · entered, 1 U', 'Patch switch · no longer adoptedU2 · entered, 1 U',
    ])
    expect(within(slots).getAllByRole('button')).toHaveLength(3)
    fireEvent.click(within(inside).getAllByRole('button')[1])
    expect(await screen.findByRole('dialog', { name: 'Annex switch to Core switch' })).toBeTruthy()
    expect(document.querySelector('.rack-link[data-edges="3"]')!.getAttribute('data-highlighted')).toBe('true')
    expect(api.saveRack).not.toHaveBeenCalled()
  })

  it('opens a racked device panel without subscribing, so no poll rate is raised', async () => {
    api.rack.mockResolvedValue(stored)
    render(<Topology />)
    const slots = await screen.findByRole('region', { name: /Slots as entered/ })
    fireEvent.click(within(slots).getAllByRole('button')[1])
    // The device panel has mounted (it reads the stored detail), without a live subscription.
    await waitFor(() => expect(api.device).toHaveBeenCalledWith(2))
    expect(live.watch).not.toHaveBeenCalled()
  })

  it('shows a saved rack even when the map has no node left', async () => {
    api.topology.mockResolvedValue({ ...snapshot, nodes: [], edges: [] })
    api.rack.mockResolvedValue(stored)
    render(<Topology />)
    await screen.findByRole('heading', { name: /Rack: Studio rack/ })
    expect(document.querySelectorAll('.rack-slot[data-removed="true"]')).toHaveLength(4)
    expect(screen.getByRole('button', { name: 'Edit rack' })).toHaveProperty('disabled', false)
    expect(screen.queryByText('No devices adopted yet.')).toBeNull()
  })

  it('says no rack is entered, and keeps the editor from a read-only account with the reason', async () => {
    api.rack.mockResolvedValue(empty)
    render(<Topology editAccess={{ canWrite: false, reason: 'Your account is read-only.' }} />)
    expect(await screen.findByText('No rack has been entered for this site.')).toBeTruthy()
    const enter = screen.getByRole('button', { name: 'Enter a rack' })
    expect(enter).toHaveProperty('disabled', true)
    expect(enter.getAttribute('aria-describedby')).toBeTruthy()
    expect(document.getElementById(enter.getAttribute('aria-describedby')!)!.textContent).toBe('Your account is read-only.')
  })

  it('refuses an overlapping slot before sending anything, then saves the fixed rack without labels', async () => {
    api.rack.mockResolvedValue(empty)
    api.saveRack.mockImplementation((revision: number, name: string, height_u: number, slots: Array<{ node_id: string; position_u: number; height_u: number }>) =>
      Promise.resolve({ changed: true, layout: { revision: revision + 1, updated_at: at, updated_by: 'owner',
        rack: { name, height_u, slots: slots.map((slot) => ({ ...slot, label: slot.node_id })) } } }))
    render(<Topology />)
    fireEvent.click(await screen.findByRole('button', { name: 'Enter a rack' }))
    // Just opened, nothing typed: nothing is called wrong yet.
    expect(document.querySelector('[aria-invalid="true"]')).toBeNull()
    expect(screen.queryByText(/cannot be saved yet/)).toBeNull()
    fireEvent.change(screen.getByRole('textbox', { name: 'Rack name' }), { target: { value: 'Studio rack' } })
    fireEvent.change(screen.getByRole('textbox', { name: 'Rack height (U)' }), { target: { value: '12' } })
    fireEvent.click(screen.getByRole('button', { name: 'Add a device' }))
    fireEvent.click(screen.getByRole('button', { name: 'Add a device' }))
    // A new row's place is blank, never guessed: the operator types it.
    expect((screen.getByRole('textbox', { name: 'Bottom U of Core switch' }) as HTMLInputElement).value).toBe('')
    expect((screen.getByRole('textbox', { name: 'Slot height in U of Core switch' }) as HTMLInputElement).value).toBe('')
    // Add moves focus to the new row's device choice, not left on the button below it.
    expect(document.activeElement).toBe(document.querySelector('.rack-slot-row:last-child select'))
    fireEvent.change(screen.getByRole('textbox', { name: 'Bottom U of Annex switch' }), { target: { value: '1' } })
    fireEvent.change(screen.getByRole('textbox', { name: 'Slot height in U of Annex switch' }), { target: { value: '1' } })
    fireEvent.change(screen.getByRole('textbox', { name: 'Bottom U of Core switch' }), { target: { value: '1' } })
    fireEvent.change(screen.getByRole('textbox', { name: 'Slot height in U of Core switch' }), { target: { value: '2' } })
    // The overlap is written beside the fields it is about, which point to it.
    const coreBottom = screen.getByRole('textbox', { name: 'Bottom U of Core switch' })
    expect(coreBottom.getAttribute('aria-invalid')).toBe('true')
    expect(document.getElementById(coreBottom.getAttribute('aria-describedby')!)!.textContent).toMatch(/Core switch at U1–2 overlaps Annex switch at U1/)
    const save = screen.getByRole('button', { name: 'Save rack' })
    fireEvent.submit(save.closest('form')!)
    expect(api.saveRack).not.toHaveBeenCalled()
    expect(document.querySelectorAll('.rack-slot[data-problem="true"]')).toHaveLength(2)

    fireEvent.change(screen.getByRole('textbox', { name: 'Bottom U of Core switch' }), { target: { value: '3' } })
    expect(screen.queryByText(/cannot be saved yet/)).toBeNull()
    fireEvent.click(save)
    await waitFor(() => expect(api.saveRack).toHaveBeenCalledWith(0, 'Studio rack', 12, [
      { node_id: 'device:3', position_u: 1, height_u: 1 }, { node_id: 'device:2', position_u: 3, height_u: 2 },
    ]))
    expect(await screen.findByText('Rack saved. Everyone on this site now sees this rack.')).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Save rack' })).toBeNull()
  })

  it('keeps the form after someone else saved first and saves over their revision only when asked again', async () => {
    api.rack.mockResolvedValue(stored)
    const theirs: RackLayout = { ...stored, revision: 3, updated_by: 'bob', rack: { ...stored.rack!, name: 'Bob rack' } }
    api.saveRack.mockRejectedValueOnce(new ApiError(409, 'changed', { code: 'rack_changed', error: 'changed', layout: theirs }))
    api.saveRack.mockResolvedValueOnce({ changed: true, layout: { ...stored, revision: 4, rack: { ...stored.rack!, name: 'Mine' } } })
    render(<Topology />)
    fireEvent.click(await screen.findByRole('button', { name: 'Edit rack' }))
    fireEvent.change(screen.getByRole('textbox', { name: 'Rack name' }), { target: { value: 'Mine' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save rack' }))
    expect(await screen.findByText(/bob changed the rack after you opened it; nothing was saved/)).toBeTruthy()
    expect((screen.getByRole('textbox', { name: 'Rack name' }) as HTMLInputElement).value).toBe('Mine')
    fireEvent.click(screen.getByRole('button', { name: 'Save rack' }))
    await waitFor(() => expect(api.saveRack).toHaveBeenLastCalledWith(3, 'Mine', 12, expect.any(Array)))
    // The removed device's slot is kept as it was, never re-labelled by the client.
    expect(api.saveRack.mock.lastCall![3]).toContainEqual({ node_id: 'device:9', position_u: 2, height_u: 1 })
  })

  it('locks the form while a save is pending and, when the answer is lost, reads the rack again before saying it saved', async () => {
    api.rack.mockResolvedValueOnce(stored)
    let fail: (err: unknown) => void = () => {}
    api.saveRack.mockReturnValueOnce(new Promise((_, reject) => { fail = reject }))
    render(<Topology />)
    fireEvent.click(await screen.findByRole('button', { name: 'Edit rack' }))
    fireEvent.change(screen.getByRole('textbox', { name: 'Rack name' }), { target: { value: 'Mine' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save rack' }))
    await waitFor(() => expect(api.saveRack).toHaveBeenCalled())
    expect(screen.getByRole('textbox', { name: 'Rack name' })).toHaveProperty('disabled', true)
    expect(screen.getByRole('textbox', { name: 'Bottom U of Gateway' })).toHaveProperty('disabled', true)
    api.rack.mockResolvedValueOnce({ ...stored, revision: 3, updated_by: 'owner', rack: { ...stored.rack!, name: 'Mine' } })
    fail(new TypeError('Failed to fetch'))
    expect(await screen.findByText(/did not answer, but reading the rack again shows it saved/)).toBeTruthy()
    expect(screen.getByRole('heading', { name: /Rack: Mine/ })).toBeTruthy()
  })

  it('keeps the form when a lost answer turns out not to have saved', async () => {
    api.rack.mockResolvedValue(stored)
    api.saveRack.mockRejectedValueOnce(new TypeError('Failed to fetch'))
    render(<Topology />)
    fireEvent.click(await screen.findByRole('button', { name: 'Edit rack' }))
    fireEvent.change(screen.getByRole('textbox', { name: 'Rack name' }), { target: { value: 'Mine' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save rack' }))
    expect(await screen.findByText(/reading the rack again shows it was not saved/)).toBeTruthy()
    expect((screen.getByRole('textbox', { name: 'Rack name' }) as HTMLInputElement).value).toBe('Mine')
    expect(screen.getByRole('textbox', { name: 'Rack name' })).toHaveProperty('disabled', false)
  })

  it('decides a lost answer from the newest rack known, not an older read-back, and treats a 504 as lost', async () => {
    api.rack.mockResolvedValue(stored)
    let fail: (err: unknown) => void = () => {}
    api.saveRack.mockReturnValueOnce(new Promise((_, reject) => { fail = reject }))
    render(<Topology />)
    fireEvent.click(await screen.findByRole('button', { name: 'Edit rack' }))
    fireEvent.change(screen.getByRole('textbox', { name: 'Rack name' }), { target: { value: 'Mine' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save rack' }))
    await waitFor(() => expect(api.saveRack).toHaveBeenCalled())
    // A Refresh reads Bob's revision 4; the read-back after the 504 then returns the older revision 3, which is ours.
    api.rack.mockResolvedValueOnce({ ...stored, revision: 4, updated_by: 'bob', rack: { ...stored.rack!, name: 'Bob rack' } })
    fireEvent.click(screen.getByRole('button', { name: 'Refresh' }))
    await screen.findByRole('heading', { name: /Rack: Bob rack/ })
    api.rack.mockResolvedValueOnce({ ...stored, revision: 3, updated_by: 'owner', rack: { ...stored.rack!, name: 'Mine' } })
    fail(new ApiError(504, 'Gateway Timeout'))
    expect(await screen.findByText(/saved rack is now one by bob that is not yours/)).toBeTruthy()
    expect((screen.getByRole('textbox', { name: 'Rack name' }) as HTMLInputElement).value).toBe('Mine')
  })

  it('moves focus to Keep it when removal is asked, and back to Remove rack… when it is kept', async () => {
    api.rack.mockResolvedValue(stored)
    render(<Topology />)
    fireEvent.click(await screen.findByRole('button', { name: 'Edit rack' }))
    fireEvent.click(screen.getByRole('button', { name: 'Remove rack…' }))
    await waitFor(() => expect(document.activeElement?.textContent).toBe('Keep it'))
    fireEvent.click(screen.getByRole('button', { name: 'Keep it' }))
    await waitFor(() => expect(document.activeElement?.textContent).toBe('Remove rack…'))
  })

  it('labels both ends on a 1 U device and returns focus to the rack row a link panel was opened from', async () => {
    api.rack.mockResolvedValue({ ...stored, rack: { ...stored.rack!, slots: [...stored.rack!.slots, { node_id: 'device:4', label: 'Hall AP', position_u: 4, height_u: 1 }] } })
    render(<Topology />)
    await screen.findByRole('heading', { name: /Rack: Studio rack/ })
    // Annex has two ends in 1 U: its parent-side port is drawn, not left to the list alone.
    expect(document.querySelector('.rack-link[data-edges="4"] .rack-port')?.textContent).toBe('eth0.1')
    const inside = screen.getByRole('region', { name: /Links in the rack/ })
    const row = within(inside).getAllByRole('button')[0]
    fireEvent.click(row)
    const dialog = await screen.findByRole('dialog')
    fireEvent.keyDown(dialog, { key: 'Escape' })
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    await waitFor(() => expect(document.activeElement?.getAttribute('data-rack-link')).toBe(row.getAttribute('data-rack-link')))
  })
})

describe('Check cables', () => {
  const view = (over: Partial<CablingProposals>): CablingProposals => ({
    at, valid_until: at + 300_000, moves: [], left_out: [], not_considered: [], checked: 0, checked_edges: [], incomplete: [], ...over,
  })
  const fault = { edge_id: 2, child_id: 'device:2', parent_id: 'device:1', port: 'lan1', reasons: ['lan1 negotiated half duplex at the last read.'],
    why: 'vlans_unknown' as const, detail: 'br-lan has VLAN filtering on and no entry for lan1.' }
  const move = { id: 'move:2', edge_id: 2, child_id: 'device:2', parent_id: 'device:1', parent_device_id: 1, from_port: 'lan1', to_port: 'lan4',
    reasons: ['lan1 negotiated half duplex at the last read.'], port_read_at: at / 1000, to_port_read_at: at / 1000,
    vlans: { known: true, bridge: 'br-lan', unfiltered: false, members: [{ id: 1, tagged: false }, { id: 20, tagged: true }], pvid: 1 } }
  // A check that saw every link in the stored rack: measured edge 2 judged, ambiguous edge 3 not.
  const judged = { checked: 1, checked_edges: [2], not_considered: [
    { edge_id: 3, child_id: 'device:3', parent_id: 'device:2', port: 'lan6', confidence: 'ambiguous', why: 'ambiguous' as const }] }

  it('is off when the rack opens: nothing is asked for or shown until it is turned on, and turning it off removes it all', async () => {
    api.rack.mockResolvedValue(stored)
    api.rackWithProposals.mockResolvedValue({ ...stored, proposals: view({ ...judged, left_out: [fault] }) })
    render(<Topology />)
    await screen.findByRole('heading', { name: /Rack: Studio rack/ })
    const toggle = screen.getByRole('button', { name: 'Check cables' })
    expect(toggle.getAttribute('aria-pressed')).toBe('false')
    expect(api.rackWithProposals).not.toHaveBeenCalled()
    expect(document.querySelector('.rack-proposals')).toBeNull()

    fireEvent.click(toggle)
    const section = await screen.findByRole('region', { name: /Check cables/ })
    await within(section).findByText('lan1 negotiated half duplex at the last read.')
    expect(toggle.getAttribute('aria-pressed')).toBe('true')
    // No move: nothing is added to the drawing, and the fault says why, with the controller's own detail.
    expect(document.querySelector('.rack-svg .rack-proposal, .rack-svg [data-proposal]')).toBeNull()
    expect(within(section).getByText(/cannot be shown to match another port\u2019s\. br-lan has VLAN filtering on/)).toBeTruthy()
    expect(within(section).getByText('Ambiguous: never judged')).toBeTruthy()

    fireEvent.click(toggle)
    await waitFor(() => expect(document.querySelector('.rack-proposals')).toBeNull())
    expect(toggle.getAttribute('aria-pressed')).toBe('false')
  })

  // Room for the move's ends beside the observed ends, which stay where they are: the Gateway at 3 U, the Core switch
  // at 3 U, in a 14 U rack.
  const roomy: RackLayout = { ...stored, rack: { ...stored.rack!, height_u: 14, slots: stored.rack!.slots.map((slot) =>
    slot.node_id === 'device:1' ? { ...slot, height_u: 3 } : slot.node_id === 'device:2' ? { ...slot, height_u: 3 } : slot) } }

  it('draws a suggested move apart from the observed link, never in its style, and drops it with the check', async () => {
    api.rack.mockResolvedValue(roomy)
    api.rackWithProposals.mockResolvedValue({ ...roomy, proposals: view({ ...judged, moves: [move] }) })
    render(<Topology />)
    await screen.findByRole('heading', { name: /Rack: Studio rack/ })
    const toggle = screen.getByRole('button', { name: 'Check cables' })
    fireEvent.click(toggle)
    const section = await screen.findByRole('region', { name: /Check cables/ })
    await within(section).findByText(/VLAN 1 untagged, VLAN 20 tagged, PVID 1 in br-lan \(configured, not observed\)/)
    const drawn = document.querySelector('.rack-svg [data-proposal="move:2"]')!
    expect(drawn.classList.contains('topology-link')).toBe(false)
    expect(drawn.querySelector('.topology-link-line')).toBeNull()
    expect(drawn.querySelector('.rack-proposal-port')!.textContent).toBe('suggested: lan4')
    // The measured cable is still drawn as measured, in its own lane.
    expect(document.querySelector('.rack-link[data-edges="2"]')!.getAttribute('data-confidence')).toBe('measured')
    expect(screen.getByText(/Suggested move: advice, not an observed link/)).toBeTruthy()
    fireEvent.click(toggle)
    await waitFor(() => expect(document.querySelector('[data-proposal]')).toBeNull())
  })

  it('lists a move whose halo would run alongside an observed line, rather than erase a stretch of it', async () => {
    // The Core switch at 1 U with twelve link ends cannot label them, so they sit a few pixels apart: the move's end
    // there would lie beside the observed cable to the Gateway, and its halo would wipe that cable's leg.
    const extra = Array.from({ length: 10 }, (_, index) => edge(20 + index, 'device:2', 'device:3', `lan1${index}`, 'measured'))
    api.topology.mockResolvedValue({ ...snapshot, edges: [...snapshot.edges, ...extra] })
    api.rack.mockResolvedValue({ ...stored, rack: { ...stored.rack!, slots: stored.rack!.slots.map((slot) =>
      slot.node_id === 'device:2' ? { ...slot, height_u: 1 } : slot) } })
    api.rackWithProposals.mockResolvedValue({ ...stored, proposals: view({ ...judged, moves: [move],
      checked: 11, checked_edges: [2, ...extra.map((item) => Number(item.id))] }) })
    render(<Topology />)
    await screen.findByRole('heading', { name: /Rack: Studio rack/ })
    fireEvent.click(screen.getByRole('button', { name: 'Check cables' }))
    await screen.findByText(/One suggested move is not drawn here/)
    expect(document.querySelector('.rack-svg [data-proposal]')).toBeNull()
    expect(document.querySelector('.rack-link[data-edges="2"]')).toBeTruthy()
  })

  it('takes room for a move once, when it is first drawn, and gives it back when the check is turned off', async () => {
    // The 1 U Gateway holds one labelled end in a 28 px U; the move's second end there needs a taller U.
    api.rack.mockResolvedValue(stored)
    api.rackWithProposals.mockResolvedValue({ ...stored, proposals: view({ ...judged, moves: [move] }) })
    render(<Topology />)
    await screen.findByRole('heading', { name: /Rack: Studio rack/ })
    const before = document.querySelector('.rack-svg')!.getAttribute('height')
    const toggle = screen.getByRole('button', { name: 'Check cables' })
    fireEvent.click(toggle)
    await waitFor(() => expect(document.querySelector('.rack-svg g[data-proposal]')).not.toBeNull())
    expect(Number(document.querySelector('.rack-svg')!.getAttribute('height'))).toBeGreaterThan(Number(before))
    fireEvent.click(toggle)
    await waitFor(() => expect(document.querySelector('.rack-svg')!.getAttribute('height')).toBe(before))
  })

  it('withholds a clean verdict on a cable whose port the map shows shared with a second peer', async () => {
    // The accepted map already draws a second measured peer on the Gateway's lan1, outside the rack; the check read
    // one. Its "No port fault" is not shown beside that map.
    api.topology.mockResolvedValue({ ...snapshot, edges: [...snapshot.edges, edge(40, 'device:1', 'device:4', 'lan1', 'measured')] })
    api.rack.mockResolvedValue(stored)
    api.rackWithProposals.mockResolvedValue({ ...stored, proposals: view(judged) })
    render(<Topology />)
    await screen.findByRole('heading', { name: /Rack: Studio rack/ })
    fireEvent.click(screen.getByRole('button', { name: 'Check cables' }))
    await screen.findByText(/The map has changed since the last check \(1 link differ/)
    expect(screen.queryByText(/^No port fault: /)).toBeNull()
  })

  it('withholds a cached verdict once a new map arrives, until the check asked with it answers', async () => {
    api.rack.mockResolvedValue(stored)
    api.rackWithProposals.mockResolvedValue({ ...stored, proposals: view(judged) })
    render(<Topology />)
    await screen.findByRole('heading', { name: /Rack: Studio rack/ })
    fireEvent.click(screen.getByRole('button', { name: 'Check cables' }))
    expect(await screen.findAllByText(/^No port fault: /)).not.toHaveLength(0)
    // A new snapshot whose only change is a second measured peer on the judged port, outside the rack.
    api.topology.mockResolvedValue({ ...snapshot, at: at + 60_000, edges: [...snapshot.edges, edge(40, 'device:1', 'device:4', 'lan1', 'measured')] })
    api.rackWithProposals.mockReturnValue(new Promise(() => {}))
    fireEvent.click(screen.getByRole('button', { name: 'Refresh' }))
    await screen.findByText('Rechecking against the latest readings…')
    expect(screen.queryByText(/^No port fault: /)).toBeNull()
  })

  it('withholds a move once the map no longer draws its cable as measured', async () => {
    api.rack.mockResolvedValue(stored)
    api.topology.mockResolvedValue({ ...snapshot, edges: snapshot.edges.map((e) => e.id === 2 ? { ...e, confidence: 'inferred' as const } : e) })
    api.rackWithProposals.mockResolvedValue({ ...stored, proposals: view({ ...judged, moves: [move] }) })
    render(<Topology />)
    await screen.findByRole('heading', { name: /Rack: Studio rack/ })
    fireEvent.click(screen.getByRole('button', { name: 'Check cables' }))
    await screen.findByText(/The map has changed since the last check/)
    expect(document.querySelector('[data-proposal]')).toBeNull()
  })

  it('withholds a move once the map gains a link the controller would refuse it for', async () => {
    const base = snapshot.edges[0]
    const wired = { ...base, confidence: 'measured' as const, medium: 'wired' as const, ambiguities: [] }
    for (const extra of [
      // A current link on the destination port, an Internet uplink by its child included.
      { ...base, id: 90, child_id: 'device:99', parent_id: move.parent_id, parent_port: move.to_port },
      { ...base, id: 91, child_id: move.parent_id, parent_id: 'synthetic:internet', parent_port: move.to_port, medium: 'uplink' as const },
      // A wired link on the parent on a port the map could not name: it may be the destination.
      { ...wired, id: 92, child_id: 'device:98', parent_id: move.parent_id, parent_port: undefined },
      // A second measured peer on the faulty cable's port: that cable may not be direct.
      { ...wired, id: 93, child_id: 'device:97', parent_id: move.parent_id, parent_port: move.from_port },
    ]) {
      api.rack.mockResolvedValue(stored)
      api.topology.mockResolvedValue({ ...snapshot, edges: [...snapshot.edges, extra] })
      api.rackWithProposals.mockResolvedValue({ ...stored, proposals: view({ ...judged, moves: [move] }) })
      const { unmount } = render(<Topology />)
      await screen.findByRole('heading', { name: /Rack: Studio rack/ })
      fireEvent.click(screen.getByRole('button', { name: 'Check cables' }))
      await screen.findByText(/The map has changed since the last check/)
      expect(document.querySelector('[data-proposal]')).toBeNull()
      unmount()
    }
  })

  it('keeps a move beside links the controller does not count against it', async () => {
    const base = snapshot.edges[0]
    const wired = { ...base, confidence: 'measured' as const, medium: 'wired' as const, ambiguities: [] }
    for (const extra of [
      // A pin that names no port: an operator's statement, not an observed link on an unnamed port.
      { ...wired, id: 94, child_id: 'device:96', parent_id: move.parent_id, parent_port: undefined, confidence: 'pinned' as const },
      // A measured peer on the faulty port last seen before the check's 31-minute cutoff.
      { ...wired, id: 95, child_id: 'device:95', parent_id: move.parent_id, parent_port: move.from_port, last_seen: at - 32 * 60_000 },
      // An inferred peer there whose LLDP evidence came from another router's read.
      { ...base, id: 96, child_id: 'device:94', parent_id: move.parent_id, parent_port: move.from_port, medium: 'wired' as const,
        confidence: 'inferred' as const, evidence: [{ kind: 'lldp_neighbor', source: 'lldp', device_id: 3, detail: {} }] },
    ]) {
      api.rack.mockResolvedValue(stored)
      api.topology.mockResolvedValue({ ...snapshot, edges: [...snapshot.edges, { ...extra, parent_device_id: 1 }] })
      api.rackWithProposals.mockResolvedValue({ ...stored, proposals: view({ ...judged, moves: [move] }) })
      const { unmount } = render(<Topology />)
      await screen.findByRole('heading', { name: /Rack: Studio rack/ })
      fireEvent.click(screen.getByRole('button', { name: 'Check cables' }))
      await waitFor(() => expect(document.querySelector('[data-proposal]'), String(extra.id)).not.toBeNull())
      unmount()
    }
  })

  it('withholds a verdict when a new map arrives with the same time, until the check asked with it answers', async () => {
    api.rack.mockResolvedValue(stored)
    api.rackWithProposals.mockResolvedValue({ ...stored, proposals: view(judged) })
    render(<Topology />)
    await screen.findByRole('heading', { name: /Rack: Studio rack/ })
    fireEvent.click(screen.getByRole('button', { name: 'Check cables' }))
    expect(await screen.findAllByText(/^No port fault: /)).not.toHaveLength(0)
    api.topology.mockResolvedValue({ ...snapshot })
    api.rackWithProposals.mockReturnValue(new Promise(() => {}))
    fireEvent.click(screen.getByRole('button', { name: 'Refresh' }))
    await screen.findByText('Rechecking against the latest readings…')
    expect(screen.queryByText(/^No port fault: /)).toBeNull()
  })

  it('keeps a move\u2019s disclosure open and its focus across a recheck that returns the same move', async () => {
    api.rack.mockResolvedValue(stored)
    const answers: Array<(value: unknown) => void> = []
    api.rackWithProposals.mockResolvedValueOnce({ ...stored, proposals: view({ ...judged, moves: [move] }) })
      .mockImplementation(() => new Promise((resolve) => { answers.push(resolve) }))
    render(<Topology />)
    await screen.findByRole('heading', { name: /Rack: Studio rack/ })
    fireEvent.click(screen.getByRole('button', { name: 'Check cables' }))
    const summary = await screen.findByText('Why lan4 reads as free')
    const details = summary.closest('details')!
    details.open = true
    fireEvent(details, new Event('toggle'))
    summary.focus()
    api.topology.mockResolvedValue({ ...snapshot })
    fireEvent.click(screen.getByRole('button', { name: 'Refresh' }))
    await screen.findByText('Rechecking against the latest readings…')
    // The move is withheld: focus goes to the check's heading, not the page.
    await waitFor(() => expect(document.activeElement?.id).toBe('rack-proposals-title'))
    // Refresh reads again for the new map and for the button; only the newest read counts.
    await waitFor(() => expect(answers.length).toBeGreaterThan(0))
    await new Promise((resolve) => setTimeout(resolve, 0))
    answers[answers.length - 1]({ ...stored, proposals: view({ ...judged, moves: [move] }) })
    const back = await screen.findByText('Why lan4 reads as free')
    await waitFor(() => expect(document.activeElement).toBe(back))
    expect(back.closest('details')!.open).toBe(true)
  })

  it('keeps every observed box, line and label where it was while a recheck withholds the drawn move and when it returns', async () => {
    api.rack.mockResolvedValue(roomy)
    const answers: Array<(value: unknown) => void> = []
    api.rackWithProposals.mockResolvedValueOnce({ ...roomy, proposals: view({ ...judged, moves: [move] }) })
      .mockImplementation(() => new Promise((resolve) => { answers.push(resolve) }))
    render(<Topology />)
    await screen.findByRole('heading', { name: /Rack: Studio rack/ })
    const observed = () => [...document.querySelectorAll('.rack-svg .rack-link, .rack-svg .rack-slot')].map((el) => el.outerHTML)
    fireEvent.click(screen.getByRole('button', { name: 'Check cables' }))
    await waitFor(() => expect(document.querySelector('g[data-proposal]')).not.toBeNull())
    const drawn = observed()
    api.topology.mockResolvedValue({ ...snapshot })
    fireEvent.click(screen.getByRole('button', { name: 'Refresh' }))
    await screen.findByText('Rechecking against the latest readings…')
    expect(document.querySelector('g[data-proposal]')).toBeNull()
    expect(observed()).toEqual(drawn)
    await waitFor(() => expect(answers.length).toBeGreaterThan(0))
    await new Promise((resolve) => setTimeout(resolve, 0))
    answers[answers.length - 1]({ ...roomy, proposals: view({ ...judged, moves: [move] }) })
    await waitFor(() => expect(document.querySelector('g[data-proposal]')).not.toBeNull())
    expect(observed()).toEqual(drawn)
  })

  it('withholds the whole view while the map differs from what was checked', async () => {
    api.rack.mockResolvedValue(stored)
    // Edge 3 is ambiguous on the current map: a fault worked out for it from an older reading is not shown, and
    // neither is anything else from that check.
    api.rackWithProposals.mockResolvedValue({ ...stored, proposals: view({ checked: 2, checked_edges: [2, 3], left_out: [
      { ...fault, edge_id: 3, child_id: 'device:3', parent_id: 'device:2', port: 'lan6' }] }) })
    render(<Topology />)
    await screen.findByRole('heading', { name: /Rack: Studio rack/ })
    fireEvent.click(screen.getByRole('button', { name: 'Check cables' }))
    await screen.findByText(/The map has changed since the last check/)
    expect(screen.getByText('Rechecking: the map has changed since the last check.')).toBeTruthy()
    expect(screen.queryByText('lan1 negotiated half duplex at the last read.')).toBeNull()
  })

  it('does not call a rack clean when the map shows a measured link the check never saw', async () => {
    api.rack.mockResolvedValue(stored)
    // The check saw only the inferred and ambiguous links; the map now also draws measured edge 2 between racked devices.
    api.rackWithProposals.mockResolvedValue({ ...stored, proposals: view({ valid_until: at, not_considered: [
      { edge_id: 3, child_id: 'device:3', parent_id: 'device:2', port: 'lan6', confidence: 'ambiguous', why: 'ambiguous' }] }) })
    render(<Topology />)
    await screen.findByRole('heading', { name: /Rack: Studio rack/ })
    fireEvent.click(screen.getByRole('button', { name: 'Check cables' }))
    await screen.findByText(/The map has changed since the last check/)
    expect(screen.queryByText(/No measured cables to check|Nothing to check/)).toBeNull()
  })

  it('says which checks a reading could not make instead of calling the cable clean', async () => {
    api.rack.mockResolvedValue(stored)
    api.rackWithProposals.mockResolvedValue({ ...stored, proposals: view({ checked: 1, checked_edges: [2], not_considered: [
      { edge_id: 3, child_id: 'device:3', parent_id: 'device:2', port: 'lan6', confidence: 'ambiguous', why: 'ambiguous' }],
    incomplete: [{ edge_id: 2, child_id: 'device:2', parent_id: 'device:1', port: 'lan1', missing: ['duplex', 'port rules'] }] }) })
    render(<Topology />)
    await screen.findByRole('heading', { name: /Rack: Studio rack/ })
    fireEvent.click(screen.getByRole('button', { name: 'Check cables' }))
    expect(await screen.findAllByText(/No port fault found in the checks that ran/)).toHaveLength(2)
    expect(screen.getByText(/Not read: duplex, port rules/)).toBeTruthy()
    expect(screen.queryByText(/^No port fault: /)).toBeNull()
  })

  it('shows only the answer to the newest read after the toggle is turned off and on again', async () => {
    api.rack.mockResolvedValue(stored)
    const answers: Array<(value: unknown) => void> = []
    api.rackWithProposals.mockImplementation(() => new Promise((resolve) => { answers.push(resolve) }))
    render(<Topology />)
    await screen.findByRole('heading', { name: /Rack: Studio rack/ })
    const toggle = screen.getByRole('button', { name: 'Check cables' })
    fireEvent.click(toggle)
    fireEvent.click(toggle)
    fireEvent.click(toggle)
    await waitFor(() => expect(answers).toHaveLength(2))
    answers[1]({ ...stored, proposals: view({ ...judged, left_out: [fault] }) })
    await screen.findByText('lan1 negotiated half duplex at the last read.')
    // The first activation's slow answer arrives last and must not replace the newer one.
    answers[0]({ ...stored, proposals: view({ ...judged, left_out: [{ ...fault, reasons: ['older reading'] }] }) })
    await new Promise((resolve) => setTimeout(resolve, 0))
    expect(screen.queryByText('older reading')).toBeNull()
    expect(screen.getByText('lan1 negotiated half duplex at the last read.')).toBeTruthy()
  })

  it('says so when every link in the rack is inferred or ambiguous, and does not read again on its own', async () => {
    api.rack.mockResolvedValue(stored)
    api.topology.mockResolvedValue({ ...snapshot, edges: snapshot.edges.map((e) => e.id === 2 ? { ...e, confidence: 'inferred' as const } : e) })
    api.rackWithProposals.mockResolvedValue({ ...stored, proposals: view({ valid_until: at, not_considered: [
      { edge_id: 2, child_id: 'device:2', parent_id: 'device:1', port: 'lan1', confidence: 'inferred', why: 'inferred' },
      { edge_id: 3, child_id: 'device:3', parent_id: 'device:2', port: 'lan6', confidence: 'ambiguous', why: 'ambiguous' },
      { edge_id: 4, child_id: 'device:4', parent_id: 'device:3', port: 'eth0.1', confidence: 'inferred', why: 'inferred' }] }) })
    render(<Topology />)
    await screen.findByRole('heading', { name: /Rack: Studio rack/ })
    fireEvent.click(screen.getByRole('button', { name: 'Check cables' }))
    expect(await screen.findAllByText(/No measured cables to check/)).toHaveLength(2)
    await new Promise((resolve) => setTimeout(resolve, 20))
    expect(api.rackWithProposals).toHaveBeenCalledTimes(1)
  })

  it('shows nothing worked out for an older revision of the rack', async () => {
    api.rack.mockResolvedValue(stored)
    api.rackWithProposals.mockResolvedValueOnce({ ...stored, revision: 1, proposals: view({ ...judged, left_out: [fault] }) })
      .mockReturnValue(new Promise(() => {}))
    render(<Topology />)
    await screen.findByRole('heading', { name: /Rack: Studio rack/ })
    fireEvent.click(screen.getByRole('button', { name: 'Check cables' }))
    await waitFor(() => expect(api.rackWithProposals).toHaveBeenCalledTimes(2))
    expect(screen.queryByText('lan1 negotiated half duplex at the last read.')).toBeNull()
  })

  it('waits and asks again when the map read holds the controller lock', async () => {
    api.rack.mockResolvedValue(stored)
    api.rackWithProposals.mockRejectedValueOnce(new ApiError(503, 'busy', { code: 'topology_busy' }))
      .mockResolvedValue({ ...stored, proposals: view({ ...judged, left_out: [fault] }) })
    render(<Topology />)
    await screen.findByRole('heading', { name: /Rack: Studio rack/ })
    fireEvent.click(screen.getByRole('button', { name: 'Check cables' }))
    await screen.findByText('lan1 negotiated half duplex at the last read.', undefined, { timeout: 3000 })
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('drops a failure that arrives after the toggle is turned off', async () => {
    api.rack.mockResolvedValue(stored)
    let fail: (err: unknown) => void = () => {}
    api.rackWithProposals.mockImplementation(() => new Promise((_, reject) => { fail = reject }))
    render(<Topology />)
    await screen.findByRole('heading', { name: /Rack: Studio rack/ })
    const toggle = screen.getByRole('button', { name: 'Check cables' })
    fireEvent.click(toggle)
    await waitFor(() => expect(api.rackWithProposals).toHaveBeenCalledTimes(1))
    fireEvent.click(toggle)
    fail(new ApiError(500, 'late failure'))
    await new Promise((resolve) => setTimeout(resolve, 0))
    expect(screen.queryByText(/late failure/)).toBeNull()
    expect(document.querySelector('.rack-proposals')).toBeNull()
  })
})
