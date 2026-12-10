import { Component, useCallback, useEffect, useId, useMemo, useRef, useState } from 'react'
import type { ComponentProps, KeyboardEvent as ReactKeyboardEvent, MouseEvent as ReactMouseEvent, ReactNode } from 'react'
import { api, ApiError, onControllerRestart, onUnauthorized } from './lib/api'
import { isDemo } from './lib/mode'
import type { ControllerUpdateStatus, Dashboard as DashboardData, Device, SessionInfo } from './lib/api'
import { nextAlertsRequest, openIncidentCount, openIncidentMark } from './lib/alerts'
import type { AlertResponse } from './lib/alerts'
import type { AlertFeed } from './screens/ClientOfflineAlert'
import { Auth } from './screens/Auth'
import { Dashboard, DashboardSkeleton } from './screens/Dashboard'
import { Statistics } from './screens/Statistics'
import { Reports } from './screens/Reports'
import { Alerts } from './screens/Alerts'
import { Devices } from './screens/Devices'
import { Clients } from './screens/Clients'
import { Logs } from './screens/Logs'
import { Settings } from './screens/Settings'
import { settingsWriteAccess, topologyEditAccess } from './lib/writeAccess'
import type { SettingsTab } from './screens/Settings'
import { ApplyFlowProvider, ApplyHost, useApplyFlow } from './screens/ApplyFlow'
import { SETTINGS_SECTIONS, SETTINGS_INDEX } from './lib/settingsIndex'
import { AccountsPage } from './screens/AccountsPage'
import { PolicyEngine } from './screens/PolicyEngine'
import { Topology } from './screens/Topology'
import { Radios } from './screens/Radios'
import { Banner, Button } from './components/ui'
import { NavigationIcon } from './components/icons'
import { BrandMark } from './components/BrandMark'
import { ControllerUpdateNotice } from './components/ControllerUpdateNotice'
import { CommandPalette, PaletteTrigger, usePaletteShortcut } from './components/CommandPalette'
import { PageTabs } from './components/PageTabs'
import type { PageTab } from './components/PageTabs'
import type { PaletteEntry, PaletteTarget } from './lib/paletteSearch'
import type { NavigationIconName } from './components/icons'
import { live } from './lib/live'
import { focusPageHeading, OpenPanelContext } from './lib/pageHeading'
import type { OpenPanel } from './lib/pageHeading'
import { applyDensity, densityChoices, readDensity } from './lib/density'
import type { Density } from './lib/density'
import { PanelHostContext, useModalCounter } from './components/PropertyPanel'
import { SwitchPortsPage } from './screens/SwitchPorts'
import './Shell.css'

/** Every routable screen. The four Insights tabs keep their own paths. */
type Screen = 'dashboard' | 'devices' | 'clients' | 'topology' | 'radios' | 'policy' | 'statistics' | 'reports' | 'alerts' | 'logs' | 'settings' | 'adopt' | 'accounts'
/** What the rail offers: eight destinations; Insights hosts four screens. */
type Destination = 'dashboard' | 'devices' | 'clients' | 'topology' | 'radios' | 'policy' | 'insights' | 'settings'
type SettingsIntent = 'ipv6' | null
type ThemePreference = 'system' | 'light' | 'dark'

const themePreferenceKey = 'oonfeewrt:theme'

function readThemePreference(): ThemePreference {
  try {
    const stored = window.localStorage.getItem(themePreferenceKey)
    return stored === 'light' || stored === 'dark' ? stored : 'system'
  } catch {
    return 'system'
  }
}

const darkSchemeQuery = '(prefers-color-scheme: dark)'

/** Without matchMedia the app keeps the dark theme it always started in. */
function systemPrefersDark(): boolean {
  return typeof window.matchMedia === 'function' ? window.matchMedia(darkSchemeQuery).matches : true
}

const screenNames: Record<Screen, string> = {
  dashboard: 'Dashboard',
  devices: 'Devices',
  clients: 'Clients',
  topology: 'Topology',
  radios: 'Radios',
  policy: 'Policy',
  statistics: 'Statistics',
  reports: 'Reports',
  alerts: 'Alerts',
  logs: 'Logs',
  settings: 'Settings',
  adopt: 'Adopt a device',
  accounts: 'My account',
}
const screenIds = Object.keys(screenNames)

const insightScreens: Screen[] = ['statistics', 'reports', 'alerts', 'logs']
const insightTabs: PageTab[] = insightScreens.map((id) => ({ id, label: screenNames[id], href: `/${id}` }))

const RAIL: { id: Destination; label: string; icon: NavigationIconName; screen: Screen }[] = [
  { id: 'dashboard', label: 'Dashboard', icon: 'dashboard', screen: 'dashboard' },
  { id: 'devices', label: 'Devices', icon: 'devices', screen: 'devices' },
  { id: 'clients', label: 'Clients', icon: 'clients', screen: 'clients' },
  { id: 'topology', label: 'Topology', icon: 'topology', screen: 'topology' },
  { id: 'radios', label: 'Radios', icon: 'radios', screen: 'radios' },
  { id: 'policy', label: 'Policy', icon: 'policy', screen: 'policy' },
  { id: 'insights', label: 'Insights', icon: 'insights', screen: 'statistics' },
  { id: 'settings', label: 'Settings', icon: 'settings', screen: 'settings' },
]

/** The rail destination a screen belongs to; Accounts has none. Adopt is the sheet over Devices. */
function destinationOf(screen: Screen): Destination | null {
  if (insightScreens.includes(screen)) return 'insights'
  if (screen === 'adopt') return 'devices'
  if (screen === 'accounts') return null
  return screen as Destination
}

/** The page's one <h1>: the destination, not the Insights tab. */
function pageTitle(screen: Screen): string {
  if (screen === 'adopt') return screenNames.devices
  return insightScreens.includes(screen) ? 'Insights' : screenNames[screen]
}

/** document.title without the product suffix. */
function documentTitle(screen: Screen, settingsTab: SettingsTab): string {
  if (insightScreens.includes(screen)) return `${screenNames[screen]} · Insights`
  if (screen === 'settings' && settingsTab !== 'network') return `${settingsLabels[settingsTab]} · Settings`
  return screenNames[screen]
}

const settingsLabels = Object.fromEntries(SETTINGS_SECTIONS.map((item) => [item.id, item.label])) as Record<SettingsTab, string>

function settingsTabFromLocation(): SettingsTab {
  const legacy = window.location.pathname.replace(/^\/+|\/+$/g, '')
  if (legacy === 'firmware' || legacy === 'integrations') return legacy
  const section = new URLSearchParams(window.location.search).get('section')
  if (section === 'site') return 'network'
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

function trimmedPath(pathname: string) {
  return pathname.replace(/^\/+|\/+$/g, '')
}

/** The device whose ports are shown full width (`/devices/<id>/ports`), or null. */
function portsDeviceFromPath(pathname: string): number | null {
  const match = /^devices\/(\d+)\/ports$/.exec(trimmedPath(pathname))
  return match ? Number(match[1]) : null
}

function screenFromPath(pathname: string): Screen {
  const id = trimmedPath(pathname)
  if (id === 'firmware' || id === 'integrations') return 'settings'
  if (id === 'insights') return 'statistics'
  if (portsDeviceFromPath(pathname) !== null) return 'devices'
  return screenIds.includes(id) ? id as Screen : 'dashboard'
}

/** /insights is not a page of its own: it lands on the first tab. */
function canonicalizeInsightsPath() {
  if (trimmedPath(window.location.pathname) === 'insights') window.history.replaceState(null, '', '/statistics')
}

function screenPath(screen: Screen, tab: SettingsTab = 'network') {
  if (screen === 'settings' && tab !== 'network') return `/settings?section=${tab}`
  return screen === 'dashboard' ? '/' : `/${screen}`
}

/** A click the page should handle itself; modified and middle clicks belong to the browser. */
function isPlainClick(event: ReactMouseEvent) {
  return event.button === 0 && !event.metaKey && !event.ctrlKey && !event.shiftKey && !event.altKey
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
        <h2 style={{ margin: 0, fontSize: 20 }}>{this.props.name} unavailable</h2>
        <div role="alert"><Banner tone="critical">
          This screen could not render: {this.state.error}. Other controller screens remain available.
        </Banner></div>
        <div><Button onClick={() => this.setState({ error: '' })}>Retry screen</Button></div>
      </div>
    )
  }
}

const themeChoices: { id: ThemePreference; label: string }[] = [
  { id: 'system', label: 'System' },
  { id: 'light', label: 'Light' },
  { id: 'dark', label: 'Dark' },
]

/**
 * The avatar and its popover: who is signed in, Account, Theme, Density and
 * Sign out. A disclosure, not a menu: the theme and density choices are radio
 * groups, and Tab walks through the controls in order. Escape and an outside
 * click close it; Escape returns focus to the avatar.
 */
function AvatarMenu({ username, roleLabel, themePreference, onThemeChange, density, onDensityChange, onAccount, canSignOut, signingOut, onSignOut }: {
  username: string
  roleLabel: string
  themePreference: ThemePreference
  onThemeChange: (next: ThemePreference) => void
  density: Density
  onDensityChange: (next: Density) => void
  onAccount: () => void
  canSignOut: boolean
  signingOut: boolean
  onSignOut: () => void
}) {
  const [open, setOpen] = useState(false)
  const root = useRef<HTMLDivElement>(null)
  const button = useRef<HTMLButtonElement>(null)
  const id = useId()

  useEffect(() => {
    if (!open) return
    const onPointerDown = (event: PointerEvent) => {
      if (!root.current?.contains(event.target as Node)) setOpen(false)
    }
    const onKey = (event: KeyboardEvent) => {
      if (event.key !== 'Escape' || document.querySelector('dialog[open]')) return
      // Innermost first: a detail panel under the menu sees a handled key and stays open.
      event.preventDefault()
      setOpen(false)
      button.current?.focus()
    }
    document.addEventListener('pointerdown', onPointerDown)
    document.addEventListener('keydown', onKey)
    return () => {
      document.removeEventListener('pointerdown', onPointerDown)
      document.removeEventListener('keydown', onKey)
    }
  }, [open])

  return (
    <div className="app-avatar-menu" ref={root}
      onKeyDown={(event) => {
        // A modal detail panel traps Tab on window and would pull focus out of
        // the open menu; while focus is inside it, Tab belongs to the menu.
        if (open && event.key === 'Tab') event.stopPropagation()
      }}
      onBlur={(event) => {
        // Tabbing past the last control closes it; a click on its own padding
        // (no related target) does not.
        const next = event.relatedTarget as Node | null
        if (next && !event.currentTarget.contains(next)) setOpen(false)
      }}>
      <button ref={button} className="app-avatar-button" type="button"
        aria-haspopup="dialog" aria-expanded={open} aria-controls={open ? id : undefined}
        aria-label={`Account menu: ${username}, ${roleLabel}`}
        onClick={() => setOpen((value) => !value)}>
        <span className="app-avatar" aria-hidden="true">{Array.from(username)[0]?.toUpperCase()}</span>
      </button>
      {open && (
        <div id={id} className="app-popover" role="dialog" aria-label="Account">
          <div className="app-popover-who">
            <span className="app-account-name">{username}</span>
            <span className="app-popover-role">{roleLabel}</span>
          </div>
          <div className="app-popover-section">
            <a className="app-popover-row" href="/accounts" onClick={(event) => {
              if (!isPlainClick(event)) return
              event.preventDefault()
              setOpen(false)
              onAccount()
            }}>My account</a>
          </div>
          <fieldset className="app-popover-section">
            <legend>Theme</legend>
            {themeChoices.map((choice) => (
              <label className="app-popover-choice" key={choice.id}>
                <input type="radio" name={`${id}-theme`} value={choice.id}
                  checked={themePreference === choice.id} onChange={() => onThemeChange(choice.id)} />
                {choice.label}
              </label>
            ))}
          </fieldset>
          <fieldset className="app-popover-section">
            <legend>Density</legend>
            {densityChoices.map((choice) => (
              <label className="app-popover-choice" key={choice.id}>
                <input type="radio" name={`${id}-density`} value={choice.id}
                  checked={density === choice.id} onChange={() => onDensityChange(choice.id)} />
                {choice.label}
              </label>
            ))}
          </fieldset>
          {canSignOut && (
            <div className="app-popover-section">
              <button className="app-popover-row app-signout-control" type="button" disabled={signingOut} onClick={onSignOut}>
                {signingOut ? 'Signing out…' : 'Sign out'}
              </button>
            </div>
          )}
        </div>
      )}
    </div>
  )
}

/** Policy and Clients end their saves with "Review changes", which opens the apply flow's review sheet. */
function PolicyScreen() {
  const flow = useApplyFlow()
  return <PolicyEngine onReviewChanges={flow.openReview} />
}

function ClientsScreen(props: Omit<NonNullable<ComponentProps<typeof Clients>>, 'onReviewChanges'>) {
  const flow = useApplyFlow()
  return <Clients {...props} onReviewChanges={flow.openReview} />
}

export function App() {
  const [mobileNavigationOpen, setMobileNavigationOpen] = useState(false)
  const navigationRef = useRef<HTMLElement | null>(null)
  const menuButtonRef = useRef<HTMLButtonElement | null>(null)
  const closeNavigation = useCallback(() => {
    setMobileNavigationOpen(false)
    requestAnimationFrame(() => menuButtonRef.current?.focus())
  }, [])
  useEffect(() => {
    if (!mobileNavigationOpen) return
    const rail = navigationRef.current
    const tabbable = () => Array.from(rail?.querySelectorAll<HTMLElement>('a[href], button:not(:disabled)') ?? [])
      .filter((el) => el.getAttribute('tabindex') !== '-1' && getComputedStyle(el).display !== 'none')
    rail?.querySelector<HTMLElement>('[data-rail-item][tabindex="0"]')?.focus()
    const onKey = (event: KeyboardEvent) => {
      if (document.querySelector('.controller-update-dialog[open]')) return
      if (event.key === 'Escape') { event.preventDefault(); closeNavigation() }
      if (event.key !== 'Tab') return
      const items = tabbable()
      const first = items[0], last = items.at(-1)
      if (event.shiftKey && document.activeElement === first) { event.preventDefault(); last?.focus() }
      if (!event.shiftKey && document.activeElement === last) { event.preventDefault(); first?.focus() }
    }
    const onResize = () => { if (window.innerWidth >= 720) setMobileNavigationOpen(false) }
    document.addEventListener('keydown', onKey)
    window.addEventListener('resize', onResize)
    return () => { document.removeEventListener('keydown', onKey); window.removeEventListener('resize', onResize) }
  }, [mobileNavigationOpen, closeNavigation])
  const [ready, setReady] = useState(false)
  const [bootstrapAttempt, setBootstrapAttempt] = useState(0)
  const [bootstrapErr, setBootstrapErr] = useState('')
  const [needsSetup, setNeedsSetup] = useState(false)
  const [session, setSession] = useState<SessionInfo | null>(null)
  const username = session?.username ?? null
  const [screen, setScreen] = useState<Screen>(() => screenFromPath(window.location.pathname))
  const [portsDevice, setPortsDevice] = useState<number | null>(() => portsDeviceFromPath(window.location.pathname))
  /** The full-width ports page was opened from a device panel, so Back to the device is a history step back. */
  const portsFromApp = useRef(false)
  const [settingsIntent, setSettingsIntent] = useState<SettingsIntent>(null)
  // A control a Settings search result named: scrolled to and marked once its section is open.
  const [settingsAnchor, setSettingsAnchor] = useState<string | null>(null)
  const clearSettingsAnchor = useCallback(() => setSettingsAnchor(null), [])
  const [settingsTab, setSettingsTab] = useState<SettingsTab>(settingsTabFromLocation)
  const [themePreference, setThemePreference] = useState<ThemePreference>(readThemePreference)
  const [systemDark, setSystemDark] = useState(systemPrefersDark)
  const [density, setDensity] = useState<Density>(readDensity)
  const [navigationExpanded, setNavigationExpanded] = useState(false)
  // The rail is one tab stop: the id of the item that holds it (null = the current page's).
  const [railStop, setRailStop] = useState<string | null>(null)
  const [tooltip, setTooltip] = useState<{ label: string; top: number; left: number } | null>(null)
  const tooltipTimer = useRef<number | undefined>(undefined)
  const [liveDown, setLiveDown] = useState(false)

  const [dash, setDash] = useState<DashboardData | null>(null)
  const [devices, setDevices] = useState<Device[]>([])
  const [devicesLoaded, setDevicesLoaded] = useState(false)
  const [devicesLoadedAt, setDevicesLoadedAt] = useState<number | undefined>(undefined)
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
  // Open alert incidents for the Insights rail dot: null until a load succeeds. A failed load keeps the
  // last known count, so an open incident never disappears because the evidence went missing.
  const [openIncidents, setOpenIncidents] = useState<number | null>(null)
  // The open-incident mark's colour and words (the most urgent open incident), kept with the count it came with.
  const [incidentMark, setIncidentMark] = useState<ReturnType<typeof openIncidentMark>>(null)
  // The newest alert result, for an open client panel's offline alert.
  const [alertFeed, setAlertFeed] = useState<AlertFeed | null>(null)
  const alertsRefresh = useRef<AbortController | null>(null)
  // The newest alert load the dot shows, by `nextAlertsRequest`: the shell's poll and the Alerts screen both
  // report, and a load that started earlier never replaces one that started later.
  const alertsShown = useRef(0)
  const screenNow = useRef(screen)
  screenNow.current = screen
  const updateDismissals = useRef(new Set<string>())
  const updateSnoozes = useRef(new Map<string, number>())
  const mainRef = useRef<HTMLElement>(null)
  const [paletteOpen, setPaletteOpen] = useState(false)
  // The property panel that is open on this screen, reported by the panel itself.
  const [openPanel, setOpenPanel] = useState<OpenPanel | null>(null)
  // The property panel's place in the shell: beside the content when docked,
  // and while it is a modal overlay or sheet the content behind it is inert.
  const [panelSlot, setPanelSlot] = useState<HTMLDivElement | null>(null)
  // The content is inert while any dialog (a modal property panel, the review sheet) is open.
  const [panelModal, countModal] = useModalCounter()
  // True while a sheet's request is in flight (adoption, a Policy editor saving). Its result (success, failure,
  // rollback) shows only in that sheet, so until the controller answers nothing leaves the page: Back and Forward
  // are undone, navigate refuses, and the top bar, the rail and the search shortcut are out of reach.
  const heldSheets = useRef(0)
  const heldLocation = useRef('')
  const [held, setHeldState] = useState(false)
  const countHeld = useCallback((next: boolean) => {
    if (next && heldSheets.current === 0) heldLocation.current = window.location.pathname + window.location.search
    heldSheets.current = Math.max(0, heldSheets.current + (next ? 1 : -1))
    setHeldState(heldSheets.current > 0)
  }, [])
  const panelHost = useMemo(() => ({ slot: panelSlot, setModal: countModal, setHeld: countHeld, hosted: true }),
    [panelSlot, countModal, countHeld])
  // Only the apply host reads `modal`. A new value on the shared host would re-run every open panel's focus effects
  // each time a dialog opens or closes.
  const applyHost = useMemo(() => ({ ...panelHost, modal: panelModal }), [panelHost, panelModal])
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
    setOpenPanel(null)
    setItemRequest(null)
    refreshGeneration.current++
    dashboardRefresh.current?.abort()
    devicesRefresh.current?.abort()
    updatesRefresh.current?.abort()
    alertsRefresh.current?.abort()
    alertsRefresh.current = null
    setOpenIncidents(null)
    setAlertFeed(null)
    dashboardRefresh.current = null
    devicesRefresh.current = null
    updatesRefresh.current = null
    setDash(null)
    setDevices([])
    setDevicesLoaded(false)
    setDevicesLoadedAt(undefined)
    setRefreshErrors({})
    setAccountErr('')
    setSettingsIntent(null)
    setUpdateStatus(null)
    setUpdateError('')
    setUpdateRefreshing(false)
    setUpdateCheckNote(false)
    updateCheckedAt.current = undefined
  }, [])

  // The adoption sheet is opened from Devices by a history entry of its own (so Back closes it); /adopt
  // opened any other way has no such entry, and closing it replaces the path with /devices.
  const adoptFromApp = useRef(false)
  const navigate = useCallback((next: Screen, intent: SettingsIntent = null, requestedTab: SettingsTab = 'network', replace = false) => {
    if (heldSheets.current > 0) return
    setMobileNavigationOpen(false)
    setItemRequest(null)
    if (next !== 'adopt') adoptFromApp.current = false
    // The IPv6 intent opens the primary network's editor, which lives under Networks.
    const tab: SettingsTab = next === 'settings' && intent === 'ipv6' ? 'networks' : requestedTab
    const path = screenPath(next, tab)
    // A list keeps its applied filters in the query string (useUrlFilters). Going to
    // the screen that is already shown must not push a bare path over them.
    const sameList = next !== 'settings' && window.location.pathname === path
    if (window.location.pathname + window.location.search !== path && !sameList) {
      if (replace) window.history.replaceState(null, '', path)
      else window.history.pushState(null, '', path)
    }
    if (next === 'settings') setSettingsTab(tab)
    setSettingsIntent(next === 'settings' ? intent : null)
    if (next !== 'settings') setSettingsAnchor(null)
    setScreen(next)
    setPortsDevice(null)
  }, [])

  const closeAdopt = useCallback(() => {
    if (adoptFromApp.current) {
      adoptFromApp.current = false
      window.history.back()
    } else navigate('devices', null, 'network', true)
  }, [navigate])

  const openPorts = useCallback((id: number) => {
    if (heldSheets.current > 0) return
    window.history.pushState(null, '', `/devices/${id}/ports`)
    portsFromApp.current = true
    setPortsDevice(id)
  }, [])

  const closePorts = useCallback((id: number) => {
    if (heldSheets.current > 0) return
    if (portsFromApp.current) {
      portsFromApp.current = false
      window.history.back()
      return
    }
    window.history.pushState(null, '', `/devices?open=${id}&tab=ports`)
    setPortsDevice(null)
  }, [])

  // A client's offline alert opens its rule on Alerts → Rules: the screen reads the rule from the address.
  const openAlertRule = useCallback((id: number) => {
    if (heldSheets.current > 0) return
    navigate('alerts')
    window.history.replaceState(null, '', `/alerts?tab=rules&rule=${id}`)
  }, [navigate])

  // A client's panel opens it on Topology's current map, where it can be pinned: the screen reads it from the address.
  const showClientOnTopology = useCallback((mac: string) => {
    if (heldSheets.current > 0) return
    navigate('topology')
    window.history.replaceState(null, '', `/topology?open=${encodeURIComponent(`client:${mac}`)}`)
  }, [navigate])

  const prepareUpdateDialog = useCallback(() => {
    setMobileNavigationOpen(false)
  }, [])

  const togglePalette = useCallback(() => {
    setMobileNavigationOpen(false)
    setPaletteOpen((open) => !open)
  }, [])
  const openPalette = useCallback(() => {
    setMobileNavigationOpen(false)
    setPaletteOpen(true)
  }, [])
  const closePalette = useCallback(() => setPaletteOpen(false), [])
  usePaletteShortcut(togglePalette, username !== null && !held, paletteOpen)

  // Below 720 px the top bar grows when its title wraps. The device panel and
  // its backdrop start at the bar's real bottom edge, which the bar publishes
  // on the shell. A callback ref: the bar mounts only once the app is ready,
  // and React calls it with null on unmount, which stops the observer.
  const topbarObserver = useRef<ResizeObserver | null>(null)
  const topbarRef = useCallback((topbar: HTMLElement | null) => {
    topbarObserver.current?.disconnect()
    topbarObserver.current = null
    const shell = topbar?.closest<HTMLElement>('.app-shell')
    if (!topbar || !shell || typeof ResizeObserver === 'undefined') return
    const publish = () => shell.style.setProperty('--app-topbar-offset', `${topbar.getBoundingClientRect().bottom}px`)
    publish()
    topbarObserver.current = new ResizeObserver(publish)
    topbarObserver.current.observe(topbar)
  }, [])

  const openPaletteTarget = useCallback((target: PaletteTarget) => {
    if (target.type === 'screen') {
      setSettingsAnchor(target.screen === 'settings' ? target.anchor ?? null : null)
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
    // The same role rule as the section list in screens/Settings.tsx. A section listed
    // here that Settings withholds falls back to Site there, never to an error.
    const tabs = new Set<SettingsTab>(['network', 'networks', 'wireless', 'groups'])
    if (role) { tabs.add('updates'); tabs.add('firmware'); tabs.add('integrations') }
    if (role === 'owner' || role === 'admin') tabs.add('diagnostics')
    if (role === 'owner') { tabs.add('backups'); tabs.add('accounts'); tabs.add('tokens') }
    const entry = (id: Screen, label: string, detail: string, terms: string[], key: string = id): PaletteEntry => ({
      key: `screen:${key}`,
      group: 'screens',
      label,
      detail,
      terms,
      target: { type: 'screen', screen: id },
    })
    return [
      entry('dashboard', 'Dashboard', 'Screen', ['dashboard']),
      entry('devices', 'Devices', 'Screen', ['devices']),
      entry('clients', 'Clients', 'Screen', ['clients', 'Client devices']),
      entry('topology', 'Topology', 'Screen', ['topology']),
      entry('radios', 'Radios', 'Screen', ['radios']),
      entry('policy', 'Policy', 'Screen', ['policy', 'Policy engine']),
      entry('statistics', 'Insights', 'Screen', ['insights'], 'insights'),
      entry('settings', 'Settings', 'Screen', ['settings']),
      entry('statistics', 'Statistics', 'Insights', ['statistics']),
      entry('reports', 'Reports', 'Insights', ['reports']),
      entry('alerts', 'Alerts', 'Insights', ['alerts']),
      entry('logs', 'Logs', 'Insights', ['logs']),
      entry('adopt', 'Adopt a device', 'Devices', ['adopt']),
      entry('accounts', 'My account', 'Account', ['account', 'profile', 'password', 'sessions']),
      ...SETTINGS_INDEX.filter((item) => tabs.has(item.tab)).map((item): PaletteEntry => {
        const section = item.key.startsWith('section:')
        return {
          key: `settings:${item.key}`,
          group: 'settings',
          label: item.label,
          detail: section ? 'Settings' : `Settings · ${settingsLabels[item.tab]}`,
          terms: [`Settings ${item.label}`, ...item.terms],
          target: { type: 'screen', screen: 'settings', tab: item.tab, anchor: item.anchor },
        }
      }),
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

  // "System" follows the operating system live; the page carries the resolved
  // light or dark, which is what the stylesheet and the charts read.
  useEffect(() => {
    if (typeof window.matchMedia !== 'function') return
    const query = window.matchMedia(darkSchemeQuery)
    const onChange = () => setSystemDark(query.matches)
    onChange()
    query.addEventListener('change', onChange)
    return () => query.removeEventListener('change', onChange)
  }, [])
  const theme = themePreference === 'system' ? (systemDark ? 'dark' : 'light') : themePreference
  useEffect(() => {
    document.documentElement.dataset.theme = theme
  }, [theme])
  useEffect(() => {
    try {
      window.localStorage.setItem(themePreferenceKey, themePreference)
    } catch {
      // Theme switching remains available when browser storage is blocked.
    }
  }, [themePreference])
  useEffect(() => applyDensity(density), [density])

  useEffect(() => {
    canonicalizeInsightsPath()
    const followHistory = (event: PopStateEvent) => {
      if (heldSheets.current > 0) {
        // Put the held page back, and keep the screen's own listeners (a tab or filter read from the URL) from
        // following an entry that is no longer current. Capture runs this before any of them.
        event.stopImmediatePropagation()
        if (window.location.pathname + window.location.search !== heldLocation.current) {
          window.history.pushState(null, '', heldLocation.current)
        }
        return
      }
      adoptFromApp.current = false
      canonicalizeInsightsPath()
      setPaletteOpen(false)
      setItemRequest(null)
      setSettingsIntent(null)
      setSettingsTab(settingsTabFromLocation())
      setScreen(screenFromPath(window.location.pathname))
      setPortsDevice(portsDeviceFromPath(window.location.pathname))
      portsFromApp.current = false
    }
    window.addEventListener('popstate', followHistory, { capture: true })
    return () => window.removeEventListener('popstate', followHistory, { capture: true })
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
          setDevicesLoadedAt(Math.floor(Date.now() / 1000))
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

  const showAlerts = useCallback((result: AlertResponse, order: number) => {
    if (order <= alertsShown.current) return
    alertsShown.current = order
    setOpenIncidents(openIncidentCount(result))
    setIncidentMark(openIncidentMark(result))
    setAlertFeed({ result, order })
  }, [])
  const refreshAlerts = useCallback(async () => {
    // The Alerts screen loads every 30 s and reports each result itself; a second request would only race it.
    if (screenNow.current === 'alerts') return
    const generation = sessionGeneration.current
    const order = nextAlertsRequest()
    alertsRefresh.current?.abort()
    const controller = new AbortController()
    alertsRefresh.current = controller
    try {
      const result = await api.alerts(controller.signal)
      if (generation === sessionGeneration.current && !controller.signal.aborted) showAlerts(result, order)
    } catch {
      // Kept as it was: the Alerts page states the failure; the dot never claims a recovery.
    } finally {
      if (alertsRefresh.current === controller) alertsRefresh.current = null
    }
  }, [showAlerts])

  useEffect(() => {
    if (!username) return
    refresh()
    live.connect()
    // The fleet list still refreshes on a timer, but slowly: it changes when a
    // device is adopted or goes offline, not every poll. Per-device detail is
    // pushed over the live channel instead. A failed poll or a pause elsewhere
    // withdraws figures the list still shows, so the server's notice re-reads
    // it at once (refresh skips a read already in flight).
    const off = live.on((msg) => { if (msg.type === 'fleet.changed') void refresh() })
    const t = setInterval(refresh, 30_000)
    return () => {
      off()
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

  useEffect(() => {
    if (!username) return
    void refreshAlerts()
    const timer = window.setInterval(() => void refreshAlerts(), 60_000)
    return () => {
      window.clearInterval(timer)
      alertsRefresh.current?.abort()
      alertsRefresh.current = null
    }
  }, [username, refreshAlerts])

  // Close the live channel on sign-out, but not before we know whether anyone
  // is signed in: `ready` gates it so the initial render does not close a
  // channel that has not been opened.
  useEffect(() => {
    if (!ready || username) return
    live.close()
  }, [ready, username])

  // The top bar names the live socket only while it is down.
  useEffect(() => {
    if (!username) return
    live.onState = (up) => setLiveDown(!up)
    return () => {
      live.onState = null
      setLiveDown(false)
    }
  }, [username])

  const headingReady = screen !== 'dashboard' || dash != null
  // A breadcrumb's parent link stays inside one destination, so the focus key
  // does not change; a request re-runs the heading focus for it.
  const [headingFocusRequest, setHeadingFocusRequest] = useState(0)
  useEffect(() => {
    if (!username) return
    document.title = `${documentTitle(screen, settingsTab)} — oonfeeWRT`
  }, [screen, settingsTab, username])

  // Moving between the tabs of one destination keeps focus on the tab strip;
  // every other navigation moves it to the page's <h1>: the top-bar title, or
  // on the dashboard its headline sentence.
  const focusKey = destinationOf(screen) ?? screen
  useEffect(() => setRailStop(null), [focusKey])
  useEffect(() => {
    if (!username) return
    if (!headingReady) return
    const timer = window.setTimeout(() => {
      if (document.querySelector('.controller-update-dialog[open]')) return
      // The flag is consumed on every run, so it never carries over to the next navigation.
      const item = itemNavigation.current
      itemNavigation.current = false
      if (item) return
      // A panel opened by the URL (a deep link on first load), or the section
      // a link's #fragment names, has already put focus on its own heading;
      // the page heading must not take it back.
      if (document.activeElement?.closest('.property-panel, .sheet')) return
      const fragment = window.location.hash.slice(1)
      if (fragment && document.getElementById(fragment)?.contains(document.activeElement)) return
      if (!focusPageHeading()) mainRef.current?.focus()
    }, 0)
    return () => window.clearTimeout(timer)
  }, [focusKey, username, headingReady, headingFocusRequest])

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
  const incidentOpen = openIncidents != null && openIncidents > 0
  // One mark and one sentence for the rail item, its tooltip and the mobile menu button.
  const incidentTone = incidentMark?.tone ?? 'critical'
  const incidentText = incidentMark?.text ?? (openIncidents === 1 ? 'An alert incident is open' : `${openIncidents} alert incidents are open`)
  const incidentWord = incidentMark?.word ?? 'Urgency unknown'
  const railLabel = (item: typeof RAIL[number]) => item.id === 'insights' && incidentOpen ? `${item.label}: ${incidentText}` : item.label
  const currentDestination = destinationOf(screen)
  const railStopId = railStop ?? currentDestination ?? RAIL[0].id
  const hideTooltip = () => {
    window.clearTimeout(tooltipTimer.current)
    setTooltip(null)
  }
  const showTooltip = (element: HTMLElement, label: string, delay: number) => {
    window.clearTimeout(tooltipTimer.current)
    if (showNavigationLabels) return
    const open = () => {
      const box = element.getBoundingClientRect()
      setTooltip({ label, top: box.top + box.height / 2, left: box.right + 8 })
    }
    if (delay === 0) open()
    else tooltipTimer.current = window.setTimeout(open, delay)
  }
  const keyboardFocused = (element: HTMLElement) => {
    try {
      return element.matches(':focus-visible')
    } catch {
      return true
    }
  }
  // Up/Down/Home/End move between the rail's items; the rail is one tab stop.
  const onRailKeyDown = (event: ReactKeyboardEvent<HTMLElement>) => {
    if (!['ArrowDown', 'ArrowUp', 'Home', 'End'].includes(event.key)) return
    const items = Array.from(event.currentTarget.querySelectorAll<HTMLElement>('[data-rail-item]'))
    const index = items.indexOf(document.activeElement as HTMLElement)
    if (index < 0) return
    event.preventDefault()
    let next = index
    if (event.key === 'ArrowDown') next = (index + 1) % items.length
    else if (event.key === 'ArrowUp') next = (index - 1 + items.length) % items.length
    else if (event.key === 'Home') next = 0
    else next = items.length - 1
    setRailStop(items[next].dataset.railItem ?? null)
    items[next].focus()
  }
  const railItem = (item: typeof RAIL[number]) => <button
    key={item.id}
    className="app-nav-item"
    type="button"
    data-rail-item={item.id}
    tabIndex={railStopId === item.id ? 0 : -1}
    aria-label={item.label}
    aria-describedby={item.id === 'settings' && updateAvailable ? 'controller-update-navigation-status'
      : item.id === 'insights' && incidentOpen ? 'insights-incident-status' : undefined}
    aria-current={currentDestination === item.id ? 'page' : undefined}
    onClick={() => {
      hideTooltip()
      setRailStop(null)
      navigate(item.screen)
    }}
    onPointerEnter={(event) => { if (event.pointerType === 'mouse') showTooltip(event.currentTarget, railLabel(item), 400) }}
    onPointerLeave={hideTooltip}
    onFocus={(event) => { if (keyboardFocused(event.currentTarget)) showTooltip(event.currentTarget, railLabel(item), 0) }}
    onBlur={hideTooltip}
  >
    <NavigationIcon name={item.icon} />
    {/* With labels (expanded rail, mobile drawer) there is no tooltip, so the urgency is printed under the label too. */}
    {showNavigationLabels && <span className="app-nav-label">{item.label}{item.id === 'insights' && incidentOpen
      && <span className="app-nav-alert-word" data-tone={incidentTone} aria-hidden="true">{incidentWord}</span>}</span>}
    {item.id === 'settings' && updateAvailable && <span className="controller-update-nav-dot" aria-hidden="true" />}
    {item.id === 'settings' && updateAvailable && <span id="controller-update-navigation-status" className="controller-update-sr-only">
      Controller update available: {updateStatus.latest_tag}
    </span>}
    {item.id === 'insights' && incidentOpen && <span className="app-nav-alert-dot" data-tone={incidentTone} aria-hidden="true" />}
    {item.id === 'insights' && incidentOpen && <span id="insights-incident-status" className="controller-update-sr-only">{incidentText}</span>}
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

  const title = pageTitle(screen)
  const roleLabel = session?.role_label ?? session?.role ?? ''
  const inInsights = insightScreens.includes(screen)
  const settingsItem = RAIL.find((item) => item.id === 'settings')!
  const insightsPanel = (content: ReactNode) => (
    <div role="tabpanel" id="insights-panel" aria-labelledby={`insights-tab-${screen}`}>{content}</div>
  )
  // When something is open inside the page, the title is a trail of real links
  // with the current level last: an open device, client, alert rule or event, or a Settings section.
  const openDeviceRecord = openPanel && 'device' in openPanel ? devices.find((d) => d.id === openPanel.device) : undefined
  const openPanelName = openPanel && ('name' in openPanel ? openPanel.name : openDeviceRecord?.name || openDeviceRecord?.mac || 'Device')
  const trail: { parent: { label: string; href: string; go: () => void }; current: string } | null =
    openPanel && openPanelName && (screen === 'devices' || screen === 'topology' || screen === 'clients')
      ? { parent: { label: title, href: screenPath(screen), go: openPanel.close }, current: openPanelName }
    : openPanel && openPanelName && (screen === 'alerts' || screen === 'logs' || screen === 'settings')
      ? { parent: { label: screenNames[screen], href: screenPath(screen), go: openPanel.close }, current: openPanelName }
    : screen === 'settings' && settingsTab !== 'network'
      ? { parent: { label: title, href: screenPath('settings'), go: () => navigate('settings') }, current: settingsLabels[settingsTab] }
    : null

  const writeAccess = settingsWriteAccess(session ?? undefined)

  return (
    <ApplyFlowProvider canWrite={writeAccess.canWrite} readOnlyReason={writeAccess.reason}>
    <div className="app-shell">
      <a className="skip-link" href="#main-content" inert={panelModal || undefined}>Skip to main content</a>
      <div className="app-layout">
        {mobileNavigationOpen && <button className="app-nav-scrim" type="button" tabIndex={-1} aria-label="Dismiss navigation"
          onClick={closeNavigation} />}
        <nav
          id="app-navigation"
          ref={navigationRef}
          className="app-rail"
          data-mobile-open={mobileNavigationOpen}
          data-expanded={showNavigationLabels}
          aria-label="Main navigation"
          inert={held || undefined}
          onKeyDown={onRailKeyDown}
        >
          <button className="app-rail-close" type="button" aria-label="Close navigation" onClick={closeNavigation}>
            <NavigationIcon name="close" />
          </button>
          <div className="app-rail-brand">
            <a className="app-brand-link" href="/" tabIndex={-1} aria-label="oonfeeWRT"
              onClick={(event) => {
                if (!isPlainClick(event)) return
                event.preventDefault()
                navigate('dashboard')
              }}>
              <BrandMark size={24} />
              {showNavigationLabels && <span className="app-brand-name">oonfee<span className="app-brand-suffix">WRT</span></span>}
            </a>
          </div>
          <div className="app-rail-nav">
            <div className="app-rail-list">
              {RAIL.filter((item) => item.id !== 'settings').map(railItem)}
            </div>
            <div className="app-rail-end">
              {railItem(settingsItem)}
              <button
                className="app-nav-item app-nav-toggle"
                type="button"
                aria-label={navigationExpanded ? 'Collapse navigation' : 'Expand navigation'}
                aria-expanded={navigationExpanded}
                onClick={() => {
                  const next = !navigationExpanded
                  setNavigationExpanded(next)
                  writeNavigationPreference(username, next)
                }}
                onPointerEnter={(event) => { if (event.pointerType === 'mouse') showTooltip(event.currentTarget, navigationExpanded ? 'Collapse navigation' : 'Expand navigation', 400) }}
                onPointerLeave={hideTooltip}
                onFocus={(event) => { if (keyboardFocused(event.currentTarget)) showTooltip(event.currentTarget, navigationExpanded ? 'Collapse navigation' : 'Expand navigation', 0) }}
                onBlur={hideTooltip}
              >
                <NavigationIcon name={navigationExpanded ? 'collapse' : 'expand'} />
              </button>
            </div>
          </div>
        </nav>

        <div className="app-workspace">
          {/* Neither the rail nor the top bar goes inert behind a modal panel: the drawer and the account menu open over
              it, and a sheet that has finished its request gives them back. The panel traps the keyboard itself. */}
          <header className="app-topbar" ref={topbarRef} inert={mobileNavigationOpen || held || undefined}>
            {/* Below 720 px the rail is a closed drawer, so the open-incident dot shows on the button that opens it. */}
            <button ref={menuButtonRef} className="app-menu-button" type="button" aria-label="Open navigation"
              aria-describedby={incidentOpen ? 'insights-incident-status' : undefined}
              aria-expanded={mobileNavigationOpen} aria-controls="app-navigation" onClick={() => setMobileNavigationOpen(true)}>
              <NavigationIcon name="menu" />
              {incidentOpen && <span className="app-nav-alert-dot" data-tone={incidentTone} aria-hidden="true" />}
            </button>
            <div className="app-title">
              {trail
                ? <nav className="app-breadcrumb" aria-label="Breadcrumb">
                  <a href={trail.parent.href} onClick={(event) => {
                    if (!isPlainClick(event)) return
                    event.preventDefault()
                    trail.parent.go()
                    setHeadingFocusRequest((n) => n + 1)
                  }}>
                    <svg className="app-breadcrumb-back" width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor"
                      strokeWidth="1.5" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true"><path d="m10 3-5 5 5 5" /></svg>
                    <span className="app-breadcrumb-parent">{trail.parent.label}</span>
                  </a>
                  <span className="app-breadcrumb-separator" aria-hidden="true">/</span>
                  <h1 aria-current="page">{trail.current}</h1>
                </nav>
                // The dashboard's headline sentence is that page's one <h1>; the bar then only names the screen.
                : screen === 'dashboard' && dash ? <p className="app-title-text">{title}</p> : <h1>{title}</h1>}
              {isDemo && <span className="app-demo-label">Demo data</span>}
            </div>
            <PaletteTrigger open={paletteOpen} onOpen={openPalette} />
            <div className="app-topbar-end">
              {liveDown && <span className="app-connection" role="status">Reconnecting…</span>}
              <AvatarMenu
                username={username}
                roleLabel={roleLabel}
                themePreference={themePreference}
                onThemeChange={setThemePreference}
                density={density}
                onDensityChange={setDensity}
                onAccount={() => navigate('accounts')}
                canSignOut={!isDemo}
                signingOut={signingOut}
                onSignOut={signOut}
              />
            </div>
          </header>
          {inInsights && (
            <div className="app-page-tabs" inert={mobileNavigationOpen || panelModal || undefined}>
              <PageTabs label="Insights sections" tabs={insightTabs} current={screen} idPrefix="insights"
                onSelect={(id) => navigate(id as Screen)} />
            </div>
          )}
        <div className="app-body">
        <main ref={mainRef} id="main-content" className="app-main" tabIndex={-1} inert={mobileNavigationOpen || panelModal || undefined}>
          {isDemo && <p className="app-demo-notice" role="note">
            <strong>This is a demo with made-up data.</strong> No real network, controller or router is behind it, and nothing you do here is sent anywhere.
            {' '}<strong>Never type a real password, key or token into this page.</strong>
          </p>}
          {accountErr && (
            <div style={{ marginBottom: 12 }}>
              <div role="alert"><Banner tone="critical">{accountErr}</Banner></div>
            </div>
          )}
          {screen === 'dashboard' && dash && refreshErrors.dashboard && (
            <div role="alert" style={{ marginBottom: 12 }}>
              <Banner tone="critical">
                Dashboard refresh failed: {refreshErrors.dashboard} The last successful dashboard remains visible.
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
          <PanelHostContext.Provider value={panelHost}>
          <OpenPanelContext.Provider value={setOpenPanel}>
          <ScreenBoundary key={screen === 'adopt' ? 'devices' : screen} name={title}>
            {screen === 'dashboard' && (dash
              ? <Dashboard data={dash} devices={devices} devicesLoaded={devicesLoaded} role={session?.role}
                onNavigate={(target) => navigate(target)}
                onOpenDevice={(id) => openPaletteTarget({ type: 'device', id })} />
              : <DashboardSkeleton error={refreshErrors.dashboard ?? ''} onRetry={refresh} />)}
            {screen === 'statistics' && insightsPanel(<Statistics />)}
            {screen === 'reports' && insightsPanel(<Reports />)}
            {screen === 'alerts' && session && insightsPanel(<Alerts devices={devices} session={session} onAlerts={showAlerts} />)}
            {screen === 'topology' && (
              <Topology
                userKey={session ? `${session.admin_id}:${session.username}` : undefined}
                editAccess={topologyEditAccess(session ?? undefined)}
                devices={devices}
                onReviewCapabilities={() => navigate('devices')}
                onOpenClient={(client) => openPaletteTarget({ type: 'client', client })}
              />
            )}
            {screen === 'radios' && <Radios />}
            {screen === 'devices' && portsDevice !== null && (
              <SwitchPortsPage
                key={portsDevice}
                deviceID={portsDevice}
                deviceName={devices.find((device) => device.id === portsDevice)?.name}
                canOrder={(session?.role === 'owner' || session?.role === 'admin') && !isDemo}
                canSetAlerts={session?.role === 'owner' && !isDemo}
                onBack={() => closePorts(portsDevice)}
              />
            )}
            {(screen === 'adopt' || (screen === 'devices' && portsDevice === null)) && (
              <Devices
                devices={devices}
                devicesLoaded={devicesLoaded}
                devicesLoadedAt={devicesLoadedAt}
                devicesError={refreshErrors.devices}
                onAdopt={() => { adoptFromApp.current = true; navigate('adopt') }}
                adoptOpen={screen === 'adopt'}
                onAdoptClose={closeAdopt}
                onChanged={refresh}
                openDeviceID={itemRequest?.type === 'device' ? itemRequest.id : null}
                onOpenDeviceHandled={clearItemRequest}
                canOrderPorts={session?.role === 'owner' || session?.role === 'admin'}
                canSetPortAlerts={session?.role === 'owner'}
                canSetPeerThresholds={session?.role === 'owner'}
                onOpenPorts={openPorts}
              />
            )}
            {screen === 'clients' && (
              <ClientsScreen
                openClient={itemRequest?.type === 'client' ? itemRequest.client : null} onOpenClientHandled={clearItemRequest}
                owner={session?.role === 'owner'} onOpenAlertRule={openAlertRule} onShowOnTopology={showClientOnTopology} alertFeed={alertFeed} />
            )}
            {screen === 'policy' && (
              <PolicyScreen />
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
                initialAnchor={settingsAnchor}
                onInitialAnchorHandled={clearSettingsAnchor}
                updateStatus={updateStatus}
                updateError={updateError}
                updateRefreshing={updateRefreshing}
                updateCheckNote={updateCheckNote}
                onRefreshUpdates={() => refreshUpdates(true)}
                onSessionChange={setSession}
                onCurrentSessionRevoked={dropSession}
              />
            )}
            {screen === 'accounts' && session && (
              <AccountsPage
                session={session}
                onCurrentSessionRevoked={dropSession}
                onManageAccounts={() => navigate('settings', null, 'accounts')}
              />
            )}
            {screen === 'logs' && insightsPanel(
              <Logs onConfigureIPv6={() => {
                navigate('settings', 'ipv6')
              }} />,
            )}
          </ScreenBoundary>
          </OpenPanelContext.Provider>
          </PanelHostContext.Provider>
        </main>
        <div ref={setPanelSlot} className="app-panel-slot" inert={mobileNavigationOpen || undefined} />
        </div>
        {/* The apply bar sits under the content row, so it is the bottom of the content area and never over the rail. */}
        <PanelHostContext.Provider value={applyHost}>
          <ApplyHost />
        </PanelHostContext.Provider>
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
      {tooltip && <div className="app-tooltip" aria-hidden="true" style={{ top: tooltip.top, left: tooltip.left }}>{tooltip.label}</div>}
    </div>
    </ApplyFlowProvider>
  )
}
