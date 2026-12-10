import { act, fireEvent, render, screen, within } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'
import type { RoamingAP, RoamingStatusResult, SessionInfo } from '../lib/api'
import { Settings } from './Settings'

const mocks = vi.hoisted(() => ({
  site: vi.fn(), lastNeighbours: vi.fn(), meshHealth: vi.fn(), roamingStatus: vi.fn(), steeringStatus: vi.fn(), signalMatrix: vi.fn(), clients: vi.fn(),
}))

vi.mock('../lib/api', async (importOriginal) => {
  const original = await importOriginal<typeof import('../lib/api')>()
  return { ...original, api: { ...original.api, ...mocks } }
})

const owner: SessionInfo = { admin_id: 1, username: 'o', role: 'owner', role_label: 'Owner', csrf: 'c', reauthenticated_until: null }

const ap = (name: string, over: Partial<RoamingAP>): RoamingAP => ({
  device_id: name === 'Hall' ? 1 : 2, device_name: name, section: 'oowrt_wlan1_radio0', radio: 'radio0', band: '5g', iface: 'phy0-ap0',
  desired: { r: 'on', k: 'on', v: 'on' }, read_back: { r: 'on', k: 'on', v: 'on' }, read_back_at: 1_700_000_000,
  runtime: { r: 'unknown', k: 'unknown', v: 'unknown' }, runtime_note: 'k is unknown: no client asked.', runtime_at: 1_700_000_000,
  neighbour_reports_counted: null, neighbour_report_rose_from: null, neighbour_report_rose_at: null, transition: null, drift: 'no', ...over,
})

const result: RoamingStatusResult = {
  ssids: [{
    wlan_id: 1, ssid: 'Home', desired: { r: 'on', k: 'on', v: 'on' }, desired_tally: { r: 2, k: 2, v: 2, of: 2 },
    read_back: { r: 'on', k: 'mixed', v: 'unknown' }, read_back_tally: { r: 2, k: 0, v: 2, of: 2 },
    runtime: { r: 'unknown', k: 'on', v: 'unknown' }, runtime_tally: { r: 2, k: 1, v: 2, of: 2 }, drift: 'yes', drift_count: 1,
    aps: [
      ap('Hall', { read_back: { r: 'on', k: 'off', v: 'unknown' }, drift: 'yes', drift_reason: 'Read back has k off; desired has k on.',
        read_back_note: 'Not set on the device, so its OpenWrt default applies, which the controller does not assume: bss_transition.' }),
      ap('Loft', { runtime: { r: 'unknown', k: 'on', v: 'unknown' }, read_back: { r: 'on', k: 'on', v: 'unknown' }, drift: 'unknown' }),
    ],
  }],
  skipped: [{ device_id: 3, device_name: 'Porch', reason: 'monitor-only: the controller writes nothing to it, so there is no desired configuration' }],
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
  mocks.roamingStatus.mockResolvedValue(result)
  mocks.steeringStatus.mockResolvedValue({ devices: [], interval_s: 300, note: 'No adopted device is an access point.' })
  mocks.signalMatrix.mockResolvedValue({ from: 0, to: 0, bucket_s: 300, access_points: [], clients: [], sources: [],
    setting: { rssi_dbm: null, dwell_min: 20, revision: 0, changed_at: null, changed_by: '' } })
  mocks.clients.mockResolvedValue({ clients: [], total: 0 })
})

// One row per SSID with the three columns apart, the controller's words
// printed as they came, partial coverage counted in radios, and the per-AP
// detail one click away.
it('shows r, k and v per SSID with drift, and each access point in the panel', async () => {
  render(<Settings devices={[]} session={owner} initialTab="wireless" />)
  const table = await screen.findByRole('table', { name: 'Roaming status' })
  // The table is drawn while loading too; the row arrives with the result.
  expect(await within(table).findByText('802.11r on, 802.11k mixed, 802.11v unknown')).toBeTruthy()
  expect(within(table).getByText('802.11r unknown, 802.11k on at 1 of 2 radios, 802.11v unknown')).toBeTruthy()
  expect(within(table).getByText('Drift 1 of 2')).toBeTruthy()
  expect(screen.getByText(/Porch is not included: monitor-only/)).toBeTruthy()

  fireEvent.click(within(table).getByText('Home'))
  const panel = await screen.findByRole('dialog', { name: 'Home' })
  expect(within(panel).getByText('Drift on 1 of 2 radios · 1 not compared')).toBeTruthy()
  expect(within(panel).getByText('Hall · 5 GHz')).toBeTruthy()
  expect(within(panel).getByText('Loft · 5 GHz')).toBeTruthy()
  expect(within(panel).getByText('Read back has k off; desired has k on.')).toBeTruthy()
  expect(within(panel).getByText(/bss_transition\.$/)).toBeTruthy()
  expect(within(panel).getAllByText('k is unknown: no client asked.')).toHaveLength(2)
})

// A refresh that fails keeps the last result and the open panel on screen,
// says it could not refresh, and offers Retry.
it('keeps the last result and the panel when a refresh fails', async () => {
  vi.useFakeTimers({ shouldAdvanceTime: true })
  try {
    render(<Settings devices={[]} session={owner} initialTab="wireless" />)
    const table = await screen.findByRole('table', { name: 'Roaming status' })
    fireEvent.click(await within(table).findByText('Home'))
    await screen.findByRole('dialog', { name: 'Home' })

    mocks.roamingStatus.mockRejectedValue(new Error('controller restarting'))
    await act(async () => { await vi.advanceTimersByTimeAsync(30_000) })
    expect(await screen.findByText(/Couldn’t refresh\./)).toBeTruthy()
    expect(screen.getByRole('table', { name: 'Roaming status' })).toBeTruthy()
    expect(screen.getByRole('dialog', { name: 'Home' })).toBeTruthy()

    mocks.roamingStatus.mockResolvedValue(result)
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    await act(async () => { await vi.advanceTimersByTimeAsync(0) })
    expect(screen.queryByText(/Couldn’t refresh\./)).toBeNull()
  } finally {
    vi.useRealTimers()
  }
})

// The open SSID is in the URL: a link opens its panel once the row has
// loaded, closing clears it, and a link to an SSID no longer listed is dropped.
it('opens the panel from the URL and clears it on close', async () => {
  window.history.replaceState(null, '', '/settings?section=wireless&roam=1')
  try {
    const { unmount } = render(<Settings devices={[]} session={owner} initialTab="wireless" />)
    const panel = await screen.findByRole('dialog', { name: 'Home' })
    fireEvent.click(within(panel).getAllByRole('button', { name: 'Close' })[0])
    expect(screen.queryByRole('dialog', { name: 'Home' })).toBeNull()
    expect(window.location.search).toBe('?section=wireless')
    fireEvent.click(within(screen.getByRole('table', { name: 'Roaming status' })).getByText('Home'))
    expect(window.location.search).toBe('?section=wireless&roam=1')
    unmount()

    window.history.replaceState(null, '', '/settings?section=wireless&roam=7')
    render(<Settings devices={[]} session={owner} initialTab="wireless" />)
    await screen.findByRole('table', { name: 'Roaming status' })
    await vi.waitFor(() => expect(window.location.search).toBe('?section=wireless'))
    expect(screen.queryByRole('dialog')).toBeNull()
    // Dropped, but not silently.
    expect(screen.getByText(/^This SSID is no longer in the roaming report/).getAttribute('role')).toBe('status')
  } finally {
    window.history.replaceState(null, '', '/')
  }
})

// The open SSID leaves the report on a refresh: the panel goes, the note says
// why, and the keyboard focus that was in the panel lands on the note rather
// than on the page body. Opening another SSID clears the note.
it('says where an open panel went when its SSID leaves the report, and takes the focus there', async () => {
  vi.useFakeTimers({ shouldAdvanceTime: true })
  try {
    const other = { ...result.ssids[0], wlan_id: 2, ssid: 'Guest' }
    mocks.roamingStatus.mockResolvedValue({ ...result, ssids: [...result.ssids, other] })
    render(<Settings devices={[]} session={owner} initialTab="wireless" />)
    const table = await screen.findByRole('table', { name: 'Roaming status' })
    fireEvent.click(await within(table).findByText('Home'))
    const panel = await screen.findByRole('dialog', { name: 'Home' })
    within(panel).getAllByRole('button', { name: 'Close' })[0].focus()

    mocks.roamingStatus.mockResolvedValue({ ...result, ssids: [other] })
    await act(async () => { await vi.advanceTimersByTimeAsync(30_000) })
    await vi.waitFor(() => expect(screen.queryByRole('dialog', { name: 'Home' })).toBeNull())
    const note = screen.getByText(/^This SSID is no longer in the roaming report/)
    expect(document.activeElement).toBe(note)

    fireEvent.click(within(table).getByText('Guest'))
    await screen.findByRole('dialog', { name: 'Guest' })
    expect(screen.queryByText(/^This SSID is no longer in the roaming report/)).toBeNull()
  } finally {
    vi.useRealTimers()
  }
})

// The panel followed the cursor from Home to Guest, and Guest leaves the
// report while Home stays. The panel was opened from Home's row, so its
// cleanup would hand the focus back there; the note must take it, since that
// is where the panel the reader was in went.
it('takes the focus to the note when the panel that followed the cursor loses its SSID', async () => {
  vi.useFakeTimers({ shouldAdvanceTime: true })
  try {
    const other = { ...result.ssids[0], wlan_id: 2, ssid: 'Guest' }
    mocks.roamingStatus.mockResolvedValue({ ...result, ssids: [...result.ssids, other] })
    render(<Settings devices={[]} session={owner} initialTab="wireless" />)
    const table = await screen.findByRole('table', { name: 'Roaming status' })
    const home = await within(table).findByText('Home')
    home.closest('tr')!.focus()
    fireEvent.click(home)
    await screen.findByRole('dialog', { name: 'Home' })
    fireEvent.click(within(table).getByText('Guest'))
    const panel = await screen.findByRole('dialog', { name: 'Guest' })
    within(panel).getAllByRole('button', { name: 'Close' })[0].focus()

    mocks.roamingStatus.mockResolvedValue(result)
    await act(async () => { await vi.advanceTimersByTimeAsync(30_000) })
    await vi.waitFor(() => expect(screen.queryByRole('dialog', { name: 'Guest' })).toBeNull())
    await act(async () => { await vi.advanceTimersByTimeAsync(200) })
    expect(document.activeElement).toBe(screen.getByText(/^This SSID is no longer in the roaming report/))
  } finally {
    vi.useRealTimers()
  }
})

// Docked, the panel follows the row cursor while the focus stays on the row.
// When that SSID leaves the report, the focus on its row goes too: the note
// takes it, not the row the panel was first opened from.
it('takes the focus to the note when the focused row of the open SSID leaves the report', async () => {
  vi.stubGlobal('matchMedia', (query: string) => ({
    matches: query.includes('min-width: 1280px'), media: query, addEventListener: () => {}, removeEventListener: () => {},
  }))
  vi.useFakeTimers({ shouldAdvanceTime: true })
  try {
    const other = { ...result.ssids[0], wlan_id: 2, ssid: 'Guest' }
    mocks.roamingStatus.mockResolvedValue({ ...result, ssids: [...result.ssids, other] })
    render(<Settings devices={[]} session={owner} initialTab="wireless" />)
    const table = await screen.findByRole('table', { name: 'Roaming status' })
    const home = await within(table).findByText('Home')
    home.closest('tr')!.focus()
    fireEvent.click(home)
    await screen.findByRole('complementary', { name: 'Details: Home' })
    const guest = within(table).getByText('Guest')
    fireEvent.click(guest)
    await screen.findByRole('complementary', { name: 'Details: Guest' })
    guest.closest('tr')!.focus()

    mocks.roamingStatus.mockResolvedValue(result)
    await act(async () => { await vi.advanceTimersByTimeAsync(30_000) })
    await vi.waitFor(() => expect(screen.queryByRole('complementary', { name: 'Details: Guest' })).toBeNull())
    await act(async () => { await vi.advanceTimersByTimeAsync(200) })
    expect(document.activeElement).toBe(screen.getByText(/^This SSID is no longer in the roaming report/))
  } finally {
    vi.useRealTimers()
    vi.unstubAllGlobals()
  }
})
