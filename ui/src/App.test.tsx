import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from './lib/api'
import { App } from './App'
import { notifyStaged } from './lib/stagedChanges'
import { Auth } from './screens/Auth'

const mocks = vi.hoisted(() => ({
  api: {
    setupState: vi.fn(),
    session: vi.fn(),
    updates: vi.fn(),
    checkUpdates: vi.fn(),
    dashboard: vi.fn(),
    devices: vi.fn(),
    login: vi.fn(),
    logout: vi.fn(),
    account: vi.fn(),
    accountSessions: vi.fn(),
    accounts: vi.fn(),
    alerts: vi.fn(),
    clients: vi.fn(),
    device: vi.fn(() => new Promise(() => {})),
    deviceSeries: vi.fn(() => new Promise(() => {})),
    overhead: vi.fn(() => new Promise(() => {})),
    preview: vi.fn(),
  },
  live: { connect: vi.fn(), close: vi.fn(), watch: vi.fn(() => () => {}), on: vi.fn(() => () => {}) },
  radioCrash: false,
}))

vi.mock('./lib/api', async (importOriginal) => ({
  ...(await importOriginal<typeof import('./lib/api')>()),
  api: mocks.api,
}))
vi.mock('./lib/live', () => ({ live: mocks.live }))
// The dashboard's headline sentence is that page's <h1>; the stand-ins keep that.
vi.mock('./screens/Dashboard', () => ({
  Dashboard: ({ onNavigate }: { onNavigate: (target: string) => void }) => (
    <div>
      <h1 tabIndex={-1}>dashboard data</h1>
      <button onClick={() => onNavigate('topology')}>Open topology</button>
    </div>
  ),
  DashboardSkeleton: ({ error, onRetry }: { error: string; onRetry: () => void }) => (
    <div>
      <p>dashboard skeleton</p>
      {error && <p>skeleton error: {error}</p>}
      {error && <button onClick={() => void onRetry()}>Retry dashboard</button>}
    </div>
  ),
}))
vi.mock('./screens/Statistics', () => ({ Statistics: () => <p>Statistics screen</p> }))
vi.mock('./screens/Reports', () => ({ Reports: () => <p>Reports screen</p> }))
// The stand-in reports a recovery the way the real screen does: its own load, numbered when it starts.
vi.mock('./screens/Alerts', async () => {
  const { nextAlertsRequest } = await import('./lib/alerts')
  return {
    Alerts: ({ onAlerts }: { onAlerts?: (data: unknown, order: number) => void }) => (
      <div>
        <p>Alerts screen</p>
        <button onClick={() => onAlerts?.({ rules: [], incidents: [], evaluated_at: null, counts: { open_incidents: 0 },
          delivery: { configured: false, enabled: false, host: '', last_attempt_at: null, last_success_at: null, last_error: '' } }, nextAlertsRequest())}>
          Screen load reports recovery
        </button>
      </div>
    ),
  }
})
vi.mock('./screens/Adopt', () => ({ Adopt: () => <p>Adopt screen</p> }))
vi.mock('./screens/Firmware', () => ({ Firmware: () => <h2>Firmware inventory</h2> }))
vi.mock('./screens/Integrations', () => ({ Integrations: () => <h2>Integration connections</h2> }))
vi.mock('./screens/Topology', () => ({ Topology: () => <p>Topology screen</p> }))
vi.mock('./screens/Radios', () => ({ Radios: () => {
  if (mocks.radioCrash) throw new Error('radio fixture failed')
  return <p>Radios screen</p>
} }))
vi.mock('./screens/Logs', () => ({
  Logs: ({ onConfigureIPv6 }: { onConfigureIPv6?: () => void }) => (
    <div>
      <p>Logs screen</p>
      <button onClick={onConfigureIPv6}>Configure network IPv6</button>
    </div>
  ),
}))

function signedIn(username = 'admin') {
  mocks.api.setupState.mockResolvedValue({ needs_setup: false })
  mocks.api.session.mockResolvedValue({
    admin_id: 1,
    username,
    role: username === 'viewer' ? 'viewer' : 'owner',
    role_label: username === 'viewer' ? 'Read only' : 'Owner',
    csrf: 'token',
    reauthenticated_until: null,
  })
  mocks.api.dashboard.mockResolvedValue({ devices: {}, recent_events: [], recent_alert_events: [] })
  mocks.api.devices.mockResolvedValue({ devices: [] })
  mocks.api.account.mockResolvedValue({ account: {
    id: 1, username, role: username === 'viewer' ? 'viewer' : 'owner',
    role_label: username === 'viewer' ? 'Read only' : 'Owner', enabled: true,
    created_at: 1, last_login_at: 1, active_session_count: 0,
  } })
  mocks.api.accountSessions.mockResolvedValue({ sessions: [] })
  mocks.api.accounts.mockResolvedValue({ accounts: [], roles: [] })
}

function updateAvailable(tag = 'v0.1.9') {
  return {
    state: 'available' as const,
    install_kind: 'unknown' as const,
    current_version: 'v0.1.8',
    latest_version: tag.replace(/^v/, ''),
    latest_tag: tag,
    release_url: `https://github.com/aiden0rchad/oonfeeWRT/releases/tag/${tag}`,
    update_available: true,
    checked_at: '2026-09-18T12:00:00Z',
    next_check_at: '2026-09-19T00:00:00Z',
    message: 'A newer published stable release is available.',
  }
}

// The shell no longer renders a heading per screen: the top bar's <h1> is the only
// one, so the mocked screens above print plain text and every heading query below
// finds the shell's.
const avatarButton = () => screen.getByRole('button', { name: /^Account menu: / })
/** Opens the avatar popover if it is closed, and returns it. */
function openAvatarMenu() {
  const button = avatarButton()
  if (button.getAttribute('aria-expanded') !== 'true') fireEvent.click(button)
  return screen.getByRole('dialog', { name: 'Account' })
}
/** Deep-links to Devices and opens the first device's panel (modal below 1280 px; the test window has no matchMedia); returns the panel. */
async function openDevicePanel() {
  window.history.replaceState(null, '', '/devices')
  signedIn()
  mocks.api.devices.mockResolvedValue({ devices: [{
    id: 7, mac: '02:00:00:00:00:07', name: 'Studio gateway', host: '192.0.2.7', role: 'gateway', adopted: true, adopted_at: 1,
    class: null, firmware: '24.10', last_seen: 1, poll_state: 'ok', status: 'online',
  }] })
  render(<App />)
  fireEvent.click(await screen.findByText('Studio gateway'))
  return screen.findByRole('dialog', { name: 'Studio gateway' })
}
const signOutButton = () => within(openAvatarMenu()).getByRole('button', { name: 'Sign out' })
const railItems = () => Array.from(document.querySelectorAll<HTMLElement>('[data-rail-item]'))
const railNames = () => railItems().map((item) => item.getAttribute('aria-label'))
const settle = (ms = 20) => act(async () => { await new Promise((resolve) => setTimeout(resolve, ms)) })

// System theme: window.matchMedia stubbed so "System" is deterministic and can change live.
const originalMatchMedia = window.matchMedia
let systemDark = true
const systemListeners = new Set<() => void>()
function stubSystemTheme(dark: boolean) {
  systemDark = dark
  systemListeners.clear()
  window.matchMedia = ((query: string) => ({
    media: query,
    get matches() { return systemDark },
    addEventListener: (_type: string, listener: () => void) => systemListeners.add(listener),
    removeEventListener: (_type: string, listener: () => void) => systemListeners.delete(listener),
  })) as unknown as typeof window.matchMedia
}
function changeSystemTheme(dark: boolean) {
  systemDark = dark
  act(() => { systemListeners.forEach((listener) => listener()) })
}
afterEach(() => {
  window.matchMedia = originalMatchMedia
  document.documentElement.removeAttribute('data-theme')
})

function resetApp() {
  vi.clearAllMocks()
  window.localStorage.clear()
  window.history.replaceState(null, '', '/')
  mocks.radioCrash = false
  mocks.api.logout.mockResolvedValue({ ok: true })
  mocks.api.updates.mockResolvedValue({
    state: 'unknown', current_version: 'dev', update_available: false,
    message: 'Development build.',
  })
  mocks.api.clients.mockResolvedValue({
    clients: [], total: 0, limit: 50, offset: 0, facets: { presence: [], connection: [], scope: [] }, note: '', scope_note: '',
  })
}

describe('App session boundaries', () => {
  beforeEach(resetApp)

  it('shows controller bootstrap failures instead of guessing that sign-in mode is valid', async () => {
    mocks.api.setupState.mockRejectedValueOnce(new Error('controller offline'))
    render(<App />)

    expect(await screen.findByRole('heading', { name: 'oonfeeWRT is unavailable' })).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Sign in' })).toBeNull()

    mocks.api.setupState.mockResolvedValue({ needs_setup: false })
    mocks.api.session.mockRejectedValue(new ApiError(401, 'not signed in'))
    fireEvent.click(screen.getByRole('button', { name: 'Retry connection' }))
    expect(await screen.findByRole('button', { name: 'Sign in' })).toBeTruthy()
  })

  it('does not swallow non-authentication session failures', async () => {
    mocks.api.setupState.mockResolvedValue({ needs_setup: false })
    mocks.api.session.mockRejectedValue(new ApiError(503, 'database unavailable'))
    render(<App />)

    expect(await screen.findByText('database unavailable')).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Sign in' })).toBeNull()
  })

  it('preserves a deep link through bootstrap and sign-in', async () => {
    window.history.replaceState(null, '', '/topology')
    mocks.api.setupState.mockResolvedValue({ needs_setup: false })
    mocks.api.session.mockRejectedValue(new ApiError(401, 'not signed in'))
    mocks.api.login.mockResolvedValue({
      admin_id: 1,
      username: 'admin',
      role: 'owner',
      role_label: 'Owner',
      csrf: 'token',
      reauthenticated_until: null,
    })
    mocks.api.dashboard.mockResolvedValue({ devices: {}, recent_events: [], recent_alert_events: [] })
    mocks.api.devices.mockResolvedValue({ devices: [] })
    render(<App />)

    fireEvent.change(await screen.findByLabelText('Username'), { target: { value: 'admin' } })
    fireEvent.change(screen.getByLabelText('Password'), { target: { value: 'controller password' } })
    fireEvent.click(screen.getByRole('button', { name: 'Sign in' }))

    expect(await screen.findByRole('heading', { name: 'Topology' })).toBeTruthy()
    expect(window.location.pathname).toBe('/topology')
    expect(screen.queryByText('dashboard data')).toBeNull()
  })

  it('opens the full Topology workspace from the Dashboard', async () => {
    signedIn()
    render(<App />)

    fireEvent.click(await screen.findByRole('button', { name: 'Open topology' }))
    expect(await screen.findByRole('heading', { name: 'Topology' })).toBeTruthy()
    expect(window.location.pathname).toBe('/topology')
  })

  it('shows the failure and a retry where the dashboard will be after a failed first request, and refetches on Retry', async () => {
    signedIn()
    mocks.api.dashboard.mockRejectedValueOnce(new Error('controller unreachable'))
    render(<App />)

    expect(await screen.findByText('skeleton error: controller unreachable')).toBeTruthy()
    expect(screen.queryByText('Dashboard refresh failed', { exact: false })).toBeNull()
    const calls = mocks.api.dashboard.mock.calls.length

    fireEvent.click(screen.getByRole('button', { name: 'Retry dashboard' }))
    expect(await screen.findByText('dashboard data')).toBeTruthy()
    expect(mocks.api.dashboard.mock.calls.length).toBe(calls + 1)
  })

  it('opens Insights from navigation with route, title, and focus', async () => {
    signedIn()
    render(<App />)

    fireEvent.click(await screen.findByRole('button', { name: 'Insights' }))
    const heading = await screen.findByRole('heading', { level: 1, name: 'Insights' })
    await waitFor(() => expect(document.activeElement).toBe(heading))
    expect(window.location.pathname).toBe('/statistics')
    expect(document.title).toBe('Statistics · Insights — oonfeeWRT')
    expect(screen.getByRole('button', { name: 'Insights' }).getAttribute('aria-current')).toBe('page')
    expect(screen.getByRole('tab', { name: 'Statistics' }).getAttribute('aria-selected')).toBe('true')
  })

  it('opens Network Settings from an actionable IPv6 log warning', async () => {
    signedIn()
    render(<App />)

    fireEvent.click(await screen.findByRole('button', { name: 'Insights' }))
    fireEvent.click(await screen.findByRole('tab', { name: 'Logs' }))
    expect(window.location.pathname).toBe('/logs')
    fireEvent.click(await screen.findByRole('button', { name: 'Configure network IPv6' }))

    // The primary network's IPv6 controls are under Networks; the section is in the URL and the trail.
    expect(await screen.findByRole('heading', { level: 1, name: 'Networks' })).toBeTruthy()
    expect(window.location.pathname + window.location.search).toBe('/settings?section=networks')
    expect(screen.getByRole('link', { name: 'Networks' }).getAttribute('aria-current')).toBe('page')
  })

  it('opens Accounts from navigation with its own route, title, and focus', async () => {
    signedIn()
    render(<App />)
    await screen.findByText('dashboard data')

    fireEvent.click(await within(openAvatarMenu()).findByRole('link', { name: 'My account' }))
    const heading = await screen.findByRole('heading', { level: 1, name: 'My account' })
    await waitFor(() => expect(document.activeElement).toBe(heading))
    expect(window.location.pathname).toBe('/accounts')
    expect(document.title).toBe('My account — oonfeeWRT')
    // Accounts has no rail destination: nothing in the rail is current.
    expect(railItems().some((item) => item.hasAttribute('aria-current'))).toBe(false)
    expect(screen.queryAllByRole('tab', { name: 'Manage accounts' })).toHaveLength(0)
    expect(await screen.findByLabelText('Current password')).toBeTruthy()
  })

  it('restores Accounts deep links and follows browser history for a read-only account', async () => {
    window.history.replaceState(null, '', '/accounts')
    signedIn('viewer')
    render(<App />)

    expect(await screen.findByRole('heading', { level: 1, name: 'My account' })).toBeTruthy()
    expect(await screen.findByLabelText('Current password')).toBeTruthy()
    expect(screen.queryByRole('link', { name: 'Manage accounts' })).toBeNull()

    fireEvent.click(screen.getByRole('button', { name: 'Insights' }))
    fireEvent.click(await screen.findByRole('tab', { name: 'Logs' }))
    expect(await screen.findByText('Logs screen')).toBeTruthy()
    expect(window.location.pathname).toBe('/logs')
    act(() => {
      window.history.replaceState(null, '', '/accounts')
      window.dispatchEvent(new PopStateEvent('popstate'))
    })
    const heading = await screen.findByRole('heading', { level: 1, name: 'My account' })
    await waitFor(() => expect(document.activeElement).toBe(heading))
    expect(document.title).toBe('My account — oonfeeWRT')
  })

  it('keeps the authenticated UI when logout fails', async () => {
    signedIn()
    mocks.api.logout.mockRejectedValue(new Error('network down'))
    render(<App />)
    await screen.findByText('dashboard data')

    fireEvent.click(signOutButton())
    expect(await screen.findByText(/Sign out failed: network down\. You are still signed in\./)).toBeTruthy()
    expect(avatarButton().getAttribute('aria-label')).toBe('Account menu: admin, Owner')
    expect(screen.queryByRole('button', { name: 'Sign in' })).toBeNull()
  })

  it('requires an affirmative logout response before clearing local state', async () => {
    signedIn()
    mocks.api.logout.mockResolvedValue({ ok: false })
    render(<App />)
    await screen.findByText('dashboard data')

    fireEvent.click(signOutButton())
    expect(await screen.findByText(/controller did not confirm logout/)).toBeTruthy()
    expect(avatarButton().getAttribute('aria-label')).toBe('Account menu: admin, Owner')
  })

  it('clears protected content only after logout succeeds', async () => {
    signedIn()
    render(<App />)

    expect(await screen.findByText('dashboard data')).toBeTruthy()
    fireEvent.click(signOutButton())
    await waitFor(() => expect(screen.getByRole('button', { name: 'Sign in' })).toBeTruthy())
    expect(screen.queryByText('dashboard data')).toBeNull()
    expect(mocks.live.close).toHaveBeenCalled()
  })

  it('fetches update status independently, marks Settings in both rail modes, and routes the popup CTA', async () => {
    signedIn()
    mocks.api.devices.mockRejectedValue(new Error('inventory offline'))
    mocks.api.updates.mockResolvedValue(updateAvailable())
    render(<App />)

    const dialog = await screen.findByRole('dialog', { name: 'A newer oonfeeWRT version is available' })
    const settings = screen.getByRole('button', { name: 'Settings' })
    const dot = () => settings.querySelector('.controller-update-nav-dot')
    expect(settings.getAttribute('aria-describedby')).toBe('controller-update-navigation-status')
    expect(document.getElementById('controller-update-navigation-status')?.textContent).toMatch(/Controller update available: v0\.1\.9/)
    expect(dot()?.getAttribute('aria-hidden')).toBe('true')

    fireEvent.click(screen.getByRole('button', { name: 'Expand navigation' }))
    expect(dot()).toBeTruthy()
    expect(within(settings).getByText('Settings')).toBeTruthy()
    expect(settings.getAttribute('aria-describedby')).toBe('controller-update-navigation-status')

    fireEvent.click(within(dialog).getByRole('button', { name: 'How to update' }))
    // Old: h1 "Settings". New: "Settings / Updates", Updates being the h1.
    const crumbs = await screen.findByRole('navigation', { name: 'Breadcrumb' })
    expect(within(crumbs).getByRole('link', { name: 'Settings' }).getAttribute('href')).toBe('/settings')
    expect(within(crumbs).getByRole('heading', { level: 1, name: 'Updates' })).toBeTruthy()
    expect(screen.getByRole('link', { name: 'Updates' }).getAttribute('aria-current')).toBe('page')
    expect(window.location.pathname + window.location.search).toBe('/settings?section=updates')
    expect(screen.getByText('Update available — v0.1.9')).toBeTruthy()
    expect(dot()).toBeTruthy()
    expect(screen.queryByText(/Device inventory is unavailable/)).toBeNull()
  })

  it('does not let delayed dashboard focus steal focus from the update modal', async () => {
    signedIn()
    let resolveDashboard!: (value: { devices: object; recent_events: never[]; recent_alert_events: never[] }) => void
    mocks.api.dashboard.mockReturnValue(new Promise((resolve) => { resolveDashboard = resolve }))
    mocks.api.updates.mockResolvedValue(updateAvailable())
    render(<App />)

    const close = await screen.findByRole('button', { name: 'Close update notice' })
    close.focus()
    await act(async () => resolveDashboard({ devices: {}, recent_events: [], recent_alert_events: [] }))
    expect(await screen.findByText('dashboard data')).toBeTruthy()
    expect(document.activeElement).toBe(close)
  })

  it('uses manual checks only on request and explains unchanged timestamps', async () => {
    window.history.replaceState(null, '', '/settings?section=updates')
    signedIn()
    mocks.api.updates.mockResolvedValue(updateAvailable())
    mocks.api.checkUpdates.mockResolvedValueOnce(updateAvailable()).mockResolvedValueOnce({
      ...updateAvailable(), checked_at: '2026-09-18T12:01:00Z',
    })
    render(<App />)
    fireEvent.click(await screen.findByRole('button', { name: 'Skip this version' }))
    expect(mocks.api.checkUpdates).not.toHaveBeenCalled()
    fireEvent.click(screen.getByRole('button', { name: 'Check now' }))
    expect(await screen.findByText('Checked a moment ago — try again in a minute.')).toBeTruthy()
    expect(mocks.api.checkUpdates).toHaveBeenCalledOnce()
    expect(mocks.api.updates).toHaveBeenCalledOnce()
    fireEvent.click(screen.getByRole('button', { name: 'Check now' }))
    await waitFor(() => expect(mocks.api.checkUpdates).toHaveBeenCalledTimes(2))
    await waitFor(() => expect(screen.queryByText('Checked a moment ago — try again in a minute.')).toBeNull())
  })

  it('keeps the badge and Updates tab for viewers without opening a dialog', async () => {
    signedIn('viewer')
    mocks.api.updates.mockResolvedValue(updateAvailable())
    render(<App />)
    const settings = await screen.findByRole('button', { name: 'Settings' })
    await waitFor(() => expect(settings.getAttribute('aria-describedby')).toBe('controller-update-navigation-status'))
    expect(screen.queryByRole('dialog')).toBeNull()
    fireEvent.click(settings)
    fireEvent.click(screen.getByRole('link', { name: 'Updates' }))
    expect(screen.getByText(/Ask the deployment owner/)).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Check now' })).toBeNull()
  })

  it('aborts and ignores a late update response after logout', async () => {
    signedIn()
    let resolveUpdates!: (value: ReturnType<typeof updateAvailable>) => void
    mocks.api.updates.mockReturnValue(new Promise((resolve) => { resolveUpdates = resolve }))
    render(<App />)
    await waitFor(() => expect(mocks.api.updates).toHaveBeenCalledOnce())
    const signal = mocks.api.updates.mock.calls[0][0] as AbortSignal

    fireEvent.click(signOutButton())
    expect(await screen.findByRole('button', { name: 'Sign in' })).toBeTruthy()
    expect(signal.aborted).toBe(true)
    await act(async () => resolveUpdates(updateAvailable()))
    expect(screen.queryByRole('dialog', { name: 'A newer oonfeeWRT version is available' })).toBeNull()
    expect(screen.queryByRole('button', { name: 'Settings' })).toBeNull()
  })

  it('opens a deep-linked Updates tab even when inventory fails', async () => {
    window.history.replaceState(null, '', '/settings?section=updates')
    signedIn('viewer')
    mocks.api.devices.mockRejectedValue(new Error('inventory offline'))
    mocks.api.updates.mockResolvedValue({
      state: 'unknown', current_version: 'dev', update_available: false,
      message: 'Development build; no release request was made.',
    })
    render(<App />)

    // Old: h1 "Settings". New: "Settings / Updates", Updates being the h1.
    const crumbs = await screen.findByRole('navigation', { name: 'Breadcrumb' })
    expect(within(crumbs).getByRole('link', { name: 'Settings' }).getAttribute('href')).toBe('/settings')
    expect(within(crumbs).getByRole('heading', { level: 1, name: 'Updates' })).toBeTruthy()
    expect(screen.getByRole('link', { name: 'Updates' }).getAttribute('aria-current')).toBe('page')
    expect(await screen.findByText("Can't tell which version this is")).toBeTruthy()
    expect(screen.queryByText(/Device inventory is unavailable/)).toBeNull()
    await waitFor(() => expect(document.title).toBe('Updates · Settings — oonfeeWRT'))
  })

  it('names the theme control, offers System, Light and Dark, and moves focus on desktop navigation', async () => {
    signedIn()
    stubSystemTheme(true)
    render(<App />)

    await screen.findByText('dashboard data')
    const menu = openAvatarMenu()
    const theme = within(menu).getByRole('group', { name: 'Theme' })
    expect(within(theme).getAllByRole('radio').map((radio) => radio.parentElement?.textContent)).toEqual(['System', 'Light', 'Dark'])
    expect((within(theme).getByRole('radio', { name: 'System' }) as HTMLInputElement).checked).toBe(true)
    expect(screen.getByRole('link', { name: 'Skip to main content' }).getAttribute('href')).toBe('#main-content')
    fireEvent.click(screen.getByRole('button', { name: 'Topology' }))
    const heading = await screen.findByRole('heading', { name: 'Topology' })
    await waitFor(() => expect(document.activeElement).toBe(heading))
    expect(document.title).toBe('Topology — oonfeeWRT')
    expect(window.location.pathname).toBe('/topology')
  })

  it.each([
    ['System', 'system', true, 'dark'],
    ['System', 'system', false, 'light'],
    ['Light', 'light', true, 'light'],
    ['Dark', 'dark', false, 'dark'],
  ])('applies and stores the %s theme choice (system dark: %s)', async (label, stored, systemIsDark, applied) => {
    signedIn()
    stubSystemTheme(systemIsDark)
    render(<App />)
    await screen.findByText('dashboard data')

    fireEvent.click(within(openAvatarMenu()).getByRole('radio', { name: label }))
    expect(document.documentElement.dataset.theme).toBe(applied)
    expect(window.localStorage.getItem('oonfeewrt:theme')).toBe(stored)
    expect((within(openAvatarMenu()).getByRole('radio', { name: label }) as HTMLInputElement).checked).toBe(true)
  })

  it.each([
    ['no stored value', null],
    ['an invalid stored value', 'banana'],
  ])('follows the system theme live with %s', async (_label, stored) => {
    if (stored != null) window.localStorage.setItem('oonfeewrt:theme', stored)
    signedIn()
    stubSystemTheme(true)
    render(<App />)
    await screen.findByText('dashboard data')

    expect(document.documentElement.dataset.theme).toBe('dark')
    expect((within(openAvatarMenu()).getByRole('radio', { name: 'System' }) as HTMLInputElement).checked).toBe(true)
    changeSystemTheme(false)
    expect(document.documentElement.dataset.theme).toBe('light')
  })

  it('keeps an explicit theme when the system theme changes', async () => {
    window.localStorage.setItem('oonfeewrt:theme', 'dark')
    signedIn()
    stubSystemTheme(true)
    render(<App />)
    await screen.findByText('dashboard data')

    changeSystemTheme(false)
    expect(document.documentElement.dataset.theme).toBe('dark')
    expect((within(openAvatarMenu()).getByRole('radio', { name: 'Dark' }) as HTMLInputElement).checked).toBe(true)
  })

  it('restores the selected theme after the app remounts', async () => {
    signedIn()
    stubSystemTheme(true)
    const first = render(<App />)
    await screen.findByText('dashboard data')
    fireEvent.click(within(openAvatarMenu()).getByRole('radio', { name: 'Light' }))
    expect(document.documentElement.dataset.theme).toBe('light')
    first.unmount()

    render(<App />)
    await screen.findByText('dashboard data')
    expect((within(openAvatarMenu()).getByRole('radio', { name: 'Light' }) as HTMLInputElement).checked).toBe(true)
    expect(document.documentElement.dataset.theme).toBe('light')
  })

  it('keeps theme switching usable when preference storage is blocked', async () => {
    signedIn()
    stubSystemTheme(true)
    const get = vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => { throw new Error('blocked') })
    const set = vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => { throw new Error('blocked') })
    try {
      render(<App />)
      await screen.findByText('dashboard data')
      expect(document.documentElement.dataset.theme).toBe('dark')
      fireEvent.click(within(openAvatarMenu()).getByRole('radio', { name: 'Light' }))
      expect((within(openAvatarMenu()).getByRole('radio', { name: 'Light' }) as HTMLInputElement).checked).toBe(true)
      expect(document.documentElement.dataset.theme).toBe('light')
    } finally {
      get.mockRestore()
      set.mockRestore()
    }
  })

  it('mounts and focuses a deep-linked Devices heading before inventory resolves without stealing focus later', async () => {
    window.history.replaceState(null, '', '/devices')
    signedIn()
    let resolveDevices!: (value: { devices: [] }) => void
    mocks.api.devices.mockReturnValue(new Promise((resolve) => {
      resolveDevices = resolve
    }))
    render(<App />)

    const heading = await screen.findByRole('heading', { level: 1, name: 'Devices' })
    expect(screen.getByText('Loading devices…')).toBeTruthy()
    // No count while the first load runs: "0 devices" would be a claim.
    expect(screen.queryByText(/^\d[\d,]* devices?\b/)).toBeNull()
    await waitFor(() => expect(document.activeElement).toBe(heading))

    const adopt = screen.getByRole('button', { name: 'Adopt a device' })
    adopt.focus()
    await act(async () => resolveDevices({ devices: [] }))
    expect(await screen.findByText('0 devices')).toBeTruthy()
    expect(document.activeElement).toBe(adopt)
  })

  it('keeps a deep-linked Devices heading and truthful unavailable state after a first-load failure', async () => {
    window.history.replaceState(null, '', '/devices')
    signedIn()
    mocks.api.devices.mockRejectedValue(new Error('inventory offline'))
    render(<App />)

    const heading = await screen.findByRole('heading', { level: 1, name: 'Devices' })
    expect(await screen.findByText('Couldn’t load devices.')).toBeTruthy()
    expect(screen.queryByText(/^\d[\d,]* devices?\b/)).toBeNull()
    expect(screen.getByText('inventory offline')).toBeTruthy()
    await waitFor(() => expect(document.activeElement).toBe(heading))
  })

  it('does not overlap global refreshes or let a stalled device request block the dashboard', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    try {
      signedIn()
      let resolveDashboard!: (value: { devices: object; recent_events: never[]; recent_alert_events: never[] }) => void
      const pendingDashboard = new Promise<{ devices: object; recent_events: never[]; recent_alert_events: never[] }>((resolve) => {
        resolveDashboard = resolve
      })
      mocks.api.dashboard
        .mockReturnValueOnce(pendingDashboard)
        .mockResolvedValue({ devices: {}, recent_events: [], recent_alert_events: [] })
      mocks.api.devices.mockReturnValue(new Promise(() => {}))
      const view = render(<App />)

      await waitFor(() => {
        expect(mocks.api.dashboard).toHaveBeenCalledTimes(1)
        expect(mocks.api.devices).toHaveBeenCalledTimes(1)
      })
      act(() => vi.advanceTimersByTime(90_000))
      expect(mocks.api.dashboard).toHaveBeenCalledTimes(1)
      expect(mocks.api.devices).toHaveBeenCalledTimes(1)

      await act(async () => {
        resolveDashboard({ devices: {}, recent_events: [], recent_alert_events: [] })
      })
      expect(await screen.findByText('dashboard data')).toBeTruthy()

      act(() => vi.advanceTimersByTime(30_000))
      await waitFor(() => expect(mocks.api.dashboard).toHaveBeenCalledTimes(2))
      expect(mocks.api.devices).toHaveBeenCalledTimes(1)

      const deviceSignal = mocks.api.devices.mock.calls[0][0] as AbortSignal
      view.unmount()
      expect(deviceSignal.aborted).toBe(true)
    } finally {
      vi.useRealTimers()
    }
  })

  it('marks Insights while an alert incident is open and keeps the mark when a later load fails', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    try {
      signedIn()
      const alerts = (open: number) => ({ rules: [], incidents: [], evaluated_at: null, counts: { open_incidents: open },
        delivery: { configured: false, enabled: false, host: '', last_attempt_at: null, last_success_at: null, last_error: '' } })
      mocks.api.alerts.mockResolvedValueOnce(alerts(2)).mockRejectedValueOnce(new Error('alerts offline')).mockResolvedValue(alerts(0))
      render(<App />)
      const insights = await screen.findByRole('button', { name: 'Insights' })
      await waitFor(() => expect(insights.querySelector('.app-nav-alert-dot')).toBeTruthy())
      expect(insights.getAttribute('aria-describedby')).toBe('insights-incident-status')
      expect(document.getElementById('insights-incident-status')?.textContent).toBe('2 alert incidents are open')
      // Below 720 px the rail is a closed drawer: the button that opens it carries the same mark and description.
      const menu = screen.getByRole('button', { name: 'Open navigation' })
      expect(menu.querySelector('.app-nav-alert-dot')).toBeTruthy()
      expect(menu.getAttribute('aria-describedby')).toBe('insights-incident-status')

      // Missing evidence is not a recovery: the failed reload leaves the mark.
      act(() => vi.advanceTimersByTime(60_000))
      await waitFor(() => expect(mocks.api.alerts).toHaveBeenCalledTimes(2))
      await settle()
      expect(insights.querySelector('.app-nav-alert-dot')).toBeTruthy()

      // A load that reports none clears it.
      act(() => vi.advanceTimersByTime(60_000))
      await waitFor(() => expect(insights.querySelector('.app-nav-alert-dot')).toBeNull())
      expect(insights.hasAttribute('aria-describedby')).toBe(false)
    } finally {
      vi.useRealTimers()
    }
  })

  it('lets only the newest alert load set the Insights mark, and leaves polling to the Alerts screen while it is open', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    try {
      signedIn()
      let releaseShellPoll: (value: unknown) => void = () => {}
      mocks.api.alerts.mockImplementationOnce(() => new Promise((resolve) => { releaseShellPoll = resolve }))
      render(<App />)
      const insights = await screen.findByRole('button', { name: 'Insights' })
      await waitFor(() => expect(mocks.api.alerts).toHaveBeenCalledTimes(1))

      fireEvent.click(insights)
      fireEvent.click(await screen.findByRole('tab', { name: 'Alerts' }))
      // The screen's newer load reports recovery; then the shell's older poll arrives saying one is open.
      fireEvent.click(await screen.findByRole('button', { name: 'Screen load reports recovery' }))
      await act(async () => releaseShellPoll({ rules: [], incidents: [], evaluated_at: null, counts: { open_incidents: 1 },
        delivery: { configured: false, enabled: false, host: '', last_attempt_at: null, last_success_at: null, last_error: '' } }))
      await settle()
      expect(insights.querySelector('.app-nav-alert-dot')).toBeNull()

      act(() => vi.advanceTimersByTime(60_000))
      await settle()
      expect(mocks.api.alerts).toHaveBeenCalledTimes(1)
    } finally {
      vi.useRealTimers()
    }
  })

  it('renders accessible SVG navigation and persists its expanded state per controller account', async () => {
    signedIn()
    render(<App />)

    const navigation = await screen.findByRole('navigation', { name: 'Main navigation' })
    expect(navigation.getAttribute('data-expanded')).toBe('false')
    const destinations = ['Dashboard', 'Devices', 'Clients', 'Topology', 'Radios', 'Policy', 'Insights', 'Settings']
    for (const name of destinations) {
      const button = within(navigation).getByRole('button', { name })
      expect(button.querySelector('svg')?.getAttribute('width')).toBe('24')
      expect(button.classList.contains('app-nav-item')).toBe(true)
      // Collapsed, the name is only the aria-label; the tooltip shows it on hover and focus.
      expect(button.textContent).toBe('')
    }
    expect(within(navigation).queryByRole('button', { name: 'Firmware' })).toBeNull()
    expect(within(navigation).queryByRole('button', { name: 'Integrations' })).toBeNull()
    expect(screen.getByRole('button', { name: 'Dashboard' }).getAttribute('aria-current')).toBe('page')

    const expand = screen.getByRole('button', { name: 'Expand navigation' })
    expect(expand.getAttribute('aria-expanded')).toBe('false')
    fireEvent.click(expand)

    expect(screen.getByRole('button', { name: 'Collapse navigation' }).getAttribute('aria-expanded')).toBe('true')
    expect(navigation.getAttribute('data-expanded')).toBe('true')
    for (const name of destinations) expect(within(within(navigation).getByRole('button', { name })).getByText(name)).toBeTruthy()
    const key = `oonfeewrt:navigation:expanded:${encodeURIComponent(window.location.origin)}:admin`
    expect(window.localStorage.getItem(key)).toBe('true')
  })

  it.each([
    ['/firmware', 'Firmware', 'Firmware inventory'],
    ['/integrations', 'Integrations', 'Integration connections'],
    ['/settings?section=firmware', 'Firmware', 'Firmware inventory'],
    ['/settings?section=integrations', 'Integrations', 'Integration connections'],
  ])('opens %s inside Settings without restoring a standalone sidebar item', async (path, tab, heading) => {
    signedIn()
    window.history.replaceState(null, '', path)
    render(<App />)
    // Old: the top-bar h1 was "Settings". New: "Settings / <section>", the section being the h1.
    const crumbs = await screen.findByRole('navigation', { name: 'Breadcrumb' })
    expect(within(crumbs).getByRole('link', { name: 'Settings' }).getAttribute('href')).toBe('/settings')
    expect(within(crumbs).getByRole('heading', { level: 1, name: tab })).toBeTruthy()
    expect(await screen.findByRole('heading', { name: heading })).toBeTruthy()
    expect(screen.getByRole('link', { name: tab }).getAttribute('aria-current')).toBe('page')
    expect(screen.getByRole('button', { name: 'Settings' }).getAttribute('aria-current')).toBe('page')
    await waitFor(() => expect(document.title).toBe(`${tab} · Settings — oonfeeWRT`))
    // No rail item of its own (below 720 px the section list has a toggle named after the section, outside the rail).
    expect(within(screen.getByRole('navigation', { name: 'Main navigation' })).queryByRole('button', { name: tab })).toBeNull()
  })

  it('updates Settings URLs and follows history without losing the selected section', async () => {
    signedIn()
    window.history.replaceState(null, '', '/settings?section=firmware')
    render(<App />)
    fireEvent.click(await screen.findByRole('link', { name: 'Integrations' }))
    expect(window.location.pathname + window.location.search).toBe('/settings?section=integrations')
    expect(await screen.findByRole('heading', { name: 'Integration connections' })).toBeTruthy()
    act(() => {
      window.history.replaceState(null, '', '/settings?section=firmware')
      window.dispatchEvent(new PopStateEvent('popstate'))
    })
    expect(await screen.findByRole('heading', { name: 'Firmware inventory' })).toBeTruthy()
    expect(screen.getByRole('link', { name: 'Firmware' }).getAttribute('aria-current')).toBe('page')
    fireEvent.click(within(openAvatarMenu()).getByRole('link', { name: 'My account' }))
    expect(await screen.findByRole('heading', { level: 1, name: 'My account' })).toBeTruthy()
    expect(window.location.pathname).toBe('/accounts')
  })

  it('restores only the signed-in account navigation preference', async () => {
    const adminKey = `oonfeewrt:navigation:expanded:${encodeURIComponent(window.location.origin)}:admin`
    window.localStorage.setItem(adminKey, 'true')
    signedIn('viewer')
    const first = render(<App />)

    expect(await screen.findByRole('button', { name: 'Expand navigation' })).toBeTruthy()
    first.unmount()

    signedIn('admin')
    render(<App />)
    expect(await screen.findByRole('button', { name: 'Collapse navigation' })).toBeTruthy()
  })

  it('keeps navigation available when one screen fails to render', async () => {
    signedIn()
    mocks.radioCrash = true
    render(<App />)

    fireEvent.click(await screen.findByRole('button', { name: 'Radios' }))
    expect(await screen.findByRole('heading', { level: 2, name: 'Radios unavailable' })).toBeTruthy()
    expect(screen.getByRole('alert').textContent).toMatch(/radio fixture failed/)
    expect(screen.getByRole('button', { name: 'Dashboard' })).toBeTruthy()

    mocks.radioCrash = false
    fireEvent.click(screen.getByRole('button', { name: 'Retry screen' }))
    expect(await screen.findByText('Radios screen')).toBeTruthy()
  })

  it('keeps Accounts available independently when the device inventory fails', async () => {
    signedIn()
    mocks.api.devices.mockRejectedValue(new Error('inventory offline'))
    render(<App />)

    fireEvent.click(await screen.findByRole('button', { name: 'Settings' }))
    expect((await screen.findByRole('alert')).textContent).toMatch(/Device inventory is unavailable: inventory offline/)
    expect(screen.queryByLabelText('Current password')).toBeNull()

    fireEvent.click(within(openAvatarMenu()).getByRole('link', { name: 'My account' }))
    expect(await screen.findByRole('heading', { level: 1, name: 'My account' })).toBeTruthy()
    expect(await screen.findByRole('link', { name: 'Manage accounts' })).toBeTruthy()
    expect(await screen.findByLabelText('Current password')).toBeTruthy()
    expect(screen.queryByRole('alert')).toBeNull()
  })
})

describe('Shell navigation', () => {
  beforeEach(resetApp)

  it('offers the eight destinations in order, with Settings last', async () => {
    signedIn()
    render(<App />)
    await screen.findByText('dashboard data')

    const navigation = screen.getByRole('navigation', { name: 'Main navigation' })
    expect(railNames()).toEqual(['Dashboard', 'Devices', 'Clients', 'Topology', 'Radios', 'Policy', 'Insights', 'Settings'])
    expect(railItems().every((item) => navigation.contains(item))).toBe(true)
    expect(railItems().filter((item) => item.getAttribute('aria-current') === 'page').map((item) => item.getAttribute('aria-label'))).toEqual(['Dashboard'])
  })

  it('is one tab stop that Up, Down, Home and End move through', async () => {
    signedIn()
    render(<App />)
    await screen.findByText('dashboard data')

    const stops = () => railItems().filter((item) => item.getAttribute('tabindex') === '0').map((item) => item.getAttribute('aria-label'))
    const press = (key: string) => fireEvent.keyDown(document.activeElement as HTMLElement, { key })
    const focused = () => (document.activeElement as HTMLElement).getAttribute('aria-label')
    expect(stops()).toEqual(['Dashboard'])

    railItems()[0].focus()
    press('ArrowDown')
    expect([focused(), stops()]).toEqual(['Devices', ['Devices']])
    press('ArrowUp')
    press('ArrowUp')
    expect([focused(), stops()]).toEqual(['Settings', ['Settings']])
    press('ArrowDown')
    expect([focused(), stops()]).toEqual(['Dashboard', ['Dashboard']])
    press('End')
    expect([focused(), stops()]).toEqual(['Settings', ['Settings']])
    press('Home')
    expect([focused(), stops()]).toEqual(['Dashboard', ['Dashboard']])

    // Choosing a destination makes the current page's item the tab stop again.
    press('ArrowDown')
    press('ArrowDown')
    expect(focused()).toBe('Clients')
    fireEvent.click(document.activeElement as HTMLElement)
    expect(window.location.pathname).toBe('/clients')
    expect(stops()).toEqual(['Clients'])
  })

  it('sends /insights to the first Insights tab', async () => {
    window.history.replaceState(null, '', '/insights')
    signedIn()
    render(<App />)

    expect(await screen.findByRole('heading', { level: 1, name: 'Insights' })).toBeTruthy()
    expect(window.location.pathname).toBe('/statistics')
    expect(screen.getByRole('tab', { name: 'Statistics' }).getAttribute('aria-selected')).toBe('true')
    expect(screen.getByRole('button', { name: 'Insights' }).getAttribute('aria-current')).toBe('page')
    await waitFor(() => expect(document.title).toBe('Statistics · Insights — oonfeeWRT'))
  })

  it('gives each Insights tab its own URL, title and panel while the one h1 stays Insights', async () => {
    window.history.replaceState(null, '', '/statistics')
    signedIn()
    render(<App />)

    const tablist = await screen.findByRole('tablist', { name: 'Insights sections' })
    expect(within(tablist).getAllByRole('tab').map((tab) => tab.textContent)).toEqual(['Statistics', 'Reports', 'Alerts', 'Logs'])
    for (const [name, path] of [['Reports', '/reports'], ['Alerts', '/alerts'], ['Logs', '/logs'], ['Statistics', '/statistics']]) {
      const tab = within(tablist).getByRole('tab', { name })
      expect(tab.getAttribute('href')).toBe(path)
      fireEvent.click(tab)
      expect(window.location.pathname).toBe(path)
      expect(tab.getAttribute('aria-selected')).toBe('true')
      expect(within(tablist).getAllByRole('tab').filter((other) => other.getAttribute('aria-selected') === 'true')).toEqual([tab])
      await waitFor(() => expect(document.title).toBe(`${name} · Insights — oonfeeWRT`))
      const panel = screen.getByRole('tabpanel')
      expect(panel.id).toBe('insights-panel')
      expect(tab.getAttribute('aria-controls')).toBe('insights-panel')
      expect(panel.getAttribute('aria-labelledby')).toBe(tab.id)
      expect(within(panel).getByText(`${name} screen`)).toBeTruthy()
      expect(screen.getAllByRole('heading', { level: 1 }).map((h) => h.textContent)).toEqual(['Insights'])
    }
  })

  it('moves between Insights tabs with Left, Right, Home and End and keeps the focus on the tab strip', async () => {
    window.history.replaceState(null, '', '/statistics')
    signedIn()
    render(<App />)
    const heading = await screen.findByRole('heading', { level: 1, name: 'Insights' })
    await waitFor(() => expect(document.activeElement).toBe(heading))

    const tab = (name: string) => screen.getByRole('tab', { name })
    const press = async (from: string, key: string, to: string, path: string) => {
      tab(from).focus()
      fireEvent.keyDown(tab(from), { key })
      await waitFor(() => expect(document.activeElement).toBe(tab(to)))
      expect(window.location.pathname).toBe(path)
      expect(tab(to).getAttribute('aria-selected')).toBe('true')
    }
    await press('Statistics', 'ArrowRight', 'Reports', '/reports')
    await press('Reports', 'End', 'Logs', '/logs')
    await press('Logs', 'ArrowRight', 'Statistics', '/statistics')
    await press('Statistics', 'ArrowLeft', 'Logs', '/logs')
    await press('Logs', 'Home', 'Statistics', '/statistics')
    // Only the selected tab is a tab stop.
    expect(screen.getAllByRole('tab').filter((t) => t.getAttribute('tabindex') === '0')).toEqual([tab('Statistics')])
    // Moving between tabs never sends the focus back up to the h1.
    await settle()
    expect(document.activeElement).toBe(tab('Statistics'))
  })

  it('/adopt is Devices with the adoption sheet open: Devices keeps the heading and the rail mark', async () => {
    window.history.replaceState(null, '', '/adopt')
    signedIn()
    render(<App />)

    expect(await screen.findByRole('heading', { level: 1, name: 'Devices' })).toBeTruthy()
    expect(screen.queryByRole('navigation', { name: 'Breadcrumb' })).toBeNull()
    expect(await screen.findByText('Adopt screen')).toBeTruthy()
    expect(document.title).toBe('Adopt a device — oonfeeWRT')
    expect(railItems().find((item) => item.hasAttribute('aria-current'))?.getAttribute('aria-label')).toBe('Devices')
    expect(window.location.pathname).toBe('/adopt')
  })

  it('the Adopt a device button opens the sheet over the list with its own history entry; Back closes it', async () => {
    window.history.replaceState(null, '', '/devices?status=offline')
    signedIn()
    render(<App />)
    const open = await screen.findByRole('button', { name: 'Adopt a device' })
    fireEvent.click(open)
    expect(window.location.pathname).toBe('/adopt')
    expect(await screen.findByText('Adopt screen')).toBeTruthy()
    expect(screen.getByRole('heading', { level: 1, name: 'Devices' })).toBeTruthy()
    act(() => {
      window.history.replaceState(null, '', '/devices?status=offline')
      window.dispatchEvent(new PopStateEvent('popstate'))
    })
    await waitFor(() => expect(screen.queryByText('Adopt screen')).toBeNull())
    expect(window.location.pathname + window.location.search).toBe('/devices?status=offline')
  })

  it('names an open device in the top bar as Devices / <device name>, with a link that closes the panel', async () => {
    window.history.replaceState(null, '', '/devices')
    signedIn()
    mocks.api.devices.mockResolvedValue({ devices: [{
      id: 7, mac: '02:00:00:00:00:07', name: 'Studio gateway', host: '192.0.2.7', role: 'gateway', adopted: true, adopted_at: 1,
      class: null, firmware: '24.10', last_seen: 1, poll_state: 'ok', status: 'online',
    }] })
    render(<App />)
    expect(screen.queryByRole('navigation', { name: 'Breadcrumb' })).toBeNull()
    expect((await screen.findByRole('heading', { level: 1, name: 'Devices' })).closest('nav')).toBeNull()

    fireEvent.click(await screen.findByText('Studio gateway'))
    const crumbs = await screen.findByRole('navigation', { name: 'Breadcrumb' })
    const link = within(crumbs).getByRole('link', { name: 'Devices' })
    expect(link.getAttribute('href')).toBe('/devices')
    expect(within(crumbs).getByRole('heading', { level: 1, name: 'Studio gateway' }).getAttribute('aria-current')).toBe('page')
    expect(crumbs.textContent).not.toContain('Workspace')
    expect(document.querySelectorAll('h1')).toHaveLength(1)
    expect(screen.getByRole('dialog', { name: 'Studio gateway' })).toBeTruthy()

    // A modified click is the browser's (a new tab); the panel stays.
    expect(fireEvent.click(link, { ctrlKey: true })).toBe(true)
    expect(screen.getByRole('dialog', { name: 'Studio gateway' })).toBeTruthy()

    fireEvent.click(link)
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(screen.queryByRole('navigation', { name: 'Breadcrumb' })).toBeNull()
    expect(window.location.pathname).toBe('/devices')
    const heading = await screen.findByRole('heading', { level: 1, name: 'Devices' })
    await waitFor(() => expect(document.activeElement).toBe(heading))
  })

  it('closes the device breadcrumb with the panel itself, leaving the plain Devices title', async () => {
    window.history.replaceState(null, '', '/devices')
    signedIn()
    mocks.api.devices.mockResolvedValue({ devices: [{
      id: 7, mac: '02:00:00:00:00:07', name: 'Studio gateway', host: '192.0.2.7', role: 'gateway', adopted: true, adopted_at: 1,
      class: null, firmware: '24.10', last_seen: 1, poll_state: 'ok', status: 'online',
    }] })
    render(<App />)
    fireEvent.click(await screen.findByText('Studio gateway'))
    await screen.findByRole('navigation', { name: 'Breadcrumb' })
    fireEvent.click(screen.getByRole('button', { name: 'Close' }))
    await waitFor(() => expect(screen.queryByRole('navigation', { name: 'Breadcrumb' })).toBeNull())
    expect(screen.getByRole('heading', { level: 1, name: 'Devices' })).toBeTruthy()
  })

  it('names the Settings section as Settings / <section>, with a link back that opens the default section', async () => {
    window.history.replaceState(null, '', '/settings')
    signedIn()
    render(<App />)
    expect((await screen.findByRole('heading', { level: 1, name: 'Settings' })).closest('nav')).toBeNull()

    fireEvent.click(screen.getByRole('link', { name: 'Firmware' }))
    const crumbs = await screen.findByRole('navigation', { name: 'Breadcrumb' })
    const link = within(crumbs).getByRole('link', { name: 'Settings' })
    expect(link.getAttribute('href')).toBe('/settings')
    expect(within(crumbs).getByRole('heading', { level: 1, name: 'Firmware' }).getAttribute('aria-current')).toBe('page')
    expect(crumbs.textContent).not.toContain('Workspace')
    expect(document.querySelectorAll('h1')).toHaveLength(1)
    expect(window.location.search).toBe('?section=firmware')

    fireEvent.click(link)
    expect(window.location.pathname + window.location.search).toBe('/settings')
    expect(screen.queryByRole('navigation', { name: 'Breadcrumb' })).toBeNull()
    expect(screen.getByRole('link', { name: 'Site' }).getAttribute('aria-current')).toBe('page')
    const heading = await screen.findByRole('heading', { level: 1, name: 'Settings' })
    await waitFor(() => expect(document.activeElement).toBe(heading))
    expect(document.title).toBe('Settings — oonfeeWRT')
  })

  it('shows each Settings section the user can open as the current level of the trail', async () => {
    window.history.replaceState(null, '', '/settings')
    signedIn()
    render(<App />)
    await screen.findByRole('heading', { level: 1, name: 'Settings' })
    for (const tab of ['Updates', 'Integrations', 'Firmware']) {
      fireEvent.click(screen.getByRole('link', { name: tab }))
      const crumbs = await screen.findByRole('navigation', { name: 'Breadcrumb' })
      expect(within(crumbs).getByRole('heading', { level: 1, name: tab })).toBeTruthy()
    }
  })

  it.each([
    ['/devices', 'Devices'],
    ['/clients', 'Clients'],
    ['/topology', 'Topology'],
    ['/radios', 'Radios'],
    ['/statistics', 'Insights'],
    ['/reports', 'Insights'],
    ['/alerts', 'Insights'],
    ['/logs', 'Insights'],
    ['/adopt', 'Devices'],
    ['/accounts', 'My account'],
    ['/settings', 'Settings'],
  ])('renders exactly one h1 on %s, in the top bar', async (path, title) => {
    window.history.replaceState(null, '', path)
    signedIn()
    render(<App />)
    await screen.findByRole('heading', { level: 1, name: title })
    await settle(50)

    const headings = Array.from(document.querySelectorAll('h1'))
    expect(headings.map((h) => h.textContent)).toEqual([title])
    expect(headings[0].closest('header.app-topbar')).toBeTruthy()
  })

  it('renders exactly one h1 on /, the dashboard headline, with the top bar naming the screen as plain text', async () => {
    signedIn()
    render(<App />)
    await screen.findByRole('heading', { level: 1, name: 'dashboard data' })
    await settle(50)

    const headings = Array.from(document.querySelectorAll('h1'))
    expect(headings.map((h) => h.textContent)).toEqual(['dashboard data'])
    expect(headings[0].closest('header.app-topbar')).toBeNull()
    expect(within(screen.getByRole('banner')).getByText('Dashboard').closest('h1')).toBeNull()
    expect(document.activeElement).toBe(headings[0])
  })

  it('opens a drawer on a narrow screen with the focus inside, and Escape or the scrim closes it and returns the focus', async () => {
    signedIn()
    render(<App />)
    await screen.findByText('dashboard data')
    await settle()

    const navigation = screen.getByRole('navigation', { name: 'Main navigation' })
    const menuButton = () => screen.getByRole('button', { name: 'Open navigation' })
    expect(navigation.getAttribute('data-mobile-open')).toBe('false')
    expect(menuButton().getAttribute('aria-expanded')).toBe('false')
    expect(screen.queryByRole('button', { name: 'Dismiss navigation' })).toBeNull()

    menuButton().focus()
    fireEvent.click(menuButton())
    expect(navigation.getAttribute('data-mobile-open')).toBe('true')
    expect(menuButton().getAttribute('aria-expanded')).toBe('true')
    expect(navigation.contains(document.activeElement)).toBe(true)
    expect(within(navigation).getAllByRole('button', { name: /^(Dashboard|Devices|Clients|Topology|Radios|Policy|Insights|Settings)$/ })).toHaveLength(8)

    fireEvent.keyDown(document.activeElement as HTMLElement, { key: 'Escape' })
    expect(navigation.getAttribute('data-mobile-open')).toBe('false')
    await waitFor(() => expect(document.activeElement).toBe(menuButton()))

    fireEvent.click(menuButton())
    expect(navigation.getAttribute('data-mobile-open')).toBe('true')
    fireEvent.click(screen.getByRole('button', { name: 'Dismiss navigation' }))
    expect(navigation.getAttribute('data-mobile-open')).toBe('false')
    await waitFor(() => expect(document.activeElement).toBe(menuButton()))

    fireEvent.click(menuButton())
    fireEvent.click(within(navigation).getByRole('button', { name: 'Topology' }))
    expect(navigation.getAttribute('data-mobile-open')).toBe('false')
    expect(window.location.pathname).toBe('/topology')
  })

  it('opened over a device panel, the drawer takes Escape first: the panel stays, and its own Escape then closes it', async () => {
    const panel = await openDevicePanel()
    const navigation = screen.getByRole('navigation', { name: 'Main navigation' })

    fireEvent.click(screen.getByRole('button', { name: 'Open navigation' }))
    expect(navigation.getAttribute('data-mobile-open')).toBe('true')
    expect(navigation.contains(document.activeElement)).toBe(true)
    // The panel sits in the inert page: Tab belongs to the drawer.
    expect(fireEvent.keyDown(document.activeElement as HTMLElement, { key: 'Tab' })).toBe(true)
    expect(navigation.contains(document.activeElement)).toBe(true)

    fireEvent.keyDown(document.activeElement as HTMLElement, { key: 'Escape' })
    expect(navigation.getAttribute('data-mobile-open')).toBe('false')
    expect(panel.isConnected).toBe(true)

    fireEvent.keyDown(document.body, { key: 'Escape' })
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  })
})

describe('The apply bar', () => {
  beforeEach(() => {
    window.history.replaceState(null, '', '/')
  })
  const barRegion = () => screen.queryByRole('region', { name: 'Router changes' })

  it('appears on every screen once a desired-state edit is saved, at the bottom of the content area, not over the rail', async () => {
    signedIn()
    render(<App />)
    await screen.findByText('dashboard data')
    expect(barRegion()).toBeNull()

    act(() => notifyStaged())
    expect(await screen.findByText('Settings changed. Nothing has been sent to a device.')).toBeTruthy()
    expect(barRegion()!.closest('.app-workspace')).toBeTruthy()
    expect(barRegion()!.closest('.app-rail')).toBeNull()
    expect(barRegion()!.closest('.app-body')).toBeNull()

    const rail = () => within(screen.getByRole('navigation', { name: 'Main navigation' }))
    for (const name of ['Devices', 'Clients', 'Insights', 'Settings']) {
      fireEvent.click(rail().getByRole('button', { name }))
      await waitFor(() => expect(rail().getByRole('button', { name }).getAttribute('aria-current')).toBe('page'))
      expect(barRegion()).toBeTruthy()
    }
  })

  it('gives a read-only account Preview and Apply disabled with the reason, on any screen', async () => {
    signedIn('viewer')
    render(<App />)
    await screen.findByText('dashboard data')
    act(() => notifyStaged())
    const region = await screen.findByRole('region', { name: 'Router changes' })
    expect((within(region).getByRole('button', { name: 'Preview changes' }) as HTMLButtonElement).disabled).toBe(true)
    expect((within(region).getByRole('button', { name: 'Apply' }) as HTMLButtonElement).disabled).toBe(true)
    expect(within(region).getByText(/Your account is read-only here/)).toBeTruthy()
  })

  it('opens the review sheet from the bar, over the page, and puts the page behind it out of reach', async () => {
    signedIn()
    render(<App />)
    await screen.findByText('dashboard data')
    act(() => notifyStaged())
    mocks.api.preview.mockResolvedValue({ site_name: 's', preview_token: 't', devices: [], site_errors: [] })
    fireEvent.click(await screen.findByRole('button', { name: 'Review' }))
    const sheet = await screen.findByRole('dialog', { name: 'Review changes' })
    expect(sheet.getAttribute('aria-modal')).toBe('true')
    await waitFor(() => expect(document.querySelector('#main-content')!.hasAttribute('inert')).toBe(true))
    fireEvent.click(within(sheet).getByRole('button', { name: 'Close' }))
    await waitFor(() => expect(document.querySelector('#main-content')!.hasAttribute('inert')).toBe(false))
  })
})

describe('Avatar menu', () => {
  beforeEach(resetApp)

  it('opens a named disclosure with who is signed in, Account, Theme and Sign out', async () => {
    signedIn()
    render(<App />)
    await screen.findByText('dashboard data')

    const button = avatarButton()
    expect(button.getAttribute('aria-label')).toBe('Account menu: admin, Owner')
    expect(button.getAttribute('aria-haspopup')).toBe('dialog')
    expect(button.getAttribute('aria-expanded')).toBe('false')
    expect(screen.queryByRole('dialog', { name: 'Account' })).toBeNull()

    fireEvent.click(button)
    const menu = screen.getByRole('dialog', { name: 'Account' })
    expect(button.getAttribute('aria-expanded')).toBe('true')
    expect(button.getAttribute('aria-controls')).toBe(menu.id)
    expect(within(menu).getByText('admin')).toBeTruthy()
    expect(within(menu).getByText('Owner')).toBeTruthy()
    expect(within(menu).getByRole('link', { name: 'My account' }).getAttribute('href')).toBe('/accounts')
    expect(within(menu).getByRole('group', { name: 'Theme' })).toBeTruthy()
    expect(within(menu).getByRole('button', { name: 'Sign out' })).toBeTruthy()

    fireEvent.click(button)
    expect(screen.queryByRole('dialog', { name: 'Account' })).toBeNull()
  })

  it('opens Accounts from the Account row and closes', async () => {
    signedIn()
    render(<App />)
    await screen.findByText('dashboard data')

    fireEvent.click(within(openAvatarMenu()).getByRole('link', { name: 'My account' }))
    const heading = await screen.findByRole('heading', { level: 1, name: 'My account' })
    expect(screen.queryByRole('dialog', { name: 'Account' })).toBeNull()
    expect(window.location.pathname).toBe('/accounts')
    await waitFor(() => expect(document.activeElement).toBe(heading))
  })

  it('leaves a modified click on the Account row to the browser', async () => {
    signedIn()
    render(<App />)
    await screen.findByText('dashboard data')

    const link = within(openAvatarMenu()).getByRole('link', { name: 'My account' })
    // fireEvent returns false when the page called preventDefault, i.e. took the click for itself.
    expect(fireEvent.click(link, { ctrlKey: true })).toBe(true)
    expect(fireEvent.click(link, { button: 1 })).toBe(true)
    expect(screen.getByRole('heading', { level: 1 }).textContent).toBe('dashboard data')
    expect(fireEvent.click(link)).toBe(false)
    expect(await screen.findByRole('heading', { level: 1, name: 'My account' })).toBeTruthy()
  })

  it('closes on Escape and returns the focus to the avatar', async () => {
    signedIn()
    render(<App />)
    await screen.findByText('dashboard data')

    const dark = within(openAvatarMenu()).getByRole('radio', { name: 'Dark' })
    dark.focus()
    fireEvent.keyDown(dark, { key: 'Escape' })
    expect(screen.queryByRole('dialog', { name: 'Account' })).toBeNull()
    expect(document.activeElement).toBe(avatarButton())
    expect(avatarButton().getAttribute('aria-expanded')).toBe('false')
  })

  it('offers Comfortable and Compact density, applies the choice to the page and keeps it after a remount', async () => {
    signedIn()
    const first = render(<App />)
    await screen.findByText('dashboard data')
    expect(within(openAvatarMenu()).getByRole('radio', { name: 'Comfortable' })).toHaveProperty('checked', true)
    expect(document.documentElement.dataset.density).toBe('comfortable')

    fireEvent.click(within(openAvatarMenu()).getByRole('radio', { name: 'Compact' }))
    expect(document.documentElement.dataset.density).toBe('compact')
    first.unmount()
    delete document.documentElement.dataset.density

    render(<App />)
    await screen.findByText('dashboard data')
    expect(document.documentElement.dataset.density).toBe('compact')
    expect(within(openAvatarMenu()).getByRole('radio', { name: 'Compact' })).toHaveProperty('checked', true)
  })

  it('opened over a device panel, Escape closes only the menu and Tab walks the menu; the panel closes on its own Escape', async () => {
    const panel = await openDevicePanel()

    const menu = openAvatarMenu()
    avatarButton().focus()
    // Tab is the browser's while focus is in the menu, not the panel's trap pulling it away.
    expect(fireEvent.keyDown(avatarButton(), { key: 'Tab' })).toBe(true)
    const dark = within(menu).getByRole('radio', { name: 'Dark' })
    dark.focus()
    expect(fireEvent.keyDown(dark, { key: 'Tab' })).toBe(true)
    expect(fireEvent.keyDown(dark, { key: 'Tab', shiftKey: true })).toBe(true)
    expect(document.activeElement).toBe(dark)
    expect(screen.getByRole('dialog', { name: 'Account' })).toBe(menu)

    fireEvent.keyDown(dark, { key: 'Escape' })
    expect(screen.queryByRole('dialog', { name: 'Account' })).toBeNull()
    expect(document.activeElement).toBe(avatarButton())
    expect(panel.isConnected).toBe(true)

    // The menu is closed: the panel's trap is back.
    expect(fireEvent.keyDown(avatarButton(), { key: 'Tab' })).toBe(false)
    expect(panel.contains(document.activeElement)).toBe(true)
    fireEvent.keyDown(document.activeElement as HTMLElement, { key: 'Escape' })
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  })

  it('closes on a press outside it', async () => {
    signedIn()
    render(<App />)
    await screen.findByText('dashboard data')

    openAvatarMenu()
    fireEvent.pointerDown(screen.getByRole('main'))
    expect(screen.queryByRole('dialog', { name: 'Account' })).toBeNull()
  })
})

describe('Retired Clean/Full view preference', () => {
  const viewKey = 'oonfeewrt:view'

  beforeEach(resetApp)

  it.each([
    ['/devices', () => screen.findByRole('table', { name: 'Managed devices' })],
    ['/clients', () => screen.findByRole('table', { name: 'Client devices' })],
  ])('renders the full screen at %s whatever a stored "clean" says, and removes the stored value', async (path, shown) => {
    window.localStorage.setItem(viewKey, 'clean')
    window.history.replaceState(null, '', path)
    signedIn()
    const { container } = render(<App />)

    expect(await shown()).toBeTruthy()
    expect(container.querySelector('.clean-page')).toBeNull()
    expect(window.localStorage.getItem(viewKey)).toBeNull()
    expect(document.documentElement.hasAttribute('data-view')).toBe(false)
  })

  it('renders the full Alerts screen with a stored "clean" and removes the stored value', async () => {
    window.localStorage.setItem(viewKey, 'clean')
    window.history.replaceState(null, '', '/alerts')
    signedIn()
    const { container } = render(<App />)

    expect(await screen.findByText('Alerts screen')).toBeTruthy()
    expect(container.querySelector('.clean-page')).toBeNull()
    expect(window.localStorage.getItem(viewKey)).toBeNull()
  })

  it('offers no Clean control in the avatar menu', async () => {
    window.localStorage.setItem(viewKey, 'clean')
    signedIn()
    render(<App />)
    await screen.findByText('dashboard data')

    const menu = openAvatarMenu()
    expect(within(menu).queryByRole('button', { name: /clean|full view/i })).toBeNull()
    expect(within(menu).queryByRole('button', { pressed: true })).toBeNull()
  })

  it('starts normally when preference storage is blocked', async () => {
    signedIn()
    const get = vi.spyOn(window.localStorage, 'getItem').mockImplementation(() => { throw new Error('blocked') })
    const set = vi.spyOn(window.localStorage, 'setItem').mockImplementation(() => { throw new Error('blocked') })
    const remove = vi.spyOn(window.localStorage, 'removeItem').mockImplementation(() => { throw new Error('blocked') })
    try {
      render(<App />)
      expect(await screen.findByText('dashboard data')).toBeTruthy()
      expect(remove).toHaveBeenCalledWith(viewKey)
    } finally {
      get.mockRestore()
      set.mockRestore()
      remove.mockRestore()
    }
  })
})

describe('Authentication target sizing', () => {
  it('keeps setup inputs and the primary action at least 44px tall without horizontal overflow', () => {
    render(<Auth needsSetup onSignedIn={() => {}} />)

    for (const control of [
      screen.getByLabelText('Username'),
      screen.getByLabelText('Password'),
      screen.getByLabelText('Repeat password'),
      screen.getByRole('button', { name: 'Create account' }),
    ]) {
      expect(getComputedStyle(control).minHeight).toBe('44px')
    }
    expect(getComputedStyle(screen.getByRole('button', { name: 'Create account' }).closest('form')!).maxWidth)
      .toBe('100%')
  })
})
