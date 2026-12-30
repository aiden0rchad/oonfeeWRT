import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { Client, Device } from './lib/api'
import { App } from './App'

// The shell with the real palette. The four screens it can open an item on are
// probes that show the request they were handed and take it, as the real ones do.
// No screen renders a heading: the top bar's <h1> is the page's only one, so the
// probes print plain text and the heading queries below find the shell's.
const mocks = vi.hoisted(() => ({
  api: {
    setupState: vi.fn(), session: vi.fn(), updates: vi.fn(), checkUpdates: vi.fn(), dashboard: vi.fn(),
    devices: vi.fn(), logout: vi.fn(), clients: vi.fn(), alerts: vi.fn(),
  },
  live: { connect: vi.fn(), close: vi.fn(), on: vi.fn(() => () => {}) },
}))

vi.mock('./lib/api', async (importOriginal) => ({
  ...(await importOriginal<typeof import('./lib/api')>()),
  api: mocks.api,
}))
vi.mock('./lib/live', () => ({ live: mocks.live }))
vi.mock('./screens/Dashboard', () => ({ Dashboard: () => <p>Dashboard screen</p>, DashboardSkeleton: () => <p>Dashboard loading</p> }))
vi.mock('./screens/Statistics', () => ({ Statistics: () => <p>Statistics screen</p> }))
vi.mock('./screens/Logs', () => ({ Logs: () => <p>Logs screen</p> }))
vi.mock('./screens/Settings', () => ({
  Settings: ({ initialTab }: { initialTab: string }) => <p>Settings: {initialTab}</p>,
}))
vi.mock('./screens/Adopt', () => ({ Adopt: () => <p>Adopt screen</p> }))
vi.mock('./screens/AccountsPage', () => ({ AccountsPage: () => <p>Accounts screen</p> }))
vi.mock('./screens/Devices', async () => {
  const { useEffect, useState } = await import('react')
  function Probe({ name, openDeviceID, onOpenDeviceHandled }: { name: string; openDeviceID?: number | null; onOpenDeviceHandled?: () => void }) {
    const [open, setOpen] = useState<number | null>(openDeviceID ?? null)
    useEffect(() => {
      if (openDeviceID == null) return
      setOpen(openDeviceID)
      onOpenDeviceHandled?.()
    }, [openDeviceID, onOpenDeviceHandled])
    return <div>
      <p>{name}</p>
      {open !== null && <div role="dialog" aria-modal="true" aria-label={`device ${open}`}>
        <button autoFocus ref={(el) => { el?.focus() }} onClick={() => setOpen(null)}>close device</button>
      </div>}
    </div>
  }
  return { Devices: (props: object) => <Probe name="Full devices" {...props} /> }
})
vi.mock('./screens/Clients', async () => {
  const { useEffect, useState } = await import('react')
  function Probe({ name, openClient, onOpenClientHandled }: { name: string; openClient?: Client | null; onOpenClientHandled?: () => void }) {
    const [open, setOpen] = useState<Client | null>(openClient ?? null)
    useEffect(() => {
      if (openClient == null) return
      setOpen(openClient)
      onOpenClientHandled?.()
    }, [openClient, onOpenClientHandled])
    return <div>
      <p>{name}</p>
      {open && <section aria-label={`client ${open.mac}`}>
        <button ref={(el) => { el?.focus() }} onClick={() => setOpen(null)}>close client</button>
      </section>}
    </div>
  }
  return { Clients: (props: object) => <Probe name="Full clients" {...props} /> }
})

const gateway: Device = {
  id: 4, mac: '02:00:00:00:00:04', name: 'Office gateway', host: '192.0.2.1', role: 'gateway', adopted: true, adopted_at: 1,
  class: null, firmware: '24.10', last_seen: 1, poll_state: 'ok', status: 'online',
}
const laptop: Client = {
  mac: '02:aa:bb:cc:dd:01', name: 'Design laptop', ipv4: '192.0.2.40', first_seen: 1, last_seen: 2, blocked: false,
  connection: 'wireless', online: true, scope: 'local',
}

function signedIn(role: 'owner' | 'admin' | 'viewer' = 'owner') {
  mocks.api.setupState.mockResolvedValue({ needs_setup: false })
  mocks.api.session.mockResolvedValue({ admin_id: 1, username: 'operator', role, role_label: role, csrf: 'token', reauthenticated_until: null })
  mocks.api.dashboard.mockResolvedValue({ devices: {}, recent_events: [], recent_alert_events: [] })
  mocks.api.devices.mockResolvedValue({ devices: [gateway] })
  mocks.api.clients.mockResolvedValue({
    clients: [laptop], total: 1, limit: 5000, offset: 0, facets: { presence: [], connection: [], scope: [] }, note: '', scope_note: '',
  })
}

const chord = (target: Element | Document = document.body) => fireEvent.keyDown(target, { key: 'k', ctrlKey: true })
const field = () => screen.getByRole('combobox', { name: 'Search screens, devices and clients' })
const paletteOpen = () => document.querySelector('dialog.command-palette')?.hasAttribute('open')
const flush = () => act(async () => { await new Promise((resolve) => setTimeout(resolve, 5)) })

async function start(path = '/') {
  window.history.replaceState(null, '', path)
  render(<App />)
  await screen.findByRole('heading', { level: 1 })
  await flush()
}

async function choose(text: string) {
  chord()
  await flush()
  fireEvent.change(field(), { target: { value: text } })
  fireEvent.keyDown(field(), { key: 'Enter' })
  await flush()
}

describe('App command palette', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    window.localStorage.clear()
    vi.spyOn(window.navigator, 'platform', 'get').mockReturnValue('Win32')
    mocks.api.updates.mockResolvedValue({ state: 'unknown', current_version: 'dev', update_available: false, message: 'Development build.' })
    signedIn()
  })

  it('opens from the shortcut and from the top-bar button, and closes on the shortcut again', async () => {
    await start()
    expect(paletteOpen()).toBe(false)
    chord()
    await flush()
    expect(paletteOpen()).toBe(true)
    chord(field())
    await flush()
    expect(paletteOpen()).toBe(false)
    fireEvent.click(within(screen.getByRole('banner')).getByRole('button', { name: 'Search devices, clients and screens' }))
    await flush()
    expect(paletteOpen()).toBe(true)
  })

  it('does nothing before sign-in', async () => {
    mocks.api.session.mockRejectedValue(new (await import('./lib/api')).ApiError(401, 'not signed in'))
    render(<App />)
    await screen.findByRole('button', { name: 'Sign in' })
    chord()
    expect(document.querySelector('dialog.command-palette')).toBeNull()
    expect(screen.queryByRole('button', { name: 'Search devices, clients and screens' })).toBeNull()
  })

  it('jumps to a screen with its route, title and heading focus', async () => {
    await start()
    await choose('statis')
    expect(paletteOpen()).toBe(false)
    expect(window.location.pathname).toBe('/statistics')
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('heading', { level: 1, name: 'Insights' })))
    expect(document.title).toBe('Statistics · Insights — oonfeeWRT')
  })

  it('jumps to an Insights tab by name and to Insights itself, landing on the right tab', async () => {
    await start()
    await choose('logs')
    expect(window.location.pathname).toBe('/logs')
    expect(screen.getByRole('tab', { name: 'Logs' }).getAttribute('aria-selected')).toBe('true')
    expect(document.title).toBe('Logs · Insights — oonfeeWRT')
    await choose('insights')
    expect(window.location.pathname).toBe('/statistics')
    expect(screen.getByRole('tab', { name: 'Statistics' }).getAttribute('aria-selected')).toBe('true')
  })

  it('jumps to Adopt a device and to Accounts, which have no rail destination', async () => {
    await start()
    await choose('adopt')
    expect(window.location.pathname).toBe('/adopt')
    // Adoption is a sheet over Devices: the page is Devices, the document names the task.
    expect(screen.getByRole('heading', { level: 1, name: 'Devices' })).toBeTruthy()
    expect(document.title).toBe('Adopt a device — oonfeeWRT')
    await choose('my account')
    expect(window.location.pathname).toBe('/accounts')
    expect(screen.getByRole('heading', { level: 1, name: 'My account' })).toBeTruthy()
  })

  it('jumps straight to a Settings tab', async () => {
    await start()
    await choose('firmware')
    expect(window.location.pathname + window.location.search).toBe('/settings?section=firmware')
    // Old: h1 "Settings". New: "Settings / Firmware", Firmware being the h1.
    expect(within(screen.getByRole('navigation', { name: 'Breadcrumb' })).getByRole('heading', { level: 1, name: 'Firmware' })).toBeTruthy()
    expect(screen.getByText('Settings: firmware')).toBeTruthy()
  })

  it.each([
    ['owner', ['Diagnostics', 'Backup and restore'], []],
    ['admin', ['Diagnostics'], ['Backup and restore']],
    ['viewer', [], ['Diagnostics', 'Backup and restore']],
  ] as const)('lists the Settings sections a %s may open', async (role, listed, withheld) => {
    signedIn(role)
    await start()
    chord()
    await flush()
    const labels = () => screen.queryAllByRole('option').map((row) => row.querySelector('.command-palette-option-label')?.textContent)
    for (const name of ['Dashboard', 'Clients', 'Insights', 'Statistics', 'Logs', 'Adopt a device', 'My account']) expect(labels()).toContain(name)
    // Settings has its own group, found by typing, one entry per section.
    const search = async (text: string) => {
      fireEvent.change(field(), { target: { value: text } })
      await flush()
      return labels()
    }
    for (const name of ['Site', 'Networks', 'Wireless', 'Access point groups', 'Updates', 'Firmware', 'Integrations', ...listed]) {
      expect(await search(name)).toContain(name)
    }
    for (const name of withheld) expect(await search(name)).not.toContain(name)
  })

  it('finds a Settings control and opens its section with the control to mark', async () => {
    signedIn('owner')
    await start()
    chord()
    await flush()
    fireEvent.change(field(), { target: { value: 'passphrase' } })
    await flush()
    const group = screen.getByRole('group', { name: 'Settings' })
    // The match is marked inside the label, so the label is read as the group's text.
    expect(group.textContent).toContain('Wireless passphrase')
    fireEvent.keyDown(field(), { key: 'Enter' })
    await flush()
    expect(window.location.pathname + window.location.search).toBe('/settings?section=wireless')
    expect(screen.getByText('Settings: wireless')).toBeTruthy()
  })

  it('opens a device on the Devices screen, and the panel keeps the focus', async () => {
    await start()
    await choose('office')
    expect(window.location.pathname).toBe('/devices')
    expect(screen.getByRole('heading', { level: 1, name: 'Devices' })).toBeTruthy()
    expect(screen.getByText('Full devices')).toBeTruthy()
    expect(screen.getByRole('dialog', { name: 'device 4' })).toBeTruthy()
    // Past the shell's heading-focus timer: it must not pull focus out of the panel.
    await flush()
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'close device' }))
    // The next plain navigation focuses its heading as before.
    fireEvent.click(screen.getByRole('button', { name: 'close device' }))
    fireEvent.click(screen.getByRole('button', { name: 'Insights' }))
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('heading', { level: 1, name: 'Insights' })))
  })

  it('opens a client on the Clients screen', async () => {
    await start()
    await choose('laptop')
    expect(window.location.pathname).toBe('/clients')
    expect(screen.getByRole('heading', { level: 1, name: 'Clients' })).toBeTruthy()
    expect(screen.getByText('Full clients')).toBeTruthy()
    expect(screen.getByRole('region', { name: `client ${laptop.mac}` })).toBeTruthy()
    await flush()
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'close client' }))
  })

  it('opens an item on the screen already showing, and the same one again after it was closed', async () => {
    await start('/devices')
    await choose('office')
    fireEvent.click(screen.getByRole('button', { name: 'close device' }))
    expect(screen.queryByRole('dialog', { name: 'device 4' })).toBeNull()
    await choose('office')
    expect(screen.getByRole('dialog', { name: 'device 4' })).toBeTruthy()
  })

  it('leaves the shortcut alone while a modal panel is open', async () => {
    await start('/devices')
    await choose('office')
    chord()
    await flush()
    expect(paletteOpen()).toBe(false)
  })

  it('Escape in the palette does not reach a panel that closes on a window-level Escape', async () => {
    await start()
    const pageEscape = vi.fn()
    const onKey = (event: KeyboardEvent) => { if (event.key === 'Escape') pageEscape() }
    window.addEventListener('keydown', onKey)
    try {
      chord()
      await flush()
      fireEvent.keyDown(field(), { key: 'Escape' })
      await flush()
      expect(paletteOpen()).toBe(false)
      expect(pageEscape).not.toHaveBeenCalled()
    } finally {
      window.removeEventListener('keydown', onKey)
    }
  })

  it('closes when history moves', async () => {
    await start()
    chord()
    await flush()
    act(() => { window.dispatchEvent(new PopStateEvent('popstate')) })
    await flush()
    expect(paletteOpen()).toBe(false)
  })
})
