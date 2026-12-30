import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { SessionInfo } from '../lib/api'
import { Settings } from './Settings'

/** A viewer and the demo see every desired-state control, disabled, with the reason beside it. */
const mocks = vi.hoisted(() => ({
  flags: { demo: false },
  site: vi.fn(), saveWLAN: vi.fn(), saveNetwork: vi.fn(), saveGroup: vi.fn(), distributeNeighbours: vi.fn(),
  lastNeighbours: vi.fn(), meshHealth: vi.fn(), roamingStatus: vi.fn(), preview: vi.fn(),
}))

vi.mock('../lib/api', async (importOriginal) => {
  const original = await importOriginal<typeof import('../lib/api')>()
  return { ...original, api: { ...original.api, ...mocks } }
})
vi.mock('../lib/mode', () => ({ get isDemo() { return mocks.flags.demo } }))

const session = (role: SessionInfo['role']): SessionInfo => ({
  admin_id: 1, username: 'u', role, role_label: role, csrf: 'c', reauthenticated_until: null,
})

const site = {
  name: 'Site', uuid: 'abcdef01-2345-6789-abcd-ef0123456789', meshes: [], uplinks: [], zones: [], problems: [],
  overrides: [], overridable: [], override_note: '',
  wlans: [{
    id: 1, ssid: 'fixture-roam', network_id: 1, group_id: 1, bands: ['5g'], security_mode: 'psk2', pmf: '1', has_key: true,
    enabled: true, roaming: { ft: true, ft_over_ds: true, kv: true, ft_with_psk2: true }, hidden: false, isolate: false,
    max_assoc: 0, allow_uplink: false,
  }],
  groups: [{ id: 1, name: 'all', device_ids: [] }],
  networks: [{ id: 1, name: 'lan', vlan: 1, cidr: '192.168.1.1/24', zone: 'lan', enabled: true }],
}

const viewerReason = 'Your account is read-only here. Changing and applying site settings needs an Admin or Owner.'
const demoReason = 'This demo is read-only: it cannot change a router or any setting.'

beforeEach(() => {
  vi.clearAllMocks()
  mocks.flags.demo = false
  mocks.site.mockResolvedValue(site)
  mocks.lastNeighbours.mockResolvedValue({ ran: false })
  mocks.meshHealth.mockResolvedValue({ links: [], note: '' })
  mocks.roamingStatus.mockResolvedValue({ ssids: [], skipped: [], note: '' })
})

const disabled = (name: string | RegExp) => (screen.getByRole('button', { name }) as HTMLButtonElement).disabled

describe.each([
  ['a viewer', () => session('viewer'), viewerReason],
  ['an operator', () => session('operator'), viewerReason],
  ['the demo', () => session('owner'), demoReason],
] as const)('%s', (kind, who, reason) => {
  beforeEach(() => { mocks.flags.demo = kind === 'the demo' })

  it('cannot preview, and is told why, on the Site section', async () => {
    render(<Settings devices={[]} session={who()} />)
    expect(await screen.findAllByText(reason)).toHaveLength(1)
    expect(disabled('Preview changes')).toBe(true)
    fireEvent.click(screen.getByRole('button', { name: 'Preview changes' }))
    expect(mocks.preview).not.toHaveBeenCalled()
  })

  it('has Add and Distribute disabled on Wireless, Networks and Access point groups, with the reason once per section', async () => {
    const view = render(<Settings devices={[]} session={who()} initialTab="wireless" />)
    expect(await screen.findAllByText(reason)).toHaveLength(1)
    expect(disabled('Add a WLAN')).toBe(true)
    expect(disabled('Add a mesh')).toBe(true)
    expect(disabled('Distribute now')).toBe(true)

    view.rerender(<Settings devices={[]} session={who()} initialTab="networks" />)
    await waitFor(() => expect(disabled('Add a network')).toBe(true))
    expect(screen.getAllByText(reason)).toHaveLength(1)

    view.rerender(<Settings devices={[]} session={who()} initialTab="groups" />)
    await waitFor(() => expect(disabled('Add a group')).toBe(true))
  })

  it('can open a row to read it, but not save, delete or toggle anything in it', async () => {
    render(<Settings devices={[{ id: 1, name: 'AP one', adopted: true }] as never} session={who()} initialTab="wireless" />)
    fireEvent.click((await screen.findAllByText('fixture-roam'))[0])
    const panel = await screen.findByRole('dialog', { name: 'fixture-roam' })
    expect((within(panel).getByRole('button', { name: 'Save' }) as HTMLButtonElement).disabled).toBe(true)
    expect((within(panel).getByRole('button', { name: 'Delete fixture-roam' }) as HTMLButtonElement).disabled).toBe(true)
    expect(within(panel).getByText(reason)).toBeTruthy()
    expect(mocks.saveWLAN).not.toHaveBeenCalled()
  })
})

describe('an administrator', () => {
  it('can preview and add', async () => {
    render(<Settings devices={[]} session={session('admin')} initialTab="wireless" />)
    await screen.findByText('Wireless networks · 1')
    expect(disabled('Add a WLAN')).toBe(false)
    expect(screen.queryByText(viewerReason)).toBeNull()
  })
})
