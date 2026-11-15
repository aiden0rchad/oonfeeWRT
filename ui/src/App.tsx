import { Component, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import { api, ApiError, isDemo, onControllerRestart, onUnauthorized } from './lib/api'
import type { ControllerUpdateStatus, Dashboard as DashboardData, Device, SessionInfo } from './lib/api'
import { Auth } from './screens/Auth'
import { Dashboard } from './screens/Dashboard'
import { Statistics } from './screens/Statistics'
import { Reports } from './screens/Reports'
import { Alerts } from './screens/Alerts'
import { Devices } from './screens/Devices'
import { Clients } from './screens/Clients'
import { Logs } from './screens/Logs'
import { Adopt } from './screens/Adopt'
import { Settings } from './screens/Settings'
import type { SettingsTab } from './screens/Settings'
import { AccountsPage } from './screens/AccountsPage'
import { PolicyEngine } from './screens/PolicyEngine'
import { Topology } from './screens/Topology'
import { CleanDashboard } from './screens/clean/CleanDashboard'
import { CleanDevices } from './screens/clean/CleanDevices'
import { CleanClients } from './screens/clean/CleanClients'
import { CleanAlerts } from './screens/clean/CleanAlerts'
import { Radios } from './screens/Radios'
import { Banner, Button } from './components/ui'
import { NavigationIcon } from './components/icons'
import { BrandMark } from './components/BrandMark'
import { ControllerUpdateNotice } from './components/ControllerUpdateNotice'
import { CommandPalette, PaletteTrigger, usePaletteShortcut } from './components/CommandPalette'
import type { PaletteEntry, PaletteTarget } from './lib/paletteSearch'
import type { NavigationIconName } from './components/icons'
import { live } from './lib/live'
import './Shell.css'

type Screen = 'dashboard' | 'statistics' | 'reports' | 'alerts' | 'topology' | 'radios' | 'devices' | 'clients' | 'policy' | 'adopt' | 'settings' | 'accounts' | 'logs'
type SettingsIntent = 'ipv6' | null
type Theme = 'dark' | 'light'

const themePreferenceKey = 'oonfeewrt:theme'

function readThemePreference(): Theme {
  try {
    return window.localStorage.getItem(themePreferenceKey) === 'light' ? 'light' : 'dark'
  } catch {
    return 'dark'
  }
}

type View = 'full' | 'clean'

const viewPreferenceKey = 'oonfeewrt:view'

function readViewPreference(): View {
  try {
    return window.localStorage.getItem(viewPreferenceKey) === 'clean' ? 'clean' : 'full'
  } catch {
    return 'full'
  }
}

const NAV: { id: Screen; label: string; icon: NavigationIconName }[] = [
  { id: 'dashboard', label: 'Dashboard', icon: 'dashboard' },
  { id: 'devices', label: 'Devices', icon: 'devices' },
  { id: 'clients', label: 'Client Devices', icon: 'clients' },
  { id: 'topology', label: 'Topology', icon: 'topology' },
  { id: 'radios', label: 'Radios', icon: 'radios' },
  { id: 'policy', label: 'Policy Engine', icon: 'policy' },
  { id: 'adopt', label: 'Adopt a device', icon: 'adopt' },
  { id: 'statistics', label: 'Statistics', icon: 'statistics' },
  { id: 'reports', label: 'Reports', icon: 'reports' },
  { id: 'alerts', label: 'Alerts', icon: 'alerts' },
  { id: 'settings', label: 'Settings', icon: 'settings' },
  { id: 'accounts', label: 'Accounts', icon: 'accounts' },
  { id: 'logs', label: 'Logs', icon: 'logs' },
]

const insightScreens: Screen[] = ['statistics', 'reports', 'alerts']
const cleanScreens: Screen[] = ['dashboard', 'devices', 'clients', 'alerts']
const controllerScreens: Screen[] = ['settings', 'accounts', 'logs']
const settingsLabels: Record<SettingsTab, string> = {
  network: 'Network', updates: 'Updates', firmware: 'Firmware', integrations: 'Integrations',
  diagnostics: 'Diagnostics', backups: 'Backup & Restore',
}

function settingsTabFromLocation(): SettingsTab {
  const legacy = window.location.pathname.replace(/^\/+|\/+$/g, '')
  if (legacy === 'firmware' || legacy === 'integrations') return legacy
  const section = new URLSearchParams(window.location.search).get('section')
  return section && Object.hasOwn(settingsLabels, section) ? section as SettingsTab : 'network'
}

function navigationPreferenceKey(username: string) {
  return `oonfeewrt:navigation:expanded:${encodeURIComponent(window.location.origin)}:${encodeURIComponent(username)}`
}

function readNavigationPreference(username: string) {
  try {
    return window.localStorage.getItem(navigationPreferenceKey(username)) === 'true'
  } catch {
    return false
  }
}

function writeNavigationPreference(username: string, expanded: boolean) {
  try {
    window.localStorage.setItem(navigationPreferenceKey(username), String(expanded))
  } catch {
    // Storage can be blocked; navigation remains usable for this session.
  }
}

function screenFromPath(pathname: string): Screen {
  const id = pathname.replace(/^\/+|\/+$/g, '')
  if (id === 'firmware' || id === 'integrations') return 'settings'
  return NAV.some((item) => item.id === id) ? id as Screen : 'dashboard'
}

function screenPath(screen: Screen, tab: SettingsTab = 'network') {
  if (screen === 'settings' && tab !== 'network') return `/settings?section=${tab}`
  return screen === 'dashboard' ? '/' : `/${screen}`
}

class ScreenBoundary extends Component<{ name: string; children: ReactNode }, { error: string }> {
  state = { error: '' }

  static getDerivedStateFromError(error: unknown) {
    return { error: error instanceof Error ? error.message : String(error) }
  }

  render() {
    if (!this.state.error) return this.props.children
    return (
      <div style={{ display: 'grid', gap: 12 }}>
        <h1 style={{ margin: 0, fontSize: 20 }}>{this.props.name} unavailable</h1>
        <div role="alert"><Banner tone="critical">
          This screen could not render: {this.state.error}. Other controller screens remain available.
        </Banner></div>
        <div><Button onClick={() => this.setState({ error: '' })}>Retry screen</Button></div>
      </div>
    )
  }
}

export function App() {
  const [mobileNavigationOpen, setMobileNavigationOpen] = useState(false)
  const navigationRef = useRef<HTMLElement | null>(null)
  const menuButtonRef = useRef<HTMLButtonElement | null>(null)
  useEffect(() => {
    if (!mobileNavigationOpen) return
    const nav = navigationRef.current
    const focusable = () => Array.from(nav?.querySelectorAll<HTMLElement>('button:not(:disabled)') ?? [])
      .filter((el) => getComputedStyle(el).display !== 'none')
    focusable()[0]?.focus()
    const onKey = (event: KeyboardEvent) => {
      if (document.querySelector('.controller-update-dialog[open]')) return
      if (event.key === 'Escape') {
        setMobileNavigationOpen(false)
        requestAnimationFrame(() => menuButtonRef.current?.focus())
      }
      if (event.key !== 'Tab') return
      const items = focusable()
      const first = items[0], last = items.at(-1)
      if (event.shiftKey && document.activeElement === first) { event.preventDefault(); last?.focus() }
      if (!event.shiftKey && document.activeElement === last) { event.preventDefault(); first?.focus() }
    }
    const onResize = () => { if (window.innerWidth > 720) setMobileNavigationOpen(false) }
    document.addEventListener('keydown', onKey)
    window.addEventListener('resize', onResize)
    return () => { document.removeEventListener('keydown', onKey); window.removeEventListener('resize', onResize) }
  }, [mobileNavigationOpen])
  const [ready, setReady] = useState(false)
  const [bootstrapAttempt, setBootstrapAttempt] = useState(0)
  const [bootstrapErr, setBootstrapErr] = useState('')
  const [needsSetup, setNeedsSetup] = useState(false)
  const [session, setSession] = useState<SessionInfo | null>(null)
  const username = session?.username ?? null
  const [screen, setScreen] = useState<Screen>(() => screenFromPath(window.location.pathname))
  const [settingsIntent, setSettingsIntent] = useState<SettingsIntent>(null)
  const [settingsTab, setSettingsTab] = useState<SettingsTab>(settingsTabFromLocation)
  const [theme, setTheme] = useState<Theme>(readThemePreference)
  const [view, setView] = useState<View>(readViewPreference)
  const clean = view === 'clean'
  const [navigationExpanded, setNavigationExpanded] = useState(false)

  const [dash, setDash] = useState<DashboardData | null>(null)
  const [devices, setDevices] = useState<Device[]>([])
  const [devicesLoaded, setDevicesLoaded] = useState(false)
  const [refreshErrors, setRefreshErrors] = useState<{ dashboard?: string; devices?: string }>({})
  const [accountErr, setAccountErr] = useState('')
  const [signingOut, setSigningOut] = useState(false)
  const [updateStatus, setUpdateStatus] = useState<ControllerUpdateStatus | null>(null)
  const [updateError, setUpdateError] = useState('')
  const [updateRefreshing, setUpdateRefreshing] = useState(false)
  const [updateCheckNote, setUpdateCheckNote] = useState(false)
  const updateCheckedAt = useRef<string | undefined>(undefined)
  const sessionGeneration = useRef(0)
  const refreshGeneration = useRef(0)
  const dashboardRefresh = useRef<AbortController | null>(null)
  const devicesRefresh = useRef<AbortController | null>(null)
  const updatesRefresh = useRef<AbortController | null>(null)
  const updateDismissals = useRef(new Set<string>())
  const updateSnoozes = useRef(new Map<string, number>())
  const mainRef = useRef<HTMLElement>(null)
  const [paletteOpen, setPaletteOpen] = useState(false)
  // A palette result that names one device or client: the destination screen
  // opens it and reports back, exactly as Settings does with `settingsIntent`.
  const [itemRequest, setItemRequest] = useState<Exclude<PaletteTarget, { type: 'screen' }> | null>(null)
  const clearItemRequest = useCallback(() => setItemRequest(null), [])
  // True from choosing such a result on another screen until that screen's
  // heading-focus timer has run: the panel it opens keeps the focus instead.
  const itemNavigation = useRef(false)

  const clearProtectedState = useCallback(() => {
    setMobileNavigationOpen(false)
    setPaletteOpen(false)
    setItemRequest(null)
    refreshGeneration.current++
    dashboardRefresh.current?.abort()
    devicesRefresh.current?.abort()
    updatesRefresh.current?.abort()
    dashboardRefresh.current = null
    devicesRefresh.current = null
    updatesRefresh.current = null
    setDash(null)
    setDevices([])
    setDevicesLoaded(false)
    setRefreshErrors({})
    setAccountErr('')
    setSettingsIntent(null)
    setUpdateStatus(null)
    setUpdateError('')
    setUpdateRefreshing(false)
    setUpdateCheckNote(false)
    updateCheckedAt.current = undefined
  }, [])

  const navigate = useCallback((next: Screen, intent: SettingsIntent = null, tab: SettingsTab = 'network', replace = false) => {
    setMobileNavigationOpen(false)
    setItemRequest(null)
    const path = screenPath(next, tab)
    if (window.location.pathname + window.location.search !== path) {
      if (replace) window.history.replaceState(null, '', path)
      else window.history.pushState(null, '', path)
    }
    if (next === 'settings') setSettingsTab(tab)
    setSettingsIntent(next === 'settings' ? intent : null)
    setScreen(next)
  }, [])

  const prepareUpdateDialog = useCallback(() => {
    setMobileNavigationOpen(false)
  }, [])

  const togglePalette = useCallback(() => {
    setMobileNavigationOpen(false)
    setPaletteOpen((open) => !open)
  }, [])
  const closePalette = useCallback(() => setPaletteOpen(false), [])
  usePaletteShortcut(togglePalette, username !== null)

  const openPaletteTarget = useCallback((target: PaletteTarget) => {
    if (target.type === 'screen') {
      navigate(target.screen as Screen, null, (target.tab as SettingsTab | undefined) ?? 'network')
      return
    }
    const next: Screen = target.type === 'device' ? 'devices' : 'clients'
    if (screen !== next) itemNavigation.current = true
    navigate(next)
    setItemRequest(target)
  }, [navigate, screen])

  const role = session?.role
  const paletteScreens = useMemo<PaletteEntry[]>(() => {
    // The same role rule as the tab strip in screens/Settings.tsx. A tab listed
    // here that Settings withholds falls back to Network there, never to an error.
    const tabs: SettingsTab[] = ['network', 'updates', 'firmware', 'integrations']
    if (role === 'owner' || role === 'admin') tabs.push('diagnostics')
    if (role === 'owner') tabs.push('backups')
    return [
      ...NAV.map((item): PaletteEntry => ({
        key: `screen:${item.id}`,
        group: 'screens',
        label: item.label,
        detail: controllerScreens.includes(item.id) ? 'Controller' : insightScreens.includes(item.id) ? 'Insights' : 'Workspace',
        terms: [item.id],
        target: { type: 'screen', screen: item.id },
      })),
      ...tabs.map((tab): PaletteEntry => ({
        key: `settings:${tab}`,
        group: 'screens',
        label: settingsLabels[tab],
        detail: 'Settings',
        terms: [`Settings ${settingsLabels[tab]}`],
        target: { type: 'screen', screen: 'settings', tab },
      })),
    ]
  }, [role])

  const dropSession = useCallback(() => {
    sessionGeneration.current++
    clearProtectedState()
    setSession(null)
  }, [clearProtectedState])

  const beginSession = useCallback((nextSession: SessionInfo) => {
    sessionGeneration.current++
    clearProtectedState()
    setNeedsSetup(false)
    setSession(nextSession)
    setNavigationExpanded(readNavigationPreference(nextSession.username))
  }, [clearProtectedState])

  useEffect(() => {
    document.documentElement.dataset.theme = theme
    try {
      window.localStorage.setItem(themePreferenceKey, theme)
    } catch {
      // Theme switching remains available when browser storage is blocked.
    }
  }, [theme])

  // useLayoutEffect so toggling never paints one unstyled frame. Full mode
  // carries no attribute, keeping its DOM identical to before Clean existed.
  useLayoutEffect(() => {
    if (view === 'clean') document.documentElement.dataset.view = 'clean'
    else delete document.documentElement.dataset.view
    try {
      window.localStorage.setItem(viewPreferenceKey, view)
    } catch {
      // View switching remains available when browser storage is blocked.
    }
  }, [view])

  useEffect(() => {
    const followHistory = () => {
      setPaletteOpen(false)
      setItemRequest(null)
      setSettingsIntent(null)
      setSettingsTab(settingsTabFromLocation())
      setScreen(screenFromPath(window.location.pathname))
    }
    window.addEventListener('popstate', followHistory)
    return () => window.removeEventListener('popstate', followHistory)
  }, [])

  // A 401 anywhere drops us back to the sign-in screen rather than leaving a
  // signed-out page showing whatever it last loaded.
  useEffect(() => {
    onUnauthorized.add(dropSession)
    const reload = () => window.location.reload()
    onControllerRestart.add(reload)
    return () => {
      onUnauthorized.delete(dropSession)
      onControllerRestart.delete(reload)
    }
  }, [dropSession])

  useEffect(() => {
    let cancelled = false
    setReady(false)
    setBootstrapErr('')
    ;(async () => {
      try {
        const state = await api.setupState()
        if (cancelled) return
        setNeedsSetup(state.needs_setup)
        if (!state.needs_setup) {
          try {
            const s = await api.session()
            if (!cancelled) beginSession(s)
          } catch (e) {
            // A 401 means the sign-in screen is correct. Transport and server
            // failures do not: setup mode is unknown until the controller answers.
            if (!(e instanceof ApiError && e.status === 401)) throw e
          }
        }
      } catch (e) {
        if (!cancelled) {
          setBootstrapErr(e instanceof Error ? e.message : 'Cannot reach the controller.')
        }
      } finally {
        if (!cancelled) setReady(true)
      }
    })()
    return () => {
      cancelled = true
    }
  }, [beginSession, bootstrapAttempt])

  const refresh = useCallback(() => {
    if (!username) return Promise.resolve()
    const generation = refreshGeneration.current
    const session = sessionGeneration.current
    const current = () => generation === refreshGeneration.current && session === sessionGeneration.current
    const reason = (value: unknown) => value instanceof Error ? value.message : String(value)
    const requests: Promise<void>[] = []

    if (!dashboardRefresh.current) {
      const controller = new AbortController()
      dashboardRefresh.current = controller
      requests.push((async () => {
        try {
          const next = await api.dashboard(controller.signal)
          if (!current()) return
          setDash(next)
          setRefreshErrors((errors) => ({ ...errors, dashboard: undefined }))
        } catch (error) {
          if (current()) setRefreshErrors((errors) => ({ ...errors, dashboard: reason(error) }))
        } finally {
          if (dashboardRefresh.current === controller) dashboardRefresh.current = null
        }
      })())
    }

    if (!devicesRefresh.current) {
      const controller = new AbortController()
      devicesRefresh.current = controller
      requests.push((async () => {
        try {
          const next = await api.devices(controller.signal)
          if (!current()) return
          setDevices(next.devices)
          setDevicesLoaded(true)
          setRefreshErrors((errors) => ({ ...errors, devices: undefined }))
        } catch (error) {
          if (current()) setRefreshErrors((errors) => ({ ...errors, devices: reason(error) }))
        } finally {
          if (devicesRefresh.current === controller) devicesRefresh.current = null
        }
      })())
    }

    return Promise.all(requests).then(() => undefined)
  }, [username])

  const refreshUpdates = useCallback((manual = false) => {
    if (!username || updatesRefresh.current) return Promise.resolve()
    const generation = sessionGeneration.current
    const controller = new AbortController()
    updatesRefresh.current = controller
    setUpdateRefreshing(true)
    setUpdateCheckNote(false)
    return (async () => {
      try {
        const next = await (manual ? api.checkUpdates() : api.updates(controller.signal))
        if (generation !== sessionGeneration.current) return
        setUpdateCheckNote(manual && next.checked_at === updateCheckedAt.current && !next.error)
        updateCheckedAt.current = next.checked_at
        setUpdateStatus(next)
        setUpdateError('')
      } catch (error) {
        if (generation !== sessionGeneration.current || controller.signal.aborted) return
        setUpdateStatus(null)
        setUpdateError(error instanceof Error ? error.message : String(error))
      } finally {
        if (updatesRefresh.current === controller) {
          updatesRefresh.current = null
          if (generation === sessionGeneration.current) setUpdateRefreshing(false)
        }
      }
    })()
  }, [username])

  useEffect(() => {
    if (!username) return
    refresh()
    live.connect()
    // The fleet list still refreshes on a timer, but slowly: it changes when a
    // device is adopted or goes offline, not every poll. Per-device detail is
    // pushed over the live channel instead.
    const t = setInterval(refresh, 30_000)
    return () => {
      clearInterval(t)
      dashboardRefresh.current?.abort()
      devicesRefresh.current?.abort()
      dashboardRefresh.current = null
      devicesRefresh.current = null
    }
  }, [username, refresh])

  useEffect(() => {
    if (!username) return
    refreshUpdates()
    const timer = window.setInterval(refreshUpdates, 15 * 60_000)
    return () => {
      window.clearInterval(timer)
      updatesRefresh.current?.abort()
      updatesRefresh.current = null
    }
  }, [username, refreshUpdates])

  // Close the live channel on sign-out, but not before we know whether anyone
  // is signed in: `ready` gates it so the initial render does not close a
  // channel that has not been opened.
  useEffect(() => {
    if (!ready || username) return
    live.close()
  }, [ready, username])

  const headingReady = screen !== 'dashboard' || dash != null
  // Clean screens' "switch to Full" controls unmount themselves; a request
  // moves focus to the Full screen's heading instead of dropping it on <body>.
  const [headingFocusRequest, setHeadingFocusRequest] = useState(0)
  const showFull = useCallback(() => {
    setView('full')
    setHeadingFocusRequest((n) => n + 1)
  }, [])
  useEffect(() => {
    if (!username) return
    const title = screen === 'settings' && settingsTab !== 'network'
      ? `${settingsLabels[settingsTab]} · Settings`
      : NAV.find((item) => item.id === screen)?.label ?? 'oonfeeWRT'
    document.title = `${title} — oonfeeWRT`
  }, [screen, settingsTab, username])

  useEffect(() => {
    if (!username) return
    if (!headingReady) return
    const timer = window.setTimeout(() => {
      if (document.querySelector('.controller-update-dialog[open]')) return
      if (itemNavigation.current) {
        itemNavigation.current = false
        return
      }
      const target = mainRef.current?.querySelector<HTMLElement>('h1') ?? mainRef.current
      if (target && target !== mainRef.current) target.tabIndex = -1
      target?.focus()
    }, 0)
    return () => window.clearTimeout(timer)
  }, [screen, username, headingReady, headingFocusRequest])

  if (!ready) {
    return (
      <main style={{ height: '100%', display: 'grid', placeItems: 'center' }}>
        <div role="status">Connecting to oonfeeWRT…</div>
      </main>
    )
  }
  if (bootstrapErr) {
    return (
      <main style={{ height: '100%', display: 'grid', placeItems: 'center', padding: 24 }}>
        <div style={{ width: 420, maxWidth: '100%', display: 'grid', gap: 12 }}>
          <h1 style={{ margin: 0, fontSize: 18 }}>oonfeeWRT is unavailable</h1>
          <div role="alert"><Banner tone="critical">{bootstrapErr}</Banner></div>
          <Button onClick={() => setBootstrapAttempt((attempt) => attempt + 1)}>Retry connection</Button>
        </div>
      </main>
    )
  }
  if (!username) {
    return (
      <Auth
        needsSetup={needsSetup}
        onSignedIn={beginSession}
      />
    )
  }

  const showNavigationLabels = navigationExpanded || mobileNavigationOpen
  const updateAvailable = updateStatus?.state === 'available' && updateStatus.update_available
  const navigationWidth = showNavigationLabels ? 184 : 56
  const currentLabel = screen === 'settings' && settingsTab !== 'network'
    ? settingsLabels[settingsTab]
    : NAV.find((item) => item.id === screen)?.label
  const groupLabel = controllerScreens.includes(screen) ? 'Controller' : insightScreens.includes(screen) ? 'Insights' : 'Workspace'
  const navButton = (item: typeof NAV[number]) => <button
    key={item.id}
    className="app-nav-item"
    type="button"
    title={item.label}
    aria-label={item.label}
    aria-describedby={item.id === 'settings' && updateAvailable ? 'controller-update-navigation-status' : undefined}
    aria-current={screen === item.id ? 'page' : undefined}
    onClick={() => navigate(item.id)}
  >
    <NavigationIcon name={item.icon} />
    {showNavigationLabels && <span>{item.label}</span>}
    {item.id === 'settings' && updateAvailable && (showNavigationLabels
      ? <span className="controller-update-nav-pill" aria-hidden="true">Update</span>
      : <span className="controller-update-nav-dot" aria-hidden="true">1</span>)}
    {item.id === 'settings' && updateAvailable && <span id="controller-update-navigation-status" className="controller-update-sr-only">
      Controller update available: {updateStatus.latest_tag}
    </span>}
  </button>
  const signOut = async () => {
    setSigningOut(true)
    setAccountErr('')
    try {
      const result = await api.logout()
      if (!result.ok) throw new Error('the controller did not confirm logout')
      dropSession()
    } catch (e) {
      // A 401 already fired onUnauthorized and cleared local state.
      if (!(e instanceof ApiError && e.status === 401)) {
        setAccountErr(`Sign out failed: ${e instanceof Error ? e.message : String(e)}. You are still signed in.`)
      }
    } finally {
      setSigningOut(false)
    }
  }

  return (
    <div className="app-shell">
      <a className="skip-link" href="#main-content">Skip to main content</a>
      <div className="app-layout">
        {mobileNavigationOpen && <button className="mobile-nav-backdrop" type="button" tabIndex={-1} aria-label="Dismiss navigation"
          onClick={() => { setMobileNavigationOpen(false); requestAnimationFrame(() => menuButtonRef.current?.focus()) }} />}
        <nav
          id="app-navigation"
          ref={navigationRef}
          className="app-navigation"
          data-mobile-open={mobileNavigationOpen}
          data-expanded={showNavigationLabels}
          aria-label="Main navigation"
          style={{
            width: navigationWidth,
            flex: `0 0 ${navigationWidth}px`,
          }}
        >
          <button className="mobile-close-button" type="button"
            onClick={() => { setMobileNavigationOpen(false); requestAnimationFrame(() => menuButtonRef.current?.focus()) }}>Close navigation ×</button>
          <div className="app-nav-brand">
            <span className="app-brand" aria-label="oonfeeWRT" title="oonfeeWRT">
              <BrandMark size={22} />
              {showNavigationLabels && <span>oonfee<span className="app-brand-suffix">WRT</span></span>}
            </span>
            <button
            className="app-nav-control"
            type="button"
            aria-label={navigationExpanded ? 'Collapse navigation' : 'Expand navigation'}
            aria-expanded={navigationExpanded}
            title={navigationExpanded ? 'Collapse navigation' : 'Expand navigation'}
            onClick={() => {
              const next = !navigationExpanded
              setNavigationExpanded(next)
              writeNavigationPreference(username, next)
            }}
          >
            <NavigationIcon name={navigationExpanded ? 'collapse' : 'expand'} />
          </button>
          </div>
          <div className="app-nav-primary">
            {[false, true].map((insights) => <div key={String(insights)} className="app-nav-section" role="group" aria-label={insights ? 'Insights' : 'Workspace'}>
                <div className="app-nav-divider" data-expanded={showNavigationLabels} role="separator" aria-label={insights ? 'Insights' : 'Workspace'}>
                  {showNavigationLabels && <span>{insights ? 'Insights' : 'Workspace'}</span>}
                </div>
                {NAV.filter((item) => !controllerScreens.includes(item.id) && insightScreens.includes(item.id) === insights).map(navButton)}
              </div>)}
          </div>
          <div className="app-nav-section app-nav-controller">
            <div className="app-nav-divider" role="separator" aria-label="Controller tools" />
            {NAV.filter((item) => controllerScreens.includes(item.id)).map(navButton)}
          </div>
          <button type="button" className="app-profile" onClick={() => navigate('accounts')}
            aria-label={`My account: ${username}, ${session?.role_label ?? session?.role}`} title={`${username} · ${session?.role_label ?? session?.role}`}>
            <span className="app-profile-avatar" aria-hidden="true">{Array.from(username)[0]?.toUpperCase()}</span>
            <span className="app-profile-copy">
              <span className="app-account-name">{username}</span>
              <span className="app-profile-role">{session?.role_label ?? session?.role}</span>
            </span>
          </button>
        </nav>

        <div className="app-workspace">
          <header className="app-topbar" inert={mobileNavigationOpen || undefined}>
            <button ref={menuButtonRef} className="mobile-menu-button" type="button" aria-label="Open navigation"
              aria-expanded={mobileNavigationOpen} aria-controls="app-navigation" onClick={() => setMobileNavigationOpen(true)}>
              <NavigationIcon name="expand" />
            </button>
            <span className="app-mobile-brand"><BrandMark size={22} /></span>
            <div className="app-breadcrumb"><span>{groupLabel}</span><span aria-hidden="true">/</span><strong>{currentLabel}</strong></div>
            {isDemo && <span className="app-demo-label">Demo · synthetic data · read only</span>}
            <div className="app-account-controls">
              <PaletteTrigger onOpen={togglePalette} />
              <button className="app-view-control" type="button"
                aria-pressed={clean}
                aria-label="Clean view"
                title={clean ? 'Switch to full view' : 'Switch to clean view'}
                onClick={() => setView((v) => (v === 'clean' ? 'full' : 'clean'))}>Clean</button>
              <button className="app-theme-control" type="button"
                onClick={() => setTheme((t) => (t === 'dark' ? 'light' : 'dark'))}
                aria-label={`${theme === 'dark' ? 'Dark' : 'Light'} theme active; switch to ${theme === 'dark' ? 'light' : 'dark'} theme`}
                title={`Switch to ${theme === 'dark' ? 'light' : 'dark'} theme`}>◐</button>
              {!isDemo && <button className="app-signout-control" type="button" disabled={signingOut} onClick={signOut}>
                {signingOut ? 'Signing out…' : 'Sign out'}
              </button>}
            </div>
          </header>
        <main ref={mainRef} id="main-content" className="app-main" tabIndex={-1} inert={mobileNavigationOpen || undefined}>
          {accountErr && (
            <div style={{ marginBottom: 12 }}>
              <div role="alert"><Banner tone="critical">{accountErr}</Banner></div>
            </div>
          )}
          {screen === 'dashboard' && refreshErrors.dashboard && (
            <div role="alert" style={{ marginBottom: 12 }}>
              <Banner tone="critical">
                Dashboard refresh failed: {refreshErrors.dashboard}
                {dash ? ' The last successful dashboard remains visible.' : ''}
              </Banner>
            </div>
          )}
          {screen === 'devices' && refreshErrors.devices && (
            <div role="alert" style={{ marginBottom: 12 }}>
              <Banner tone="critical">
                Device refresh failed: {refreshErrors.devices}
                {devicesLoaded ? ' The last successful device list remains visible.' : ''}
              </Banner>
            </div>
          )}
          <ScreenBoundary key={cleanScreens.includes(screen) ? `${screen}:${view}` : screen} name={NAV.find((item) => item.id === screen)?.label ?? 'Screen'}>
            {screen === 'dashboard' && (dash
              ? (clean
                ? <CleanDashboard data={dash} devices={devices} devicesLoaded={devicesLoaded} onNavigate={(target) => navigate(target)} />
                : <Dashboard data={dash} onOpenTopology={() => navigate('topology')} />)
              : !refreshErrors.dashboard && <div role="status">Loading dashboard…</div>)}
            {screen === 'statistics' && <Statistics />}
            {screen === 'reports' && <Reports />}
            {screen === 'alerts' && session && (clean
              ? <CleanAlerts devices={devices} onShowFull={showFull} />
              : <Alerts devices={devices} session={session} />)}
            {screen === 'topology' && (
              <Topology userKey={session ? `${session.admin_id}:${session.username}` : undefined} onReviewCapabilities={() => navigate('devices')} />
            )}
            {screen === 'radios' && <Radios />}
            {screen === 'devices' && (clean
              ? <CleanDevices
                devices={devices}
                devicesLoaded={devicesLoaded}
                devicesError={refreshErrors.devices}
                onAdopt={() => navigate('adopt')}
                onChanged={refresh}
                openDeviceID={itemRequest?.type === 'device' ? itemRequest.id : null}
                onOpenDeviceHandled={clearItemRequest}
                uplinks={dash?.gateway_uplinks}
              />
              : <Devices
                devices={devices}
                devicesLoaded={devicesLoaded}
                devicesError={refreshErrors.devices}
                onAdopt={() => navigate('adopt')}
                onChanged={refresh}
                openDeviceID={itemRequest?.type === 'device' ? itemRequest.id : null}
                onOpenDeviceHandled={clearItemRequest}
              />)}
            {screen === 'clients' && (clean
              ? <CleanClients onShowFull={showFull}
                openClient={itemRequest?.type === 'client' ? itemRequest.client : null} onOpenClientHandled={clearItemRequest} />
              : <Clients
                openClient={itemRequest?.type === 'client' ? itemRequest.client : null} onOpenClientHandled={clearItemRequest} />)}
            {screen === 'policy' && (
              <PolicyEngine onReviewChanges={() => navigate('settings')} />
            )}
            {screen === 'settings' && session && (
              <Settings
                devices={devices}
                devicesLoaded={devicesLoaded}
                devicesError={refreshErrors.devices}
                session={session}
                initialTab={settingsTab}
                onTabChange={(tab, navigation) => navigate('settings', null, tab, navigation === 'replace')}
                initialNetworkSection={settingsIntent}
                onInitialNetworkSectionHandled={() => setSettingsIntent(null)}
                updateStatus={updateStatus}
                updateError={updateError}
                updateRefreshing={updateRefreshing}
                updateCheckNote={updateCheckNote}
                onRefreshUpdates={() => refreshUpdates(true)}
              />
            )}
            {screen === 'accounts' && session && (
              <AccountsPage
                session={session}
                onSessionChange={setSession}
                onCurrentSessionRevoked={dropSession}
              />
            )}
            {screen === 'adopt' && <Adopt onAdopted={refresh} />}
            {screen === 'logs' && (
              <Logs onConfigureIPv6={() => {
                navigate('settings', 'ipv6')
              }} />
            )}
          </ScreenBoundary>
        </main>
        </div>
      </div>
      {session && <ControllerUpdateNotice
        status={updateStatus}
        session={session}
        onViewInstructions={() => navigate('settings', null, 'updates')}
        onBeforeOpen={prepareUpdateDialog}
        memoryDismissals={updateDismissals.current}
        memorySnoozes={updateSnoozes.current}
      />}
      {session && <CommandPalette
        open={paletteOpen}
        onClose={closePalette}
        screens={paletteScreens}
        devices={devices}
        onSelect={openPaletteTarget}
      />}
    </div>
  )
}
