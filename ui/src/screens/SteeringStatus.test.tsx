import { fireEvent, render, screen, within } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'
import type { SessionInfo, SteeringDevice, SteeringNode, SteeringStatusResult } from '../lib/api'
import { Settings } from './Settings'

const mocks = vi.hoisted(() => ({
  site: vi.fn(), lastNeighbours: vi.fn(), meshHealth: vi.fn(), roamingStatus: vi.fn(), steeringStatus: vi.fn(),
  signalMatrix: vi.fn(), clients: vi.fn(),
}))

vi.mock('../lib/api', async (importOriginal) => {
  const original = await importOriginal<typeof import('../lib/api')>()
  return { ...original, api: { ...original.api, ...mocks } }
})

const owner: SessionInfo = { admin_id: 1, username: 'o', role: 'owner', role_label: 'Owner', csrf: 'c', reauthenticated_until: null }

const node = (over: Partial<SteeringNode>): SteeringNode => ({
  name: 'hostapd.wlan0', iface: 'wlan0', bssid: '02:00:00:00:00:01', ssid: 'Home', freq_mhz: 5180, band: '5g',
  clients: 3, max_clients: null, noise_dbm: -92, load_pct: 0, roams_in: null, roams_out: null, ...over,
})
const peer = node({ name: '192.0.2.2#hostapd.wlan0', peer: '192.0.2.2', iface: 'wlan0', clients: 1, noise_dbm: null, roams_in: 4, roams_out: 7 })
const dev = (id: number, name: string, over: Partial<SteeringDevice>): SteeringDevice => ({
  device_id: id, device_name: name, state: 'running', reason: 'usteer answered both reads.',
  read_at: Math.floor(Date.now() / 1000) - 60, stale: false, paused: false, local: [node({})],
  remote: [peer, { ...peer, name: '192.0.2.2#hostapd.wlan1', iface: 'wlan1', bssid: '02:00:00:00:00:02', roams_in: 1, roams_out: 0 }], ...over,
})

const result: SteeringStatusResult = {
  interval_s: 300,
  devices: [
    dev(1, 'Hall', {}),
    dev(2, 'Loft', { state: 'not_running', reason: 'usteer is not running on this router: it has no usteer service to ask.', local: null, remote: null }),
    dev(3, 'Porch', { state: 'monitor_only', reason: 'Monitor-only devices are excluded.', read_at: null, local: null, remote: null }),
    dev(4, 'Study', { state: 'partial', reason: 'usteer listed this router\'s access points, but its list of peer access points could not be read.', remote: null, remote_note: 'no answer in time' }),
  ],
}

beforeEach(() => {
  vi.clearAllMocks()
  mocks.site.mockResolvedValue({
    name: 'Site', uuid: 'abcdef01-2345-6789-abcd-ef0123456789', meshes: [], uplinks: [], zones: [], problems: [],
    overrides: [], overridable: [], override_note: '', wlans: [], groups: [{ id: 1, name: 'all', device_ids: [] }],
    networks: [{ id: 1, name: 'lan', vlan: 1, cidr: '192.168.1.1/24', zone: 'lan', enabled: true }],
  })
  mocks.lastNeighbours.mockResolvedValue({ ran: false })
  mocks.meshHealth.mockResolvedValue({ links: [], note: '' })
  mocks.roamingStatus.mockResolvedValue({ ssids: [], skipped: [], note: 'No access point carries a WLAN yet.' })
  mocks.steeringStatus.mockResolvedValue(result)
  // The signal matrix is on the same tab. Unmocked, its request really goes out, fails, and shows an alert of its own.
  mocks.signalMatrix.mockResolvedValue({ from: 0, to: 0, bucket_s: 300, access_points: [], clients: [], sources: [],
    setting: { rssi_dbm: null, dwell_min: 20, revision: 0, changed_at: null, changed_by: '' } })
  mocks.clients.mockResolvedValue({ clients: [], total: 0 })
})

const rowOf = (table: HTMLElement, name: string) => within(table).getByText(name).closest('tr') as HTMLElement

// A router without usteer reads "Not running" as an answer, not an error; a
// partial reading keeps the half that answered and says the other was not read.
it('shows each access point with usteer present, absent, partial and excluded', async () => {
  render(<Settings devices={[]} session={owner} initialTab="wireless" />)
  const table = await screen.findByRole('table', { name: 'usteer status' })
  await within(table).findByText('Hall')
  expect(within(rowOf(table, 'Hall')).getByText('Running')).toBeTruthy()
  expect(within(rowOf(table, 'Hall')).getByText('5 / 7')).toBeTruthy()
  // Two peer access points on one peer router count once.
  expect(within(rowOf(table, 'Hall')).getAllByText('1')).toHaveLength(1)
  expect(within(rowOf(table, 'Loft')).getByText('Not running')).toBeTruthy()
  expect(within(rowOf(table, 'Porch')).getByText('Monitor-only')).toBeTruthy()
  const study = rowOf(table, 'Study')
  expect(within(study).getByText('Partly read')).toBeTruthy()
  expect(within(study).getByText('3')).toBeTruthy()
  expect(within(study).getAllByText('Not read')).toHaveLength(2)
  expect(screen.queryByRole('alert')).toBeNull()

  fireEvent.click(within(table).getByText('Study'))
  const panel = await screen.findByRole('dialog', { name: 'Study' })
  expect(within(panel).getByText(/peer access points could not be read/)).toBeTruthy()
  expect(within(panel).getByText('Peer routers not read · no answer in time')).toBeTruthy()
  expect(within(panel).getByText('This router\'s access points · 1')).toBeTruthy()
  expect(within(panel).queryByText(/Peer routers usteer hears/)).toBeNull()
  expect(within(panel).getByText('0% reported · idle or awaiting the second survey')).toBeTruthy()
})

// The list keeps the facts that matter on one short line, freshness first so a
// line too long for its row loses only the tail.
it('gives each list row short facts, including the half that was not read', async () => {
  const { steeringFacts } = await import('./Settings')
  expect(steeringFacts(result.devices[3])).toBe('3 clients · Peers not read · no answer in time')
  expect(steeringFacts(result.devices[2])).toBe('Excluded from usteer reads')
  expect(steeringFacts({ ...result.devices[3], stale: true, paused: true })).toBe('Stale · Paused · 3 clients · Peers not read · no answer in time')
  expect(steeringFacts(result.devices[1])).toBe('No usteer service on this router')
})

it('shows the roam counts per peer in the panel', async () => {
  render(<Settings devices={[]} session={owner} initialTab="wireless" />)
  const table = await screen.findByRole('table', { name: 'usteer status' })
  fireEvent.click(await within(table).findByText('Hall'))
  const panel = await screen.findByRole('dialog', { name: 'Hall' })
  expect(within(panel).getByText('Peer routers usteer hears · 1')).toBeTruthy()
  expect(within(panel).getByText('5 roams here')).toBeTruthy()
  expect(within(panel).getByText('7 roams there')).toBeTruthy()
})

it('says why the list is empty when no access point is adopted', async () => {
  mocks.steeringStatus.mockResolvedValue({ devices: [], interval_s: 300, note: 'No adopted device is an access point, so there is no usteer status to show.' })
  render(<Settings devices={[]} session={owner} initialTab="wireless" />)
  expect(await screen.findByText('No adopted device is an access point, so there is no usteer status to show.')).toBeTruthy()
})
