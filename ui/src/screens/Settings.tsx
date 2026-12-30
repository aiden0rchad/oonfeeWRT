import { Fragment, useCallback, useContext, useEffect, useId, useMemo, useRef, useState } from 'react'
import type React from 'react'
import { api } from '../lib/api'
import type {
  APGroup,
  ContractedPlan,
  ControllerUpdateStatus,
  Device,
  Mesh,
  MeshHealthResult,
  RoamingFlag,
  RoamingFlags,
  RoamingSSID,
  RoamingStatusResult,
  RoamingTally,
  SteeringDevice,
  SteeringNode,
  SteeringState,
  SteeringStatusResult,
  Uplink,
  MeshLink,
  NeighbourDevice,
  NeighbourResult,
  PortRole,
  SessionInfo,
  Site,
  SiteNetwork,
  WLAN,
} from '../lib/api'
import {
  Banner, Button, Field, Notice, Status, Toggle, Unknown,
} from '../components/ui'
import { DataGrid } from '../components/DataGrid'
import { Group, Row, Why } from '../components/SettingsParts'
import type { Column, ListCell } from '../components/DataGrid'
import { PanelSection, PropList, PropRow, PropertyPanel, usePanelMode } from '../components/PropertyPanel'
import { useUrlFilters } from '../components/gridHooks'
import { Age } from '../components/Quantity'
import { dateTimeMs, timeOfDay } from '../lib/format'
import { focusSubjectRow, OpenPanelContext } from '../lib/pageHeading'
import { SETTINGS_SECTIONS, searchSettings } from '../lib/settingsIndex'
import { settingsWriteAccess } from '../lib/writeAccess'
import type { SettingsSectionID } from '../lib/settingsIndex'
import { Diagnostics } from './Diagnostics'
import { ControllerFacts } from './ControllerFacts'
import { Backups } from './Backups'
import { Accounts } from './Accounts'
import { Tokens } from './Tokens'
import type { LeaveGuard } from './Tokens'
import { Firmware } from './Firmware'
import { Integrations } from './Integrations'
import { ControllerUpdates } from './ControllerUpdates'
import { ApplyFlowProvider, ApplyHost, siteWriteLine, useApplyFlow, useApplyFlowOptional } from './ApplyFlow'
import { SignalMatrixSection } from './SignalMatrix'
import './Settings.css'

/** The `?section=` values. `network` is the Site section and the default, so a bare `/settings` still means it. */
export type SettingsTab = SettingsSectionID

const NETWORK_SECTIONS: readonly SettingsTab[] = ['network', 'networks', 'wireless', 'groups']

export { settingsWriteAccess }

function sectionHref(tab: SettingsTab) {
  return tab === 'network' ? '/settings' : `/settings?section=${tab}`
}

export function Settings(props: SettingsProps) {
  const outer = useApplyFlowOptional()
  if (outer) return <SettingsView {...props} />
  // Rendered on its own (no shell around it): carry the apply flow here.
  const access = settingsWriteAccess(props.session)
  return (
    <ApplyFlowProvider canWrite={access.canWrite} readOnlyReason={access.reason}>
      <SettingsView {...props} />
      <ApplyHost />
    </ApplyFlowProvider>
  )
}

interface SettingsProps {
  devices: Device[]
  devicesLoaded?: boolean
  devicesError?: string
  session?: SessionInfo
  initialTab?: SettingsTab
  onTabChange?: (tab: SettingsTab, navigation?: 'replace') => void
  initialNetworkSection?: 'ipv6' | null
  onInitialNetworkSectionHandled?: () => void
  /** A control to scroll to and mark for two seconds once its section is open (a search result). */
  initialAnchor?: string | null
  onInitialAnchorHandled?: () => void
  updateStatus?: ControllerUpdateStatus | null
  updateError?: string
  updateRefreshing?: boolean
  updateCheckNote?: boolean
  onRefreshUpdates?: () => void
  /** Settings, Accounts (owner): the signed-in account's own record changed. */
  onSessionChange?: (session: SessionInfo) => void
  /** An account action ended this session. */
  onCurrentSessionRevoked?: () => void
}

function SettingsView({
  devices,
  devicesLoaded = true,
  devicesError = '',
  session,
  initialTab = 'network',
  onTabChange,
  initialNetworkSection = null,
  onInitialNetworkSectionHandled,
  initialAnchor = null,
  onInitialAnchorHandled,
  updateStatus = null,
  updateError = '',
  updateRefreshing = false,
  updateCheckNote = false,
  onRefreshUpdates,
  onSessionChange,
  onCurrentSessionRevoked,
}: SettingsProps) {
  const [selectedTab, setTab] = useState<SettingsTab>(initialTab)
  const [query, setQuery] = useState('')
  // Below 720 px the section list is one button naming the current section; it opens the list.
  const [navOpen, setNavOpen] = useState(false)
  const [anchor, setAnchor] = useState<string | null>(initialAnchor)
  const diagnosticsTab = session?.role === 'owner' || session?.role === 'admin'
  const backupsTab = session?.role === 'owner'

  // The sections this role can open, as the tab strip allowed them before.
  const allowed = useMemo(() => {
    const ids = new Set<SettingsTab>(NETWORK_SECTIONS)
    if (session) {
      ids.add('updates')
      ids.add('firmware')
      ids.add('integrations')
    }
    if (diagnosticsTab) ids.add('diagnostics')
    if (backupsTab) ids.add('backups')
    if (session?.role === 'owner') {
      ids.add('accounts')
      ids.add('tokens')
    }
    return ids
  }, [session, diagnosticsTab, backupsTab])
  const sections = SETTINGS_SECTIONS.filter((item) => allowed.has(item.id))
  const tab = allowed.has(selectedTab) ? selectedTab : 'network'

  useEffect(() => { setTab(initialTab) }, [initialTab])
  useEffect(() => {
    if (initialAnchor) setAnchor(initialAnchor)
  }, [initialAnchor])
  useEffect(() => {
    if (selectedTab !== tab) {
      setTab(tab)
      onTabChange?.(tab, 'replace')
    }
  }, [selectedTab, tab, onTabChange])

  // Set while a section holds something it cannot show again (a new API token's secret): leaving asks it first.
  const leaveGuard = useRef<LeaveGuard | null>(null)
  const setLeaveGuard = useCallback((guard: LeaveGuard | null) => { leaveGuard.current = guard }, [])

  function selectTab(next: SettingsTab, nextAnchor: string | null = null) {
    setNavOpen(false)
    const leave = () => {
      setTab(next)
      setAnchor(nextAnchor)
      onTabChange?.(next)
    }
    if (leaveGuard.current && next !== tab) leaveGuard.current(leave)
    else leave()
  }

  // Scroll to a found control and mark it for two seconds: a static backing
  // that is simply removed, no flash. The section may still be loading its
  // data, so the element is looked for over a few frames.
  useEffect(() => {
    if (!anchor) return
    let frame = 0
    let timer = 0
    let tries = 0
    let marked: HTMLElement | null = null
    const find = () => {
      const target = document.querySelector<HTMLElement>(`.settings-content [data-setting="${CSS.escape(anchor)}"]`)
      if (!target) {
        if (++tries < 600) frame = requestAnimationFrame(find)
        else onInitialAnchorHandled?.()
        return
      }
      marked = target
      target.scrollIntoView?.({ block: 'center' })
      target.setAttribute('data-highlight', 'true')
      timer = window.setTimeout(() => {
        target.removeAttribute('data-highlight')
        onInitialAnchorHandled?.()
      }, 2000)
    }
    frame = requestAnimationFrame(find)
    return () => {
      cancelAnimationFrame(frame)
      window.clearTimeout(timer)
      marked?.removeAttribute('data-highlight')
    }
  }, [anchor, tab, onInitialAnchorHandled])

  const results = useMemo(() => searchSettings(query, allowed), [query, allowed])
  const searchID = useId()

  const heading = SETTINGS_SECTIONS.find((item) => item.id === tab)?.label ?? 'Settings'
  const navLink = (item: (typeof SETTINGS_SECTIONS)[number]) => (
    <li key={item.id}>
      <a
        href={sectionHref(item.id)}
        className="settings-nav-link"
        aria-current={tab === item.id ? 'page' : undefined}
        onClick={(event) => {
          if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
          event.preventDefault()
          selectTab(item.id)
        }}
      >
        {item.label}
      </a>
    </li>
  )
  const firstController = sections.findIndex((item) => item.controller)

  return <div className="settings-page">
    <div className="settings-layout">
      <nav className="settings-nav" aria-label="Settings sections">
        <div className="settings-search">
          <input
            type="search"
            className="settings-search-input"
            aria-label="Search settings"
            placeholder="Search settings"
            autoComplete="off"
            value={query}
            aria-controls={results.length > 0 ? `${searchID}-results` : undefined}
            onChange={(event) => setQuery(event.target.value)}
            onKeyDown={(event) => {
              if (event.key === 'Escape' && query) {
                event.preventDefault()
                setQuery('')
              } else if (event.key === 'Enter' && results[0]) {
                event.preventDefault()
                selectTab(results[0].tab, results[0].anchor ?? null)
                setQuery('')
              }
            }}
          />
          {query.trim() !== '' && (
            results.length > 0
              ? <ul className="settings-results" id={`${searchID}-results`} aria-label="Search results">
                {results.map((entry) => (
                  <li key={entry.key}>
                    <button
                      type="button"
                      className="settings-result"
                      onClick={() => { selectTab(entry.tab, entry.anchor ?? null); setQuery('') }}
                    >
                      <span className="settings-result-label">{entry.label}</span>
                      <span className="settings-result-detail">
                        {SETTINGS_SECTIONS.find((item) => item.id === entry.tab)?.label}
                        {entry.key.startsWith('section:') ? '' : ` · ${entry.help}`}
                      </span>
                    </button>
                  </li>
                ))}
              </ul>
              : <p className="settings-no-results" role="status">No setting matches “{query.trim()}”.</p>
          )}
        </div>
        <button
          type="button"
          className="settings-nav-toggle"
          aria-expanded={navOpen}
          aria-controls={`${searchID}-sections`}
          onClick={() => setNavOpen((open) => !open)}
        >
          <span className="settings-nav-toggle-label">{heading}</span>
          <svg width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.5"
            strokeLinecap="round" strokeLinejoin="round" aria-hidden="true" focusable="false"><path d="m4 6 4 4 4-4" /></svg>
        </button>
        <ul className="settings-nav-list" id={`${searchID}-sections`} data-open={navOpen}>
          {sections.map((item, index) => (
            <Fragment key={item.id}>
              {index === firstController && <li className="settings-nav-heading">Controller</li>}
              {navLink(item)}
            </Fragment>
          ))}
        </ul>
      </nav>
      <div
        id={`settings-panel-${tab}`}
        className="settings-content"
        data-section={tab}
        aria-label={heading}
        role="region"
      >
        {(NETWORK_SECTIONS as readonly string[]).includes(tab) && (devicesLoaded
          ? <NetworkSections
              tab={tab}
              devices={devices}
              initialNetworkSection={initialNetworkSection}
              onInitialNetworkSectionHandled={onInitialNetworkSectionHandled}
              owner={session?.role === 'owner'}
            />
          : devicesError
            ? <div role="alert"><Banner tone="critical">
                Device inventory is unavailable: {devicesError}. Account settings remain available in My account, from the avatar menu.
              </Banner></div>
            : <div role="status">Loading device inventory…</div>)}
        {tab === 'diagnostics' && diagnosticsTab && <>
          <Diagnostics />
          <div className="settings-sections settings-sections-after"><ControllerFacts /></div>
        </>}
        {tab === 'backups' && backupsTab && session && <Backups session={session} />}
        {tab === 'accounts' && session?.role === 'owner' && (
          <Accounts session={session} onSessionChange={onSessionChange ?? (() => {})} onCurrentSessionRevoked={onCurrentSessionRevoked ?? (() => {})} />
        )}
        {tab === 'tokens' && session?.role === 'owner' && <Tokens onLeaveGuard={setLeaveGuard} />}
        {tab === 'updates' && session && <ControllerUpdates
          status={updateStatus}
          error={updateError}
          refreshing={updateRefreshing}
          checkNote={updateCheckNote}
          onRefresh={onRefreshUpdates}
          session={session}
        />}
        {tab === 'firmware' && session && <Firmware session={session} />}
        {tab === 'integrations' && session && <Integrations devices={devices} session={session} />}
      </div>
    </div>
  </div>
}

// ---- layout pieces ----

function ReadOnlyLine({ reason }: { reason: string }) {
  return reason ? <p className="settings-readonly" role="note">{reason}</p> : null
}

/**
 * The editor of one list row, in the property panel (design direction 4.3): the
 * subject's name as the heading, the form as the body, the actions as the footer.
 * It reports itself to the top bar's breadcrumb and hands focus back to its row.
 */
function EditorPanel({
  name, meta, rowAttr, rowID, onClose, footer, children,
}: {
  name: string
  meta?: React.ReactNode
  /** The `data-*` name the subject cell of the list carries, and its value for this row. */
  rowAttr: string
  rowID?: number | string | null
  onClose: () => void
  footer?: React.ReactNode
  children: React.ReactNode
}) {
  const reportOpen = useContext(OpenPanelContext)
  const closePanel = useRef(onClose)
  closePanel.current = onClose
  useEffect(() => {
    reportOpen({ name, close: () => closePanel.current() })
    return () => reportOpen(null)
  }, [name, reportOpen])
  const focusRow = useCallback(() => {
    const page = document.querySelector<HTMLElement>('.settings-content')
    if (!page) return false
    const own = rowID
      ? page.querySelector<HTMLElement>(`[data-${rowAttr}="${CSS.escape(String(rowID))}"]`)?.closest<HTMLElement>('tr[data-row]') ?? null
      : null
    return focusSubjectRow(page, own, true)
  }, [rowAttr, rowID])
  return (
    <PropertyPanel name={name} meta={meta} onClose={onClose} focusRow={focusRow} footer={footer}>
      {children}
    </PropertyPanel>
  )
}

/** The one confirmation a list row's Delete has had since before this phase: the same words, now in the panel footer. */
function DeleteConfirm({
  name, deleting, error, disabled, onDelete,
}: {
  name: string
  deleting: boolean
  error: string
  disabled?: boolean
  onDelete: () => void
}) {
  const [confirm, setConfirm] = useState(false)
  return (
    <>
      {confirm ? (
        <div className="settings-delete-confirm">
          <Banner tone="warning" expanded>
            <div style={{ display: 'grid', gap: 8 }}>
              <span>
                Delete <strong>{name}</strong> from desired state? No router changes until
                you Preview and Apply.
              </span>
              <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap' }}>
                <Button disabled={deleting} onClick={onDelete}>
                  {deleting ? 'Deleting…' : `Delete “${name}”`}
                </Button>
                <Button disabled={deleting} onClick={() => setConfirm(false)}>
                  Keep “{name}”
                </Button>
              </div>
            </div>
          </Banner>
        </div>
      ) : (
        <Button aria-label={`Delete ${name}`} disabled={deleting || disabled} onClick={() => setConfirm(true)}>
          Delete
        </Button>
      )}
      {error && <div role="alert" className="settings-delete-confirm"><Banner tone="critical">{error}</Banner></div>}
    </>
  )
}

// ---- the four network sections ----

/**
 * Site, Networks, Wireless and Access point groups, over one load of the site
 * model.
 *
 * Editing here changes nothing on any device: it writes desired state. What
 * reaches hardware is an explicit apply, and the only path to it runs through a
 * preview that says, per device, exactly which UCI sections would be created,
 * updated or removed (the apply bar and the review sheet, ApplyFlow.tsx).
 *
 * That is the difference between this and LuCI. LuCI edits one device's config
 * directly and you find out what it did afterwards; here one edit fans out
 * across every AP in a group and across every band, and you read the whole
 * consequence before any of it happens.
 */
function NetworkSections({
  tab,
  devices,
  initialNetworkSection,
  onInitialNetworkSectionHandled,
  owner = false,
}: {
  tab: SettingsTab
  devices: Device[]
  initialNetworkSection?: 'ipv6' | null
  onInitialNetworkSectionHandled?: () => void
  /** The Owner alone sets the sticky-client threshold (Phase 31). */
  owner?: boolean
}) {
  const flow = useApplyFlow()
  const { stage, setSiteProblems } = flow
  const [site, setSite] = useState<Site | null>(null)
  const [err, setErr] = useState('')

  const load = useCallback(async () => {
    try {
      setSite(await api.site())
      setErr('')
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e))
    }
  }, [])

  // Any desired-state write invalidates the whole fleet preview (the apply flow
  // drops it and every acknowledgement earned against it) and reloads the model.
  const modelChanged = useCallback(async () => {
    stage()
    await load()
  }, [stage, load])

  useEffect(() => {
    load()
  }, [load])
  useEffect(() => {
    if (site) setSiteProblems(site.problems)
  }, [site, setSiteProblems])

  if (!site) {
    return (
      <div className="settings-loading">
        {err
          ? <div role="alert"><Banner tone="critical">{err}</Banner></div>
          : 'Loading…'}
      </div>
    )
  }

  const readOnly = flow.canWrite ? '' : flow.readOnlyReason
  const monitorOnlyCount = devices.filter((device) =>
    device.adopted && device.management_mode === 'monitor_only',
  ).length

  return (
    <div className="settings-sections">
      {err && <div role="alert"><Banner tone="critical">{err}</Banner></div>}
      {monitorOnlyCount > 0 && (
        <Notice
          tone="accent"
          popoverDetails
          compact
          component="Monitor-only devices"
          summary={`${monitorOnlyCount} monitor-only device${monitorOnlyCount === 1 ? ' is' : 's are'} excluded from site editing, Preview and Apply.`}
          closedLabel="More information about monitor-only devices"
          openLabel="Hide monitor-only device information"
          details="These devices still contribute health, inventory and topology evidence. Their management addresses must be directly reachable; multi-site and NAT traversal are not provided."
        />
      )}
      {site.problems.length > 0 && (
        <div role="alert">
          <Notice
            tone="warning"
            component="Configuration readiness"
            alwaysOpen
            summary={`${site.problems.length} configuration problem${site.problems.length === 1 ? '' : 's'} block Apply.`}
            closedLabel="More information about configuration problems"
            openLabel="Hide configuration problems"
            details={<ul style={{ margin: 0, paddingLeft: 18 }}>
              {site.problems.map((p) => <li key={p}>{p}</li>)}
            </ul>}
          />
        </div>
      )}
      {/* On Site the reason sits beside the one control it explains. */}
      {tab !== 'network' && <ReadOnlyLine reason={readOnly} />}
      {tab === 'network' && <SiteSection site={site} />}
      {tab === 'networks' && (
        <NetworksSection
          site={site}
          devices={devices}
          readOnly={readOnly}
          onChanged={modelChanged}
          openPrimaryIPv6={initialNetworkSection === 'ipv6'}
          onPrimaryIPv6Opened={onInitialNetworkSectionHandled}
        />
      )}
      {tab === 'wireless' && <WirelessSection site={site} devices={devices} readOnly={readOnly} owner={owner} onChanged={modelChanged} />}
      {tab === 'groups' && <GroupsSection site={site} devices={devices} readOnly={readOnly} onChanged={modelChanged} />}
    </div>
  )
}

function SiteSection({ site }: { site: Site }) {
  const flow = useApplyFlow()
  return (
    <>
      <Group title="Site">
        <Row label="Name" anchor="site-name">{site.name}</Row>
        <Row
          label="Site identifier"
          anchor="site-identity"
          help="Keeps 802.11r roaming consistent across the fleet."
        >
          <code>{site.uuid.slice(0, 8)}…</code>{' '}
          <Why label="Why? About the site identity" title="Site identity">
            <span>
              Site identifier <code>{site.uuid.slice(0, 8)}…</code> seeds the
              802.11r mobility domain, so every AP derives the same value without
              coordination. It does not change.
            </span>
          </Why>
        </Row>
      </Group>
      <InternetPlan readOnly={flow.canWrite ? '' : flow.readOnlyReason} />
      {/* The pending-changes flow. Preview is a read; apply is the only thing
          that writes, and it is deliberately unreachable without previewing
          first — reading what a change does to each device is the point. The
          apply bar and the review sheet (ApplyFlow.tsx) carry it from here. */}
      <Group
        title="Router changes"
        anchor="router-changes"
        description="Editing a setting changes desired state only. Preview reads each device and reports what would change; nothing is written until you Apply."
      >
        <div className="settings-actions">
          <Button onClick={flow.previewChanges} disabled={flow.busy !== '' || !flow.canWrite}>
            {flow.busy === 'preview' ? 'Checking every device…' : 'Preview changes'}
          </Button>
          {!flow.canWrite && <span className="settings-readonly-inline">{flow.readOnlyReason}</span>}
          {flow.canWrite && siteWriteLine(flow.writeState) && (
            <span className="settings-readonly-inline">{siteWriteLine(flow.writeState)}</span>
          )}
        </div>
      </Group>
    </>
  )
}

/**
 * The contracted internet plan, in Mbit/s. Controller data only: it is never
 * rendered or sent to a router, so it saves directly, with no Preview or Apply,
 * and the controller audits every change. Speed tests record the plan in force
 * when they ran, so a change here never rewrites an old comparison.
 */
function InternetPlan({ readOnly }: { readOnly: string }) {
  const [plan, setPlan] = useState<ContractedPlan | null>(null)
  const [download, setDownload] = useState('')
  const [upload, setUpload] = useState('')
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const [busy, setBusy] = useState(false)
  const show = (next: ContractedPlan) => {
    setPlan(next)
    setDownload(next.download_mbps == null ? '' : String(next.download_mbps))
    setUpload(next.upload_mbps == null ? '' : String(next.upload_mbps))
  }

  useEffect(() => {
    let active = true
    api.speedTests(1).then((collection) => {
      if (active) show(collection.contracted_plan)
    }).catch((reason: unknown) => {
      if (active) setError(reason instanceof Error ? reason.message : String(reason))
    })
    return () => { active = false }
  }, [])

  // An empty field clears that rate. NaN must never reach the request: JSON
  // writes it as null, which would clear the rate the owner meant to set.
  // The range is the controller's: above 0, at most 100,000 Mbps.
  const parse = (text: string) => (text.trim() === '' ? null : Number(text))
  const save = async (event: React.FormEvent) => {
    event.preventDefault()
    const next = { download_mbps: parse(download), upload_mbps: parse(upload) }
    if ([next.download_mbps, next.upload_mbps].some((value) => value != null && !(Number.isFinite(value) && value > 0 && value <= 100000))) {
      setError('Enter each rate as a number of Mbps above 0 and up to 100,000, or leave it empty.')
      return
    }
    setBusy(true)
    setError('')
    setNotice('')
    try {
      show(await api.setInternetPlan(next))
      setNotice('Saved. Cloudflare speed-test results are compared with this plan from the next test on; a test against your own LibreSpeed server is not.')
    } catch (reason) {
      setError(reason instanceof Error ? reason.message : String(reason))
    } finally {
      setBusy(false)
    }
  }

  const rateText = (value: number | null | undefined) => (value == null ? 'Not set' : `${value} Mbps`)
  const changed = plan && plan.updated_at > 0
    ? `Last changed ${dateTimeMs(plan.updated_at)}${plan.updated_by ? ` by ${plan.updated_by}` : ''}.`
    : 'Never set.'

  return (
    <Group
      title="Internet plan"
      anchor="internet-plan"
      description="What you pay your provider for. Speed test results are compared with it. Saving it changes no router, so it needs no Preview or Apply."
    >
      {error && <div role="alert"><Banner tone="critical">{error}</Banner></div>}
      {!plan && !error && <p className="settings-readonly" role="status">Loading the plan…</p>}
      {plan && (readOnly ? <>
        <Row label="Download">{rateText(plan.download_mbps)}</Row>
        <Row label="Upload">{rateText(plan.upload_mbps)}</Row>
        <ReadOnlyLine reason={readOnly} />
      </> : (
        <form className="settings-plan-form" onSubmit={save}>
          <fieldset disabled={busy} className="settings-plan-fields">
            <Field label="Download (Mbps), optional" type="number" inputMode="decimal" max={100000} step="any"
              value={download} onChange={(event) => { setDownload(event.target.value); setNotice('') }} />
            <Field label="Upload (Mbps), optional" type="number" inputMode="decimal" max={100000} step="any"
              value={upload} onChange={(event) => { setUpload(event.target.value); setNotice('') }} />
          </fieldset>
          <p className="settings-row-help">Leave either rate blank to skip that comparison on future tests.</p>
          <div className="settings-actions">
            <Button type="submit" kind="primary" disabled={busy}>{busy ? 'Saving…' : 'Save plan'}</Button>
            {notice && <span className="settings-readonly-inline" role="status">{notice}</span>}
          </div>
        </form>
      ))}
      {plan && <p className="settings-row-help">
        {changed} Tests are measured from the controller host, so a comparison holds only when the controller uses
        this internet connection.
      </p>}
    </Group>
  )
}

// ---- Wireless ----

function WirelessSection({
  site, devices, readOnly, owner, onChanged,
}: {
  site: Site
  devices: Device[]
  readOnly: string
  owner: boolean
  onChanged: () => Promise<void>
}) {
  const mode = usePanelMode()
  const [editing, setEditing] = useState<Partial<WLAN> | null>(null)
  const [editingMesh, setEditingMesh] = useState<Partial<Mesh> | null>(null)
  // The open roaming SSID lives in the URL (`?section=wireless&roam=1`), so its panel can be linked and reloaded;
  // like the other screens' open panels, a change replaces the history entry.
  // One of the two status panels at a time: opening either clears the other's key.
  const [{ roam, steer }, setStatusQuery] = useUrlFilters({ roam: '', steer: '' })
  const roamingOpen = /^\d+$/.test(roam) ? Number(roam) : null
  const setRoamingOpen = useCallback((id: number | null) => setStatusQuery({ roam: id == null ? '' : String(id), steer: '' }), [setStatusQuery])
  const steeringOpen = /^\d+$/.test(steer) ? Number(steer) : null
  const setSteeringOpen = useCallback((id: number | null) => setStatusQuery({ steer: id == null ? '' : String(id), roam: '' }), [setStatusQuery])
  const needsBoth = site.networks.length === 0 || site.groups.length === 0
  const netName = (id: number) => site.networks.find((n) => n.id === id)?.name ?? `network ${id}`
  const groupName = (id: number) => site.groups.find((g) => g.id === id)?.name ?? `group ${id}`
  const security = (w: WLAN) => w.security_mode +
    (w.has_key || w.security_mode === 'none' || w.security_mode === 'owe' ? '' : ' · no passphrase set')

  const wlanColumns: Column<WLAN>[] = [
    {
      key: 'ssid', header: 'Name', width: 170, required: true,
      render: (w) => <span data-wlan={w.id}>
        <strong>{w.ssid}</strong>
        {!w.enabled && <span className="settings-muted"> · disabled</span>}
      </span>,
      sortBy: (w) => w.ssid,
    },
    { key: 'bands', header: 'Bands', width: 90, render: (w) => w.bands.join(' + '), sortBy: (w) => w.bands.join() },
    { key: 'security', header: 'Security', width: 124, render: security, sortBy: (w) => w.security_mode },
    // Priority 2 hides while a property panel is docked beside the table; the panel has them in full.
    { key: 'network', header: 'Network', kind: 'name', width: 112, minWidth: 100, priority: 2, render: (w) => netName(w.network_id), sortBy: (w) => netName(w.network_id) },
    { key: 'group', header: 'AP group', kind: 'name', width: 132, minWidth: 110, priority: 2, render: (w) => groupName(w.group_id), sortBy: (w) => groupName(w.group_id) },
  ]
  const meshColumns: Column<Mesh>[] = [
    {
      key: 'mesh', header: 'Mesh ID', width: 160, required: true,
      render: (m) => <span data-mesh={m.id}>
        <strong>{m.mesh_id}</strong>
        {!m.enabled && <span className="settings-muted"> · disabled</span>}
      </span>,
      sortBy: (m) => m.mesh_id,
    },
    { key: 'band', header: 'Band', width: 72, render: (m) => m.band, sortBy: (m) => m.band },
    {
      key: 'encryption', header: 'Encryption', width: 210,
      render: (m) => m.has_key
        ? 'encrypted (SAE)'
        : <span style={{ color: 'var(--warning)' }}>open — anyone in range can join</span>,
      sortBy: (m) => m.has_key ? 1 : 0,
    },
    { key: 'network', header: 'Network', kind: 'name', width: 110, minWidth: 100, priority: 2, render: (m) => m.network_id ? netName(m.network_id) : 'no network' },
    { key: 'group', header: 'AP group', kind: 'name', width: 120, minWidth: 110, priority: 2, render: (m) => m.group_id ? groupName(m.group_id) : 'no group' },
  ]
  const noop = useCallback(() => {}, [])

  return (
    <>
      <Group
        title={`Wireless networks · ${site.wlans.length}`}
        anchor="wlan-list"
        actions={
          <Button
            kind="primary"
            disabled={needsBoth || !!readOnly}
            onClick={() => {
              setEditingMesh(null)
              setRoamingOpen(null)
              setEditing({
                ssid: '',
                bands: ['2g', '5g'],
                security_mode: 'sae-mixed',
                pmf: '1',
                enabled: true,
                network_id: site.networks[0]?.id ?? 0,
                group_id: site.groups[0]?.id ?? 0,
                roaming: { ft: true, ft_over_ds: true, kv: true, ft_with_psk2: false },
                hidden: false,
                isolate: false,
                max_assoc: 0,
              })
            }}
          >
            Add a WLAN
          </Button>
        }
      >
        {needsBoth ? (
          <Banner>
            A WLAN needs a network to sit on and an AP group to publish it.
            Create one of each first, under Networks and Access point groups.
          </Banner>
        ) : (
          <DataGrid
            tableLabel="Wireless networks"
            noun="wireless networks"
            rows={site.wlans}
            rowKey={(w) => String(w.id)}
            columns={wlanColumns}
            list={{ state: 'security', facts: ['bands', 'group'] }}
            empty="No wireless networks yet."
            onRowClick={(w) => { setEditingMesh(null); setRoamingOpen(null); setEditing(w) }}
            panel={{
              key: editing?.id ? String(editing.id) : null,
              docked: mode === 'docked',
              onFollow: (w) => setEditing(w),
              onClose: () => setEditing(null),
              onOrder: noop,
            }}
          />
        )}
      </Group>

      <RoamingStatus
        site={site}
        open={roamingOpen}
        onOpen={(id) => { setEditing(null); setEditingMesh(null); setRoamingOpen(id) }}
      />

      <SteeringStatus
        open={steeringOpen}
        onOpen={(id) => { setEditing(null); setEditingMesh(null); setSteeringOpen(id) }}
      />

      <SignalMatrixSection owner={owner} />

      <Group
        title={`Mesh backhauls · ${site.meshes.length}`}
        anchor="mesh-list"
        actions={
          <Button
            kind="primary"
            disabled={needsBoth || !!readOnly}
            onClick={() => {
              setEditing(null)
              setRoamingOpen(null)
              setEditingMesh({
                mesh_id: '',
                band: '5g',
                enabled: true,
                network_id: site.networks[0]?.id ?? 0,
                group_id: site.groups[0]?.id ?? 0,
              })
            }}
          >
            Add a mesh
          </Button>
        }
      >
        {needsBoth ? (
          <Banner>
            A mesh needs a network to bridge and an AP group to carry it.
            Create one of each first, under Networks and Access point groups.
          </Banner>
        ) : (
          <DataGrid
            tableLabel="Mesh backhauls"
            noun="mesh backhauls"
            rows={site.meshes}
            rowKey={(m) => String(m.id)}
            columns={meshColumns}
            list={{ state: 'encryption', facts: ['band', 'group'] }}
            empty="No mesh backhauls. A mesh links APs over the air where you cannot run a cable — the devices still serve clients and their wired ports at the same time."
            onRowClick={(m) => { setEditing(null); setRoamingOpen(null); setEditingMesh(m) }}
            panel={{
              key: editingMesh?.id ? String(editingMesh.id) : null,
              docked: mode === 'docked',
              onFollow: (m) => setEditingMesh(m),
              onClose: () => setEditingMesh(null),
              onOrder: noop,
            }}
          />
        )}
      </Group>

      <Uplinks site={site} devices={devices} readOnly={readOnly} onChanged={onChanged} />
      <MeshHealth />
      <Neighbours site={site} readOnly={readOnly} />

      {editingMesh && (
        <MeshEditor
          key={editingMesh.id ?? 'new'}
          m={editingMesh}
          site={site}
          readOnly={readOnly}
          onClose={() => setEditingMesh(null)}
          onSaved={async () => {
            setEditingMesh(null)
            // A saved mesh makes the previous preview stale, and a stale
            // preview is the one thing this screen must never show.
            await onChanged()
          }}
        />
      )}

      {editing && (
        <WLANEditor
          key={editing.id ?? 'new'}
          w={editing}
          site={site}
          readOnly={readOnly}
          onClose={() => setEditing(null)}
          onSaved={async () => {
            setEditing(null)
            // A saved WLAN makes the previous preview stale, and a stale
            // preview next to an Apply button is the one thing this screen
            // must never show.
            await onChanged()
          }}
        />
      )}
    </>
  )
}

// ---- Access point groups ----

function GroupsSection({
  site, devices, readOnly, onChanged,
}: {
  site: Site
  devices: Device[]
  readOnly: string
  onChanged: () => Promise<void>
}) {
  const mode = usePanelMode()
  // A group's id, or 0 for the new-group form.
  const [open, setOpen] = useState<number | null>(null)
  const adopted = devices.filter(isManagedDevice)
  const group = open ? site.groups.find((g) => g.id === open) : undefined
  const noop = useCallback(() => {}, [])
  const wlansOf = (g: APGroup) => site.wlans.filter((w) => w.group_id === g.id).length
  const membersOf = (g: APGroup) => {
    const names = g.device_ids.map((id) => devices.find((d) => d.id === id)?.name).filter(Boolean)
    return names.length > 0 ? names.join(', ') : 'no devices'
  }
  const columns: Column<APGroup>[] = [
    { key: 'name', header: 'Name', width: 180, required: true, render: (g) => <strong data-group={g.id}>{g.name}</strong>, sortBy: (g) => g.name },
    { key: 'devices', header: 'Devices', kind: 'number', width: 90, render: (g) => g.device_ids.length, sortBy: (g) => g.device_ids.length },
    { key: 'members', header: 'Members', width: 240, priority: 2, render: membersOf },
    { key: 'wlans', header: 'Wireless networks', kind: 'number', width: 150, priority: 2, render: wlansOf, sortBy: wlansOf },
  ]

  return (
    <>
      <Group
        title={`Access point groups · ${site.groups.length}`}
        anchor="groups-list"
        description="A group is the set of APs a wireless network publishes on."
        actions={<Button kind="primary" disabled={!!readOnly} onClick={() => setOpen(0)}>Add a group</Button>}
      >
        <DataGrid
          tableLabel="Access point groups"
          noun="access point groups"
          rows={site.groups}
          rowKey={(g) => String(g.id)}
          columns={columns}
          list={{ state: 'devices', facts: ['members'] }}
          empty="A group is the set of APs a WLAN publishes on. Create one to get started."
          onRowClick={(g) => setOpen(g.id)}
          panel={{
            key: group ? String(group.id) : null,
            docked: mode === 'docked',
            onFollow: (g) => setOpen(g.id),
            onClose: () => setOpen(null),
            onOrder: noop,
          }}
        />
        <p className="settings-group-description" data-setting="overrides">
          Per-device overrides (do not publish here, hide here, isolate clients here) are in each
          device&apos;s panel, under Manage.
        </p>
      </Group>
      {open === 0 && (
        <GroupPanel key="new" g={null} devices={adopted} readOnly={readOnly} onClose={() => setOpen(null)} onChanged={onChanged}
          onCreated={() => setOpen(null)} />
      )}
      {group && (
        <GroupPanel key={group.id} g={group} devices={adopted} readOnly={readOnly} onClose={() => setOpen(null)} onChanged={onChanged}
          onCreated={() => {}} />
      )}
    </>
  )
}

function GroupPanel({
  g, devices, readOnly, onClose, onChanged, onCreated,
}: {
  g: APGroup | null
  devices: Device[]
  readOnly: string
  onClose: () => void
  onChanged: () => Promise<void>
  onCreated: () => void
}) {
  const [name, setName] = useState('')
  const [saving, setSaving] = useState(false)
  const [err, setErr] = useState('')
  const [deleting, setDeleting] = useState(false)
  const [deleteError, setDeleteError] = useState('')
  const [membershipOverride, setMembershipOverride] = useState<number[] | null>(null)
  const [membershipBusy, setMembershipBusy] = useState(false)
  const [membershipError, setMembershipError] = useState('')
  const desiredMembership = useRef<number[] | null>(null)
  const membershipQueue = useRef<Promise<void> | null>(null)

  function toggle(group: APGroup, deviceID: number) {
    const current = desiredMembership.current ?? group.device_ids
    const next = current.includes(deviceID)
      ? current.filter((id) => id !== deviceID)
      : [...current, deviceID]
    desiredMembership.current = next
    setMembershipOverride(next)
    setMembershipBusy(true)
    setMembershipError('')

    const previous = membershipQueue.current ?? Promise.resolve()
    const task = previous.catch(() => undefined).then(async () => {
      await api.saveGroup({ id: group.id, name: group.name, device_ids: next })
    })
    membershipQueue.current = task

    void task.then(
      () => finishMembership(task, ''),
      (e) => finishMembership(task, e instanceof Error ? e.message : String(e)),
    )
  }

  async function finishMembership(task: Promise<void>, error: string) {
    if (membershipQueue.current !== task) return
    await onChanged()
    if (membershipQueue.current !== task) return
    membershipQueue.current = null
    desiredMembership.current = null
    setMembershipOverride(null)
    setMembershipBusy(false)
    if (error) setMembershipError(error)
  }

  async function create() {
    setSaving(true)
    setErr('')
    try {
      await api.saveGroup({ name: name.trim(), device_ids: [] })
      await onChanged()
      onCreated()
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e))
    } finally {
      setSaving(false)
    }
  }

  async function remove(group: APGroup) {
    setDeleting(true)
    setDeleteError('')
    try {
      await api.deleteGroup(group.id)
      await onChanged()
      onClose()
    } catch (e) {
      setDeleteError(e instanceof Error ? e.message : String(e))
    } finally {
      setDeleting(false)
    }
  }

  const footer = g
    ? <>
      <Button onClick={onClose}>Close</Button>
      <Button aria-label={`Delete AP group ${g.name}`} disabled={deleting || !!readOnly} onClick={() => remove(g)}>
        {deleting ? 'Deleting…' : 'Delete'}
      </Button>
      {readOnly && <span className="settings-readonly-inline">{readOnly}</span>}
      {deleteError && <div role="alert" style={{ flexBasis: '100%' }}><Banner tone="critical">{deleteError}</Banner></div>}
    </>
    : <>
      <Button kind="primary" disabled={saving || !name.trim() || !!readOnly} onClick={create}>
        {saving ? 'Saving…' : 'Save'}
      </Button>
      <Button onClick={onClose}>Cancel</Button>
      {readOnly && <span className="settings-readonly-inline">{readOnly}</span>}
    </>

  return (
    <EditorPanel name={g ? g.name : 'New AP group'} meta={g ? 'AP group' : undefined} rowAttr="group" rowID={g?.id} onClose={onClose} footer={footer}>
      {err && <div role="alert"><Banner tone="critical">{err}</Banner></div>}
      {g ? (
        <PanelSection title="Devices">
          <div className="settings-checks">
            {devices.length === 0 && <span className="settings-muted">No adopted devices yet.</span>}
            {devices.map((d) => (
              <label key={d.id} className="settings-check">
                <input
                  type="checkbox"
                  checked={(membershipOverride ?? g.device_ids).includes(d.id)}
                  disabled={!!readOnly}
                  onChange={() => toggle(g, d.id)}
                />
                {d.name}
              </label>
            ))}
          </div>
          {membershipBusy && <div className="settings-muted">Saving membership changes…</div>}
          {membershipError && <div role="alert"><Banner tone="critical">{membershipError}</Banner></div>}
        </PanelSection>
      ) : (
        <PanelSection title="New AP group">
          <Field
            label="New AP group name"
            value={name}
            autoFocus
            placeholder="new group"
            onChange={(e) => setName(e.target.value)}
          />
          <p className="settings-note">Devices are chosen once the group exists.</p>
        </PanelSection>
      )}
    </EditorPanel>
  )
}

// ---- Networks ----

function NetworksSection({
  site, devices, readOnly, onChanged, openPrimaryIPv6 = false, onPrimaryIPv6Opened,
}: {
  site: Site
  devices: Device[]
  readOnly: string
  onChanged: () => void
  openPrimaryIPv6?: boolean
  onPrimaryIPv6Opened?: () => void
}) {
  const mode = usePanelMode()
  // A network, or the blank one of the new-network form.
  const [editing, setEditing] = useState<SiteNetwork | 'new' | null>(null)
  // The LAN port whose role is open. One panel at a time: opening either list's row closes the other's.
  const [editingPort, setEditingPort] = useState<string | null>(null)
  const [focusIPv6Editor, setFocusIPv6Editor] = useState(false)
  const openedIPv6Intent = useRef(false)
  const primaryNetwork = site.networks.find((network) => network.vlan <= 1) ?? site.networks[0]
  const noop = useCallback(() => {}, [])

  useEffect(() => {
    if (!openPrimaryIPv6 || openedIPv6Intent.current || !primaryNetwork) return
    openedIPv6Intent.current = true
    setFocusIPv6Editor(true)
    setEditing(primaryNetwork)
    onPrimaryIPv6Opened?.()
  }, [onPrimaryIPv6Opened, openPrimaryIPv6, primaryNetwork])
  // Spelled out under the table, not only inside a tooltip. A hover on a glyph
  // is not where the only copy of an instruction belongs.
  const zoneProblems = site.networks
    .map((n) => zoneWarning(n.zone, n.name, n.vlan))
    .filter((w): w is string => w !== null)
  const columns: Column<SiteNetwork>[] = [
    {
      key: 'name',
      header: 'Name',
      width: 160,
      required: true,
      render: (n) => (
        <span data-network={n.id} style={{ display: 'inline-flex', alignItems: 'center', gap: 6 }}>
          <span
            title={n.enabled ? 'enabled' : 'disabled'}
            style={{
              width: 6, height: 6, borderRadius: '50%',
              background: n.enabled ? 'var(--good)' : 'var(--text-muted)',
            }}
          />
          <strong>{n.name}</strong>
        </span>
      ),
      sortBy: (n) => n.name,
    },
    {
      key: 'vlan',
      header: 'VLAN',
      kind: 'number',
      width: 72,
      render: (n) => n.vlan,
      sortBy: (n) => n.vlan,
    },
    {
      key: 'subnet',
      header: 'Subnet',
      kind: 'ip',
      width: 140,
      render: (n) =>
        n.cidr || <Unknown why="no address is set, so this network gets a VLAN and no addressing" />,
      sortBy: (n) => n.cidr ?? '',
    },
    {
      key: 'ipv6',
      header: 'IPv6',
      width: 130,
      priority: 2,
      render: ipv6Status,
      sortBy: ipv6Status,
    },
    {
      key: 'zone',
      header: 'Firewall zone',
      width: 120,
      priority: 2,
      render: (n) => n.zone,
      sortBy: (n) => n.zone,
    },
  ]
  const open = editing && editing !== 'new' ? editing : null
  return (
    <>
      <Group
        title={`Networks · ${site.networks.length}`}
        anchor="networks-list"
        description={<>
          A network is the L2/L3 segment a WLAN puts clients on. For a simple
          setup one network named <code>lan</code> on VLAN 1 is enough.
        </>}
        actions={
          <Button kind="primary" disabled={!!readOnly} onClick={() => { setFocusIPv6Editor(false); setEditingPort(null); setEditing('new') }}>
            Add a network
          </Button>
        }
      >
        {/* The one grid, per UI-SPEC §5 — the same component the clients and
            devices screens use. */}
        <DataGrid
          tableLabel="Networks"
          noun="networks"
          list={{ state: 'ipv6', facts: ['vlan', 'subnet'] }}
          rows={site.networks}
          rowKey={(n) => String(n.id)}
          columns={columns}
          onRowClick={(n) => {
            setFocusIPv6Editor(false)
            setEditingPort(null)
            setEditing(n)
          }}
          empty="No networks yet. Add one."
          panel={{
            key: open ? String(open.id) : null,
            docked: mode === 'docked',
            onFollow: (n) => { setFocusIPv6Editor(false); setEditing(n) },
            onClose: () => setEditing(null),
            onOrder: noop,
          }}
        />
        {zoneProblems.map((w) => (
          <div key={w} className="settings-warning-line">
            {w}
          </div>
        ))}
      </Group>
      <LANPortRoles
        site={site}
        devices={devices}
        readOnly={readOnly}
        open={editingPort}
        onOpen={(key) => { setEditing(null); setEditingPort(key) }}
        onClose={() => setEditingPort(null)}
        onChanged={onChanged}
      />
      {editing && (
        <NetworkEditor
          key={open ? open.id : 'new'}
          n={editing === 'new' ? blankNetwork() : editing}
          isNew={editing === 'new'}
          zones={site.zones ?? []}
          focusIPv6={focusIPv6Editor}
          readOnly={readOnly}
          onClose={() => {
            setEditing(null)
            setFocusIPv6Editor(false)
          }}
          onChanged={onChanged}
        />
      )}
    </>
  )
}

interface LANPortRow {
  known: boolean
  key: string
  deviceID: number
  device: string
  port: string
  mode: PortRole['mode']
  networkID: number
  summary: string
}

/** Every LAN port the devices reported, with the role saved for it. A port with no saved role is a trunk. */
function LANPortRoles({
  site, devices, readOnly, open, onOpen, onClose, onChanged,
}: {
  site: Site
  devices: Device[]
  readOnly: string
  open: string | null
  onOpen: (key: string) => void
  onClose: () => void
  onChanged: () => void
}) {
  const mode = usePanelMode()
  const noop = useCallback(() => {}, [])
  const ports = (site.lan_ports ?? []).flatMap((entry) => entry.ports.map((port) => ({ device_id: entry.device_id, port, known: true })))
  for (const role of site.port_roles ?? []) {
    if (!ports.some((p) => p.device_id === role.device_id && p.port === role.port)) {
      ports.push({ device_id: role.device_id, port: role.port, known: false })
    }
  }
  const rows: LANPortRow[] = ports.map((entry) => {
    const port = entry.port
    const saved = (site.port_roles ?? []).find((role) => role.device_id === entry.device_id && role.port === port)
    const access = saved?.mode === 'access'
    const net = access ? site.networks.find((network) => network.id === saved.network_id) : undefined
    return {
      known: entry.known,
      key: `${entry.device_id}:${port}`,
      deviceID: entry.device_id,
      device: devices.find((device) => device.id === entry.device_id)?.name || `Device ${entry.device_id}`,
      port,
      mode: access ? 'access' : 'trunk',
      networkID: saved?.network_id ?? 0,
      summary: access ? `Access · ${net ? `${net.name} (VLAN ${net.vlan})` : 'unknown network'}` : 'Trunk',
    }
  })
  const columns: Column<LANPortRow>[] = [
    { key: 'port', header: 'Port', width: 120, required: true, render: (row) => <strong data-lan-port={row.key}>{row.port}</strong>, sortBy: (row) => row.port },
    { key: 'device', header: 'Device', width: 180, render: (row) => row.device, sortBy: (row) => row.device },
    { key: 'role', header: 'Role', width: 240, render: (row) => row.summary, sortBy: (row) => row.summary },
  ]
  const row = rows.find((candidate) => candidate.key === open)
  return (
    <>
      <Group
        title="LAN port roles"
        anchor="lan-port-roles"
        description={<>
          Each known LAN port is a trunk until you save another role.{' '}
          <Why label="Why? About LAN port roles" title="LAN port roles">
            <span>
              A trunk stays in VLAN 1 exactly as the router has it now, and every
              additional VLAN is tagged. An access port is untagged on one network
              only (VLAN 2 or higher) and is removed from VLAN 1, so an ordinary
              switch behind that port sees a single network. WAN is not listed.
              The default trunk does not change a port you have not assigned.
              Switching an access port back to trunk returns it to VLAN 1 as it was before.
            </span>
          </Why>
        </>}
      >
        <DataGrid
          tableLabel="LAN port roles"
          noun="LAN ports"
          rows={rows}
          rowKey={(r) => r.key}
          columns={columns}
          list={{ state: 'role', facts: ['device'] }}
          empty="No device has reported named LAN switch ports. Port names come from the board description read at adoption. WAN is omitted, and names are not guessed."
          onRowClick={(r) => onOpen(r.key)}
          panel={{
            key: row?.key ?? null,
            docked: mode === 'docked',
            onFollow: (r) => onOpen(r.key),
            onClose,
            onOrder: noop,
          }}
        />
      </Group>
      {row && (
        <PortRoleEditor key={row.key} row={row} site={site} readOnly={readOnly} onClose={onClose} onChanged={onChanged} />
      )}
    </>
  )
}

function PortRoleEditor({
  row, site, readOnly, onClose, onChanged,
}: {
  row: LANPortRow
  site: Site
  readOnly: string
  onClose: () => void
  onChanged: () => void
}) {
  const accessNets = site.networks.filter((n) => n.enabled && n.vlan > 1)
  const [mode, setMode] = useState(row.known ? row.mode : 'trunk')
  const [networkID, setNetworkID] = useState(row.networkID || (accessNets[0]?.id ?? 0))
  const [saving, setSaving] = useState(false)
  const [err, setErr] = useState('')
  // A saved network that was since disabled or moved to VLAN 1 is not swapped for another: the operator picks one.
  const activeNetwork = accessNets.some((n) => n.id === networkID) ? networkID : 0

  async function save() {
    setSaving(true)
    setErr('')
    try {
      await api.savePortRole({
        device_id: row.deviceID,
        port: row.port,
        mode,
        ...(mode === 'access' ? { network_id: activeNetwork } : {}),
      })
      onChanged()
      onClose()
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e))
    } finally {
      setSaving(false)
    }
  }

  return (
    <EditorPanel
      name={`${row.device} · ${row.port}`}
      meta="LAN port"
      rowAttr="lan-port"
      rowID={row.key}
      onClose={onClose}
      footer={<>
        <Button
          kind="primary"
          aria-label="Save port role"
          disabled={saving || (mode === 'access' && !activeNetwork) || !!readOnly}
          onClick={save}
        >
          {saving ? 'Saving…' : 'Save'}
        </Button>
        <Button onClick={onClose}>Cancel</Button>
        {readOnly && <span className="settings-readonly-inline">{readOnly}</span>}
      </>}
    >
      <div className="settings-form-stack">
        {err && <div role="alert"><Banner tone="critical">{err}</Banner></div>}
        <PanelSection title="Port role">
          <div style={{ display: 'grid', gap: 10 }}>
            <Choice
              label="Role"
              options={[
                { v: 'trunk', l: 'Trunk' },
                ...(row.known ? [{ v: 'access', l: 'Access' }] : []),
              ]}
              value={[mode]}
              onChange={([value]) => setMode(value as PortRole['mode'])}
            />
            {!row.known && <p className="settings-note">This port is no longer reported by the device. Choose Trunk to clear its saved role.</p>}
            {mode === 'access' && <p className="settings-note">Do not choose the port this device, or another managed device, is connected through.</p>}
            {mode === 'access' && (accessNets.length === 0 ? (
              <p role="note" className="settings-note">
                Add a network with VLAN 2 or higher before assigning an access port.
                VLAN 1 is the router’s existing management LAN and cannot be the access network.
              </p>
            ) : (
              <>
                <Choice
                  label="Network"
                  options={accessNets.map((n) => ({ v: String(n.id), l: `${n.name} (VLAN ${n.vlan})` }))}
                  value={[String(activeNetwork)]}
                  onChange={([value]) => setNetworkID(Number(value))}
                />
                {!activeNetwork && (
                  <p role="note" className="settings-note">
                    The network saved for this port is disabled or on VLAN 1. Choose another network, or Trunk.
                  </p>
                )}
              </>
            ))}
            <p className="settings-note">
              Saving changes the site model only. Preview, then Apply, is what writes a router.
            </p>
          </div>
        </PanelSection>
      </div>
    </EditorPanel>
  )
}

function blankNetwork(): SiteNetwork {
  return {
    id: 0, name: '', vlan: 1, cidr: '', zone: '', dhcp: { ...DEFAULT_DHCP }, ipv6: { ...DEFAULT_IPV6 }, enabled: true,
  } as SiteNetwork
}

/**
 * The WLAN editor.
 *
 * The passphrase field starts empty on an edit and is only sent when typed.
 * The server treats an empty key on an update as "leave it alone", so changing
 * a band or a roaming toggle never requires the operator — or this screen — to
 * hold the secret.
 */
function WLANEditor({
  w,
  site,
  readOnly,
  onClose,
  onSaved,
}: {
  w: Partial<WLAN>
  site: Site
  readOnly: string
  onClose: () => void
  onSaved: () => void | Promise<void>
}) {
  // Seeded through the same clamp that guards the mode change.
  //
  // A WLAN persisted as sae-mixed with pmf="0" — writable by an earlier build,
  // by the mode-switch hole fixed in 08ed4a5, or by a plain POST to the API —
  // opened with two buttons and neither selected, then re-saved the value it
  // had never shown. Guarding one door and not the other is not guarding.
  const [draft, setDraft] = useState<Partial<WLAN>>({
    ...w,
    key: '',
    pmf: clampPMF((w.security_mode ?? 'sae-mixed') as WLAN['security_mode'], w.pmf),
  })
  // The last PMF the OPERATOR chose, before any mode-driven coercion.
  //
  // Mode changes clamp from THIS rather than from the already-clamped draft.
  // Clamping from the draft loses a deliberate choice on a round trip: a
  // Required network detoured through Open comes back Disabled, and a Disabled
  // one — the exact state the mwlwifi defect tells operators to use — detoured
  // through WPA3 comes back Required. Neither touched the PMF control, and the
  // apply preview names the section and a count of options, never the value, so
  // the change appears nowhere.
  const [chosenPMF, setChosenPMF] = useState<WLAN['pmf']>(w.pmf ?? '1')
  const [saving, setSaving] = useState(false)
  const [err, setErr] = useState('')
  const [deleting, setDeleting] = useState(false)
  const [deleteError, setDeleteError] = useState('')
  const set = (patch: Partial<WLAN>) => setDraft((d) => ({ ...d, ...patch }))

  const needsKey =
    draft.security_mode === 'sae' ||
    draft.security_mode === 'sae-mixed' ||
    draft.security_mode === 'psk2'
  // 802.11r on WPA2-PSK breaks some older clients, so it is an explicit
  // opt-in rather than something the renderer decides quietly.
  const ftOnPSK2 = draft.roaming?.ft && draft.security_mode === 'psk2'

  async function save() {
    setSaving(true)
    try {
      await api.saveWLAN(draft)
      onSaved()
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e))
    } finally {
      setSaving(false)
    }
  }

  async function remove() {
    setDeleting(true)
    setDeleteError('')
    try {
      await api.deleteWLAN(w.id!)
      await onSaved()
    } catch (e) {
      setDeleteError(e instanceof Error ? e.message : String(e))
    } finally {
      setDeleting(false)
    }
  }

  const footer = <>
    <Button kind="primary" disabled={saving || !draft.ssid || !!readOnly} onClick={save}>
      {saving ? 'Saving…' : 'Save'}
    </Button>
    <Button onClick={onClose}>Cancel</Button>
    {w.id && <DeleteConfirm name={w.ssid ?? ''} deleting={deleting} error={deleteError} disabled={!!readOnly} onDelete={remove} />}
    {readOnly && <span className="settings-readonly-inline">{readOnly}</span>}
  </>

  return (
    <EditorPanel
      name={w.id ? (w.ssid ?? '') : 'New wireless network'}
      meta={w.id ? 'Wireless network' : undefined}
      rowAttr="wlan"
      rowID={w.id}
      onClose={onClose}
      footer={footer}
    >
      <div className="settings-form">
        {err && <div role="alert"><Banner tone="critical">{err}</Banner></div>}

        <Field
          label="SSID"
          value={draft.ssid ?? ''}
          autoFocus
          onChange={(e) => set({ ssid: e.target.value })}
        />

        <Choice
          label="Bands"
          multi
          options={[
            { v: '2g', l: '2.4 GHz' },
            { v: '5g', l: '5 GHz' },
            { v: '6g', l: '6 GHz' },
          ]}
          value={draft.bands ?? []}
          onChange={(bands) => set({ bands })}
        />
        <div style={{ fontSize: 12, color: 'var(--text-muted)', marginTop: -6 }}>
          A band no device in the group has is simply not rendered there — the
          preview says which options were left out and why.
        </div>

        <Choice
          label="Security"
          options={[
            { v: 'sae-mixed', l: 'WPA2/WPA3' },
            { v: 'sae', l: 'WPA3 only' },
            { v: 'psk2', l: 'WPA2 only' },
            { v: 'owe', l: 'Enhanced open' },
            { v: 'none', l: 'Open' },
          ]}
          value={[draft.security_mode ?? 'sae-mixed']}
          onChange={([m]) =>
            // The PMF value travels with the mode. Changing to WPA2/WPA3 while
            // PMF was "Disabled" left a draft holding a value that mode does
            // not offer: no button rendered as selected, and saving stored a
            // setting the form never showed. The renderer coerces it safely,
            // but a form should not produce a value it will not display.
            set({
              security_mode: m as WLAN['security_mode'],
              pmf: clampPMF(m as WLAN['security_mode'], chosenPMF),
            })
          }
        />

        {/* Protected management frames.
            Absent from this form until now, while the renderer wrote
            ieee80211w on every WLAN from a value hardcoded at creation. That
            made the driver-defect warning unactionable: it told an operator to
            turn PMF off on hardware that cannot do it, and there was nowhere to
            do that. WPA3 mandates it, so the control is hidden rather than
            shown-and-ignored when SAE is selected — the renderer forces it back
            on there regardless, and offering a choice the renderer overrides is
            worse than offering none. */}
        {/* Hidden where the mode fixes the answer, and constrained where it
            sets a floor. Offering a value the renderer will override is worse
            than offering none: SAE and OWE both mandate PMF, and on a
            transitional network "Disabled" silently removes the WPA3 half of a
            network still advertising it. Open has no RSN, so nothing to
            protect — and a WLAN switched to Open used to keep the pmf="1" every
            draft is created with, which then rendered onto the device where an
            operator could not see it, let alone clear it. */}
        {draft.security_mode !== 'sae' &&
          draft.security_mode !== 'owe' &&
          draft.security_mode !== 'none' && (
          <>
            <Choice
              label="Protected management frames"
              options={
                draft.security_mode === 'sae-mixed'
                  ? [
                      { v: '1', l: 'Optional' },
                      { v: '2', l: 'Required' },
                    ]
                  : [
                      { v: '1', l: 'Optional' },
                      { v: '2', l: 'Required' },
                      { v: '0', l: 'Disabled' },
                    ]
              }
              value={[draft.pmf ?? '1']}
              onChange={([v]) => {
                // Remember what was actually picked, so a later mode detour
                // can return to it rather than to whatever the clamp produced.
                setChosenPMF(v as WLAN['pmf'])
                set({ pmf: v as WLAN['pmf'] })
              }}
            />
            <div style={{ fontSize: 12, color: 'var(--text-muted)', marginTop: -6 }}>
              Protects deauthentication and disassociation frames. Leave it on
              unless a radio cannot do it — some drivers accept the setting and
              do not implement it, and the apply preview names the ones known to.
              It cannot be varied per device: APs in one mobility domain must
              agree, or 802.11r roaming fails intermittently rather than cleanly.
            </div>
          </>
        )}

        {needsKey && (
          <>
            <Field
              label={w.id ? 'Passphrase (leave blank to keep the current one)' : 'Passphrase'}
              type="password"
              autoComplete="new-password"
              value={draft.key ?? ''}
              onChange={(e) => set({ key: e.target.value })}
            />
            {w.id && !draft.key && (
              <div style={{ fontSize: 12, color: 'var(--text-muted)', marginTop: -6 }}>
                {w.has_key
                  ? 'The existing passphrase stays as it is.'
                  : 'This network has no passphrase yet and will not apply until it does.'}
              </div>
            )}
          </>
        )}

        <Choice
          label="Network"
          options={site.networks.map((n) => ({ v: String(n.id), l: `${n.name} (VLAN ${n.vlan})` }))}
          value={[String(draft.network_id ?? '')]}
          onChange={([v]) => set({ network_id: Number(v) })}
        />
        <Choice
          label="AP group"
          options={site.groups.map((g) => ({
            v: String(g.id),
            l: `${g.name} (${g.device_ids.length} device${g.device_ids.length === 1 ? '' : 's'})`,
          }))}
          value={[String(draft.group_id ?? '')]}
          onChange={([v]) => set({ group_id: Number(v) })}
        />

        <div>
          <div style={{ fontSize: 12, color: 'var(--text-secondary)', marginBottom: 4 }}>
            Roaming
          </div>
          <Toggle
            label="802.11r fast transition"
            on={!!draft.roaming?.ft}
            onChange={(v) =>
              set({ roaming: { ...draft.roaming!, ft: v } })
            }
          />
          <Toggle
            label="802.11k/v neighbour reports and BSS transition"
            on={!!draft.roaming?.kv}
            onChange={(v) => set({ roaming: { ...draft.roaming!, kv: v } })}
          />
          <div style={{ fontSize: 12, color: 'var(--text-muted)', marginTop: 4 }}>
            Every AP in the group gets the same mobility domain, derived from the
            site identifier. This is the thing that is essentially impossible to
            keep consistent by hand.
          </div>
          {ftOnPSK2 && (
            <div style={{ marginTop: 8 }}>
              <Banner tone="warning">
                802.11r on WPA2-only breaks association for some older clients.
                It is applied only if you tick this.
              </Banner>
              <Toggle
                label="I accept the WPA2 + 802.11r compatibility risk"
                on={!!draft.roaming?.ft_with_psk2}
                onChange={(v) =>
                  set({ roaming: { ...draft.roaming!, ft_with_psk2: v } })
                }
              />
            </div>
          )}
        </div>

        <div>
          <Toggle label="Enabled" on={!!draft.enabled} onChange={(v) => set({ enabled: v })} />
          <Toggle label="Hide the SSID" on={!!draft.hidden} onChange={(v) => set({ hidden: v })} />
          <Toggle
            label="Isolate clients on this access point"
            on={!!draft.isolate}
            onChange={(v) => set({ isolate: v })}
          />
          <div style={{ fontSize: 12, color: 'var(--text-muted)', margin: '-2px 0 4px' }}>
            Requests BSS isolation and verifies bridge-port isolation across radios
            on one AP. Verify client behavior after applying; different APs still
            need additional switch or bridge policy.
          </div>
          {/* The AP half of a wireless uplink. Off unless asked for, because it
              changes what the access points accept from the air rather than
              merely what they advertise — and it is the half people forget:
              configure the joining device and not this, and the device
              associates as an ordinary client while everything behind it stays
              dark. */}
          <Toggle
            label="Allow devices to join this network as a wireless bridge"
            on={!!draft.allow_uplink}
            onChange={(v) => set({ allow_uplink: v })}
          />
        </div>

        <div style={{ fontSize: 12, color: 'var(--text-muted)' }}>
          Saving writes the site model only. Nothing reaches a device until you
          preview and apply.
        </div>
      </div>
    </EditorPanel>
  )
}

// Zone names the device already owns. oonfeeWRT will not edit the operator's
// own firewall zones, so a network asking for one is refused at preview — said
// here too, where it can actually be fixed.
const deviceOwnedZones = ['lan', 'wan']

// fw4's limit on a zone NAME. Two zones that differ only past it are one zone
// to the device, which renderZones refuses rather than silently merging.
const maxZoneName = 11

// Exactly the identifier the model and renderer give fw4. Punctuation other
// than separators is dropped, separators become underscores, and fw4 reads at
// most 11 characters. Validation must reason about this value: `wan!` is still
// the device's real `wan` zone, and current fw4 rejects an identifier beginning
// with a digit even though UCI itself accepts it.
function firewallZoneIdentifier(zone: string): { base: string; id: string } {
  let base = ''
  for (const ch of zone.trim().toLowerCase()) {
    if (/[a-z0-9]/.test(ch)) base += ch
    else if (ch === '_' || ch === '-' || ch === ' ') base += '_'
  }
  base = base.replace(/^_+|_+$/g, '')
  return { base, id: (base || 'net').slice(0, maxZoneName) }
}

// A zone name the operator can actually type, derived from the network's own
// name — which is what a network created today defaults to.
function suggestZone(networkName: string): string {
  const base = networkName.trim().toLowerCase().replace(/[^a-z0-9]+/g, '_')
    .replace(/^_+|_+$/g, '')
  let distinct = base && !deviceOwnedZones.includes(base) ? base : `${base || 'net'}_zone`
  if (/^[0-9]/.test(distinct)) distinct = `net_${distinct}`
  return distinct.slice(0, maxZoneName).replace(/_+$/, '') || 'guest'
}

// What is wrong, and what to type instead.
//
// The first version said only what was wrong. It was accurate, and the
// operator's reply was "I'm not actually sure what to do" — so it was half a
// message. STATUS §6 already has the rule about advice that names an action,
// and this broke it on the very screen where it was written.
//
// vlan is taken because a network on VLAN 0 or 1 renders NO firewall zone at
// all: renderNetwork returns early, that traffic being the device's own LAN.
// Its zone is inert, so flagging it is a warning on a row nobody can act on.
function zoneWarning(zone: string, networkName: string, vlan: number): string | null {
  const raw = zone.trim()
  if (!raw || vlan <= 1) return null
  const { base, id } = firewallZoneIdentifier(raw)
  const fix = suggestZone(networkName)
  const owned = deviceOwnedZones.map((q) => `"${q}"`).join(' or ')
  if (!base) {
    return `Zone "${raw}" contains no usable letters or digits, so OpenWrt cannot create it. To fix it: type a name such as "${fix}".`
  }
  if (/^[0-9]/.test(base)) {
    return `Zone "${raw}" renders as "${id}", which starts with a digit and is rejected by current OpenWrt fw4. To fix it: start the name with a letter, for example "${fix}".`
  }
  if (deviceOwnedZones.includes(id)) {
    return `Zone "${raw}" renders as "${id}", which belongs to the device, not to oonfeeWRT. Applying this network would be refused because oonfeeWRT never edits config it did not write. To fix it: type a different name, for example "${fix}". The rendered name must not be ${owned}.`
  }
  if (base.length > maxZoneName) {
    return `Zone "${raw}" is longer than fw4 reads. Only the first ${maxZoneName} rendered characters count, so the device sees "${id}" — and any other zone matching that far becomes the same zone. To fix it: shorten it, for example "${fix}".`
  }
  return null
}

function zoneReassignmentWarning(
  original: string,
  target: string,
  vlan: number,
  zones: Site['zones'],
): string | null {
  const name = target.trim()
  if (vlan <= 1 || !name || name === original || zones.some(
    (zone) => zone.name === name && zone.explicit,
  )) return null
  return `Moving this network to zone “${name}” uses the legacy policy until you define one: Internet/WAN is allowed and every other managed zone is blocked. Review Policy Engine, then Preview before Apply.`
}

type DHCPSettings = NonNullable<SiteNetwork['dhcp']>
type IPv6Settings = SiteNetwork['ipv6']

const DEFAULT_DHCP: DHCPSettings = {
  enabled: true,
  start: 100,
  limit: 150,
  leasetime: '12h',
}

const DEFAULT_IPV6: IPv6Settings = {
  mode: 'preserve',
  assignment_length: 60,
}

function dhcpFor(n: SiteNetwork): DHCPSettings {
  return n.dhcp ?? DEFAULT_DHCP
}

function ipv6For(n: SiteNetwork): IPv6Settings {
  const value = n.ipv6
  if (!value || !['preserve', 'prefix_delegation', 'disabled'].includes(value.mode)) {
    return DEFAULT_IPV6
  }
  return {
    mode: value.mode,
    assignment_length: Number.isInteger(value.assignment_length)
      ? value.assignment_length
      : DEFAULT_IPV6.assignment_length,
  }
}

function ipv6AssignmentProblem(ipv6: IPv6Settings): string | null {
  if (!Number.isInteger(ipv6.assignment_length) || ipv6.assignment_length < 48 ||
      ipv6.assignment_length > 64) {
    return 'Assignment length must be a whole prefix from /48 through /64.'
  }
  return null
}

function ipv6Status(n: SiteNetwork): string {
  const ipv6 = ipv6For(n)
  if (ipv6.mode === 'disabled') return 'Disabled'
  if (ipv6.mode === 'prefix_delegation') return `Prefix delegation · /${ipv6.assignment_length}`
  return 'Router managed'
}

// What a /nn actually gives you, derived rather than stored. DHCP uses the
// same offset/count vocabulary OpenWrt writes to /etc/config/dhcp.
function subnetFacts(
  cidr: string,
  dhcp: DHCPSettings,
): { label: string; value: string }[] | null {
  const m = /^(\d+)\.(\d+)\.(\d+)\.(\d+)\/(\d+)$/.exec(cidr.trim())
  if (!m) return null
  const octets = [1, 2, 3, 4].map((i) => Number(m[i]))
  const bits = Number(m[5])
  if (octets.some((o) => o > 255) || bits < 8 || bits > 30) return null
  const addr = octets.reduce((acc, o) => acc * 256 + o, 0)
  const mask = bits === 0 ? 0 : (0xffffffff << (32 - bits)) >>> 0
  const network = (addr & mask) >>> 0
  const broadcast = (network | (~mask >>> 0)) >>> 0
  const dot = (n: number) =>
    [24, 16, 8, 0].map((sh) => (n >>> sh) & 255).join('.')
  const usable = Math.max(0, broadcast - network - 1)
  const poolStart = network + dhcp.start
  const poolEnd = network + dhcp.start + dhcp.limit - 1
  const facts = [
    { label: 'Gateway IP', value: dot(addr) },
    { label: 'Netmask', value: dot(mask) },
    { label: 'Broadcast IP', value: dot(broadcast) },
    { label: 'Usable IPs', value: String(usable) },
  ]
  const gatewayOffset = addr - network
  if (
    dhcp.enabled && dhcp.start >= 1 && dhcp.limit >= 1 &&
    poolEnd < broadcast &&
    (gatewayOffset < dhcp.start || gatewayOffset > dhcp.start + dhcp.limit - 1)
  ) {
    facts.push({ label: 'DHCP range', value: `${dot(poolStart)} – ${dot(poolEnd)}` })
    facts.push({ label: 'Lease time', value: dhcp.leasetime })
  }
  return facts
}

function dhcpProblem(cidr: string, dhcp: DHCPSettings): string | null {
  if (!dhcp.enabled) return null
  if (!Number.isInteger(dhcp.start) || dhcp.start < 1) {
    return 'Pool start must be at least 1.'
  }
  if (!Number.isInteger(dhcp.limit) || dhcp.limit < 1) {
    return 'Pool limit must be at least 1 lease.'
  }
  if (!/^(?:[1-9][0-9]*[smhdw]|infinite)$/.test(dhcp.leasetime.trim())) {
    return 'Lease time must be a number followed by s, m, h, d or w, or “infinite”.'
  }
  const m = /^(\d+)\.(\d+)\.(\d+)\.(\d+)\/(\d+)$/.exec(cidr.trim())
  if (!m) return null // the address field owns this diagnostic
  const octets = [1, 2, 3, 4].map((i) => Number(m[i]))
  const bits = Number(m[5])
  if (octets.some((o) => o > 255) || bits < 8 || bits > 32) return null
  if (bits > 30) return `DHCP needs usable host addresses; a /${bits} has none.`
  const addr = octets.reduce((acc, o) => acc * 256 + o, 0)
  const mask = (0xffffffff << (32 - bits)) >>> 0
  const network = (addr & mask) >>> 0
  const highest = 2 ** (32 - bits) - 2
  const end = dhcp.start + dhcp.limit - 1
  if (end > highest) {
    return `Pool offsets ${dhcp.start}–${end} do not fit this /${bits}; the highest usable offset is ${highest}.`
  }
  const gateway = addr - network
  if (gateway >= dhcp.start && gateway <= end) {
    return `The pool includes this network’s gateway at offset ${gateway}.`
  }
  return null
}

function networkCIDRProblem(cidr: string): string | null {
  const raw = cidr.trim()
  if (!raw) return 'A managed VLAN needs an IPv4 gateway address in CIDR form.'
  const m = /^(\d+)\.(\d+)\.(\d+)\.(\d+)\/(\d+)$/.exec(raw)
  if (!m) return 'The gateway must be an IPv4 address in CIDR form.'
  const octets = [1, 2, 3, 4].map((i) => Number(m[i]))
  const bits = Number(m[5])
  if (octets.some((o) => o > 255) || bits < 8 || bits > 32) {
    return 'The gateway must be IPv4 with a prefix from /8 through /32.'
  }
  if (bits > 30) return null
  const addr = octets.reduce((acc, o) => acc * 256 + o, 0) >>> 0
  const mask = (0xffffffff << (32 - bits)) >>> 0
  const network = (addr & mask) >>> 0
  const offset = addr - network
  const hosts = 2 ** (32 - bits)
  if (offset === 0) {
    return `${raw} is the subnet address, not a usable gateway. Choose a host address such as .1.`
  }
  if (offset === hosts - 1) {
    return `${raw} is the broadcast address, not a usable gateway. Choose a host address such as .1.`
  }
  return null
}

// The editor for a network that already exists.
//
// There was none: a network could be created and deleted and nothing else, so
// a typo in a VLAN or an address meant deleting the row and starting again —
// and the zone, once it defaulted to "lan", could not be corrected at all.
function NetworkEditor({
  n, isNew = false, zones, focusIPv6 = false, readOnly, onClose, onChanged,
}: {
  n: SiteNetwork
  isNew?: boolean
  zones: Site['zones']
  focusIPv6?: boolean
  readOnly: string
  onClose: () => void
  onChanged: () => void
}) {
  const [draft, setDraft] = useState({
    name: n.name, vlan: n.vlan, cidr: n.cidr ?? '', zone: n.zone,
    dhcp: { ...dhcpFor(n) }, ipv6: { ...ipv6For(n) }, enabled: n.enabled,
    // Off when the field is absent: an older response never turns access on.
    allow_router_access: n.allow_router_access === true,
  })
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  const [deleting, setDeleting] = useState(false)
  const ipv6Section = useRef<HTMLDivElement>(null)
  const managesDHCP = draft.vlan > 1
  const managesGatewayIPv6 = draft.vlan <= 1
  const addressWarning = draft.enabled && managesDHCP
    ? networkCIDRProblem(draft.cidr)
    : null
  const facts = subnetFacts(draft.cidr, managesDHCP
    ? draft.dhcp
    : { ...draft.dhcp, enabled: false })
  const dhcpWarning = draft.enabled && managesDHCP
    ? dhcpProblem(draft.cidr, draft.dhcp)
    : null
  const ipv6Warning = ipv6AssignmentProblem(draft.ipv6)
  const legacyDHCPWarning = n.dhcp?.legacy_default && dhcpWarning
    ? `This upgraded network still inherits the legacy DHCP pool. ${dhcpWarning} ` +
      'Choose one: customize Pool start and Pool limit, or turn DHCP server off, then Save. ' +
      'No device will be changed until you make that explicit choice.'
    : null
  const warning = zoneWarning(draft.zone, draft.name, draft.vlan)
  const policyWarning = zoneReassignmentWarning(
    n.zone, draft.zone, draft.vlan, zones,
  )
  const dirty =
    draft.name !== n.name || draft.vlan !== n.vlan ||
    (draft.cidr || '') !== (n.cidr ?? '') || draft.zone !== n.zone ||
    draft.enabled !== n.enabled ||
    draft.allow_router_access !== (n.allow_router_access === true) ||
    JSON.stringify(draft.dhcp) !== JSON.stringify(dhcpFor(n)) ||
    JSON.stringify(draft.ipv6) !== JSON.stringify(ipv6For(n))

  useEffect(() => {
    if (!focusIPv6) return
    ipv6Section.current?.scrollIntoView?.({ block: 'start' })
    ipv6Section.current?.focus()
  }, [focusIPv6])

  const save = async () => {
    setBusy(true)
    setErr('')
    try {
      await api.saveNetwork({
        id: n.id || undefined, name: draft.name.trim(), vlan: draft.vlan,
        cidr: draft.cidr.trim(), zone: draft.zone.trim(), dhcp: {
          enabled: draft.dhcp.enabled,
          start: draft.dhcp.start,
          limit: draft.dhcp.limit,
          leasetime: draft.dhcp.leasetime.trim(),
        }, ipv6: { ...draft.ipv6 }, enabled: draft.enabled,
        allow_router_access: draft.allow_router_access,
      })
      onChanged()
      onClose()
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy(false)
    }
  }

  const remove = async () => {
    setDeleting(true)
    setErr('')
    try {
      await api.deleteNetwork(n.id)
      onChanged()
      onClose()
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e))
    } finally {
      setDeleting(false)
    }
  }

  const footer = <>
    <Button
      kind="primary"
      disabled={
        !dirty || busy || !draft.name.trim() || !!addressWarning || !!dhcpWarning ||
        !!ipv6Warning || !!readOnly
      }
      onClick={save}
    >
      {busy ? 'Saving…' : 'Save'}
    </Button>
    <Button onClick={onClose}>Cancel</Button>
    {!isNew && (
      <Button aria-label={`Delete network ${n.name}`} disabled={deleting || busy || !!readOnly} onClick={remove}>
        {deleting ? 'Deleting…' : 'Delete'}
      </Button>
    )}
    {readOnly && <span className="settings-readonly-inline">{readOnly}</span>}
  </>

  return (
    <EditorPanel
      name={isNew ? 'New network' : n.name}
      meta={isNew ? undefined : 'Network'}
      rowAttr="network"
      rowID={n.id}
      onClose={onClose}
      footer={footer}
    >
      <div className="settings-form-stack">
        {err && <div role="alert"><Banner tone="critical">{err}</Banner></div>}
        <PanelSection title="Network">
          <div style={{ display: 'grid', gap: 8 }}>
            <Field
              label="Name"
              value={draft.name}
              onChange={(e) => setDraft({ ...draft, name: e.target.value })}
            />
            <Field
              label="VLAN"
              type="number"
              value={draft.vlan}
              onChange={(e) => setDraft({ ...draft, vlan: Number(e.target.value) })}
            />
            <Field
              label="Firewall zone"
              value={draft.zone}
              onChange={(e) => setDraft({ ...draft, zone: e.target.value })}
            />
            {warning && (
              <div style={{ fontSize: 12, color: 'var(--warning)' }}>{warning}</div>
            )}
            {policyWarning && (
              <div role="note" style={{ fontSize: 12, color: 'var(--warning)' }}>
                {policyWarning}
              </div>
            )}
            {draft.vlan > 1 && <>
              <Toggle
                label="Allow clients to reach this router"
                on={draft.allow_router_access}
                onChange={(v) => setDraft({ ...draft, allow_router_access: v })}
              />
              <p className="settings-note">This opens the router for every network in the same zone, including the web interface (LuCI), SSH and ubus.</p>
            </>}
            <Toggle
              label="Enabled"
              on={draft.enabled}
              onChange={(v) => setDraft({ ...draft, enabled: v })}
            />
          </div>
        </PanelSection>

        <PanelSection title="IPv4">
          <div style={{ display: 'grid', gap: 8 }}>
            <Field
              label="Address"
              placeholder="10.0.20.1/24"
              value={draft.cidr}
              onChange={(e) => setDraft({ ...draft, cidr: e.target.value })}
            />
            {draft.cidr.trim() !== '' && !facts && addressWarning && (
              <div role="alert" style={{ fontSize: 12, color: 'var(--warning)' }}>
                Saving is blocked because this is not an IPv4 network in CIDR
                form. Write it as address/prefix, for example
                "10.0.{draft.vlan}.1/24".
              </div>
            )}
            {draft.cidr.trim() === '' && addressWarning && (
              <div role="alert" style={{ fontSize: 12, color: 'var(--warning)' }}>
                {addressWarning} Saving is blocked until this is fixed.
              </div>
            )}
            {facts && (
              <div style={{ display: 'grid', gap: 3, fontSize: 12 }}>
                {facts.map((f) => (
                  <div key={f.label} style={{ display: 'flex', gap: 8 }}>
                    <span style={{ color: 'var(--text-secondary)', width: 110 }}>
                      {f.label}
                    </span>
                    <span>{f.value}</span>
                  </div>
                ))}
                <div style={{ color: 'var(--text-muted)', marginTop: 4 }}>
                  Derived from the address and the DHCP settings below.
                </div>
              </div>
            )}
            {facts && addressWarning && (
              <div role="alert" style={{ fontSize: 12, color: 'var(--warning)' }}>
                {addressWarning} Saving is blocked until this is fixed.
              </div>
            )}
          </div>
        </PanelSection>

        <div ref={ipv6Section} tabIndex={-1} aria-label="IPv6 settings">
          <PanelSection title="IPv6">
            <div style={{ display: 'grid', gap: 10 }}>
            <div style={{ color: 'var(--text-secondary)', fontSize: 12 }}>
              {managesGatewayIPv6
                ? 'This is the gateway management LAN. Prefix delegation and Disabled also update conventional upstream wan/wan6 IPv6 sections; custom and multi-WAN policy remains router-managed.'
                : 'This controls IPv6 on this LAN only and reuses the gateway’s existing upstream IPv6 connection.'}
              {' '}Saving updates desired state; nothing changes on a router
              until you Preview and Apply.
            </div>
            <fieldset className="ipv6-mode-picker">
              <legend>IPv6 mode</legend>
              {([
                {
                  value: 'preserve' as const,
                  label: 'Router managed',
                  description: 'Leave current IPv6 option values and supporting rules already owned by oonfeeWRT in place. It stops changing those values; it does not restore values from before an earlier Apply or clear a warning by itself.',
                },
                {
                  value: 'prefix_delegation' as const,
                  label: 'Prefix delegation',
                  description: managesGatewayIPv6
                    ? 'Enable IPv6 negotiation on conventional upstream sections and serve the delegated prefix on this LAN. Custom and multi-WAN policy is not changed.'
                    : 'Serve IPv6 on this LAN from the gateway’s existing upstream delegated prefix.',
                },
                {
                  value: 'disabled' as const,
                  label: 'Disabled',
                  description: managesGatewayIPv6
                    ? 'Disable IPv6 on conventional upstream sections plus router advertisements, DHCPv6 and NDP on this LAN. Custom and multi-WAN policy is not changed; IPv4 stays active.'
                    : 'Turn off router advertisements, DHCPv6 and NDP on this LAN without changing upstream WAN IPv6. IPv4 stays active.',
                },
              ]).map((choice) => (
                <label
                  key={choice.value}
                  className="ipv6-mode-choice"
                  data-selected={draft.ipv6.mode === choice.value ? 'true' : undefined}
                >
                  <input
                    type="radio"
                    name={`ipv6-mode-${n.id}`}
                    value={choice.value}
                    checked={draft.ipv6.mode === choice.value}
                    onChange={() => setDraft({
                      ...draft,
                      ipv6: {
                        mode: choice.value,
                        assignment_length: ipv6AssignmentProblem(draft.ipv6)
                          ? DEFAULT_IPV6.assignment_length
                          : draft.ipv6.assignment_length,
                      },
                    })}
                  />
                  <span>
                    <strong>{choice.label}</strong>
                    <span>{choice.description}</span>
                  </span>
                </label>
              ))}
            </fieldset>
            {draft.ipv6.mode === 'prefix_delegation' && (
              <div className="ipv6-assignment-field">
                <Field
                  label="LAN assignment length"
                  type="number"
                  min={48}
                  max={64}
                  value={draft.ipv6.assignment_length}
                  onChange={(event) => setDraft({
                    ...draft,
                    ipv6: {
                      ...draft.ipv6,
                      assignment_length: Number(event.target.value),
                    },
                  })}
                />
                <span>
                  OpenWrt commonly uses /60. This is the prefix assigned to
                  this network, not the prefix requested from your ISP.
                </span>
              </div>
            )}
            {ipv6Warning && (
              <div role="alert" style={{ color: 'var(--warning)', fontSize: 12 }}>
                {ipv6Warning} Saving is blocked until this is fixed.
              </div>
            )}
            {draft.ipv6.mode !== ipv6For(n).mode && (
              <div role="status" className="ipv6-impact-summary">
                {draft.ipv6.mode === 'disabled'
                  ? managesGatewayIPv6
                    ? 'Pending impact: upstream WAN IPv6 and IPv6 service on this LAN will stop after Apply. IPv4 is unchanged.'
                    : 'Pending impact: IPv6 service will stop on this LAN after Apply. Upstream WAN IPv6 and IPv4 are unchanged.'
                  : draft.ipv6.mode === 'prefix_delegation'
                    ? managesGatewayIPv6
                      ? 'Pending impact: the gateway will negotiate upstream IPv6 and this LAN will advertise and serve its delegated prefix after Apply.'
                      : 'Pending impact: this LAN will advertise and serve delegated IPv6 after Apply, provided the gateway already has a usable upstream IPv6 route and prefix.'
                    : 'Pending impact: current IPv6 option values and supporting rules already owned by oonfeeWRT stay in place. oonfeeWRT stops changing those values; it does not restore earlier values.'}
              </div>
            )}
            </div>
          </PanelSection>
        </div>

        {managesDHCP ? (
          <PanelSection title="DHCP">
            <div style={{ display: 'grid', gap: 8 }}>
              <Toggle
                label="DHCP server"
                on={draft.dhcp.enabled}
                onChange={(enabled) => setDraft({
                  ...draft, dhcp: { ...draft.dhcp, enabled },
                })}
              />
              <Field
                label="Pool start"
                type="number"
                value={draft.dhcp.start}
                disabled={!draft.dhcp.enabled}
                onChange={(e) => setDraft({
                  ...draft, dhcp: { ...draft.dhcp, start: Number(e.target.value) },
                })}
              />
              <Field
                label="Pool limit"
                type="number"
                value={draft.dhcp.limit}
                disabled={!draft.dhcp.enabled}
                onChange={(e) => setDraft({
                  ...draft, dhcp: { ...draft.dhcp, limit: Number(e.target.value) },
                })}
              />
              <Field
                label="Lease time"
                placeholder="12h"
                value={draft.dhcp.leasetime}
                disabled={!draft.dhcp.enabled}
                onChange={(e) => setDraft({
                  ...draft, dhcp: { ...draft.dhcp, leasetime: e.target.value },
                })}
              />
              {legacyDHCPWarning ? (
                <div role="alert" style={{ fontSize: 12, color: 'var(--warning)' }}>
                  {legacyDHCPWarning}
                </div>
              ) : dhcpWarning && (
                <div role="alert" style={{ fontSize: 12, color: 'var(--warning)' }}>
                  {dhcpWarning} Applying is blocked until this is fixed.
                </div>
              )}
            </div>
          </PanelSection>
        ) : (
          <PanelSection title="DHCP">
            <div role="note" style={{ fontSize: 12, color: 'var(--text-muted)', lineHeight: 1.5 }}>
              VLAN 0 and 1 are the router’s existing management LAN. The controller
              leaves their addressing and DHCP server untouched so adopting an AP
              cannot take over or interrupt its management network. Configure this
              DHCP server on the router itself.
            </div>
          </PanelSection>
        )}

      </div>
    </EditorPanel>
  )
}


// ---- small controls ----

function Choice({
  label,
  options,
  value,
  onChange,
  multi,
}: {
  label: string
  options: { v: string; l: string }[]
  value: string[]
  onChange: (v: string[]) => void
  multi?: boolean
}) {
  return (
    <div>
      <div style={{ fontSize: 12, color: 'var(--text-secondary)', marginBottom: 4 }}>
        {label}
      </div>
      <div
        role="group"
        aria-label={label}
        style={{ display: 'flex', gap: 6, flexWrap: 'wrap' }}
      >
        {options.map((o) => {
          const on = value.includes(o.v)
          return (
            <button
              key={o.v}
              type="button"
              aria-pressed={on}
              onClick={() =>
                onChange(
                  multi
                    ? on
                      ? value.filter((x) => x !== o.v)
                      : [...value, o.v]
                    : [o.v],
                )
              }
              style={{
                fontSize: 12,
                padding: '4px 10px',
                borderRadius: 4,
                cursor: 'pointer',
                border: '1px solid var(--border-strong)',
                background: on ? 'var(--accent-soft)' : 'transparent',
                color: 'var(--text-primary)',
              }}
            >
              {o.l}
            </button>
          )
        })}
      </div>
    </div>
  )
}

/**
 * The mesh editor.
 *
 * The passphrase starts empty on an edit and is only sent when typed — the
 * server treats an empty key on an update as "leave it alone". That matters
 * more here than for a WLAN: if an empty key meant "open", renaming a mesh
 * would silently drop its encryption, and an open mesh is joinable by anyone in
 * radio range with access to the network behind it.
 */
function MeshEditor({
  m,
  site,
  readOnly,
  onClose,
  onSaved,
}: {
  m: Partial<Mesh>
  site: Site
  readOnly: string
  onClose: () => void
  onSaved: () => void | Promise<void>
}) {
  const [draft, setDraft] = useState<Partial<Mesh>>({ ...m, key: '', clear_key: false })
  const [saving, setSaving] = useState(false)
  const [err, setErr] = useState('')
  const [deleting, setDeleting] = useState(false)
  const [deleteError, setDeleteError] = useState('')
  const set = (patch: Partial<Mesh>) => setDraft((d) => ({ ...d, ...patch }))

  // An existing mesh keeps its stored key unless one is typed. A NEW one with
  // no key really is open, and says so rather than letting it pass unremarked.
  const willBeOpen = !!draft.clear_key || (m.id ? !m.has_key && !draft.key : !draft.key)

  async function save() {
    if (!(draft.mesh_id ?? '').trim()) return
    setSaving(true)
    try {
      await api.saveMesh(draft)
      onSaved()
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e))
    } finally {
      setSaving(false)
    }
  }

  async function remove() {
    setDeleting(true)
    setDeleteError('')
    try {
      await api.deleteMesh(m.id!)
      await onSaved()
    } catch (e) {
      setDeleteError(e instanceof Error ? e.message : String(e))
    } finally {
      setDeleting(false)
    }
  }

  const footer = <>
    <Button kind="primary" onClick={save} disabled={saving || !(draft.mesh_id ?? '').trim() || !!readOnly}>
      {saving ? 'Saving…' : 'Save'}
    </Button>
    <Button onClick={onClose}>Cancel</Button>
    {m.id && <DeleteConfirm name={m.mesh_id ?? ''} deleting={deleting} error={deleteError} disabled={!!readOnly} onDelete={remove} />}
    {readOnly && <span className="settings-readonly-inline">{readOnly}</span>}
  </>

  return (
    <EditorPanel
      name={m.id ? (m.mesh_id ?? '') : 'New mesh backhaul'}
      meta={m.id ? 'Mesh backhaul' : undefined}
      rowAttr="mesh"
      rowID={m.id}
      onClose={onClose}
      footer={footer}
    >
      <div className="settings-form">
        {err && <div role="alert"><Banner tone="critical">{err}</Banner></div>}

        <Field
          label="Mesh ID"
          value={draft.mesh_id ?? ''}
          placeholder="e.g. backhaul"
          onChange={(e) => set({ mesh_id: e.target.value })}
        />
        <div style={{ fontSize: 12, color: 'var(--text-muted)', marginTop: -8 }}>
          Not an SSID — it is not broadcast for clients. Nodes match on it to
          peer, so every device in the mesh must use the same one.
        </div>

        <Choice
          label="Band"
          options={[
            { v: '2g', l: '2.4 GHz' },
            { v: '5g', l: '5 GHz' },
            { v: '6g', l: '6 GHz' },
          ]}
          value={[draft.band ?? '5g']}
          onChange={([b]) => set({ band: b as Mesh['band'] })}
        />
        <div style={{ fontSize: 12, color: 'var(--text-muted)', marginTop: -8 }}>
          One band, not several. Nodes peer only with nodes on the same band, so
          the same mesh on two bands would be two separate backhauls that cannot
          see each other.
        </div>

        <Field
          label={m.id ? 'Passphrase (leave blank to keep the current one)' : 'Passphrase'}
          type="password"
          value={draft.key ?? ''}
          disabled={!!draft.clear_key}
          placeholder={m.has_key ? '••••••••' : 'blank leaves the mesh open'}
          onChange={(e) => set({ key: e.target.value, clear_key: false })}
        />
        {m.id && m.has_key && (
          <Toggle
            label="Remove the passphrase and make this mesh open"
            on={!!draft.clear_key}
            onChange={(v) => set({ clear_key: v, key: v ? '' : draft.key })}
          />
        )}
        {willBeOpen && (
          <Banner tone="warning">
            With no passphrase this mesh is open: any device in radio range can
            peer with it and reach the network behind it. Encrypted meshes use
            WPA3-SAE.
          </Banner>
        )}

        <Choice
          label="Network"
          options={site.networks.map((n) => ({ v: String(n.id), l: n.name }))}
          value={[String(draft.network_id ?? '')]}
          onChange={([v]) => set({ network_id: Number(v) })}
        />
        <Choice
          label="AP group"
          options={site.groups.map((g) => ({ v: String(g.id), l: g.name }))}
          value={[String(draft.group_id ?? '')]}
          onChange={([v]) => set({ group_id: Number(v) })}
        />
        <Toggle
          label="Enabled"
          on={draft.enabled ?? true}
          onChange={(v) => set({ enabled: v })}
        />

        <div style={{ fontSize: 12, color: 'var(--text-muted)' }}>
          Devices carrying this mesh keep serving clients and their wired ports.
          A mesh point is an extra interface, not a different kind of device.
        </div>

        <div style={{ fontSize: 12, color: 'var(--text-muted)' }}>
          Saving changes nothing on any device. Preview and apply is what writes.
        </div>
      </div>
    </EditorPanel>
  )
}

/**
 * Neighbour reports — the one thing a controller can do that hand configuration
 * cannot.
 *
 * An AP knows its own BSS and nothing about the AP down the hall; the two never
 * talk. So 802.11k, which lets a client ask "what else is around?" and scan
 * three channels instead of all of them, is switched on across the fleet and
 * answered with an empty list unless something tells each AP about the others.
 * That something has to know the whole fleet, which is this.
 *
 * The card runs on demand and reports what it did. It is not a settings form:
 * there is nothing to configure, because every input is either the site model
 * (which WLANs asked for 802.11k) or the devices themselves (where their radios
 * currently are).
 */
function Neighbours({ site, readOnly = '' }: { site: Site; readOnly?: string }) {
  const [res, setRes] = useState<NeighbourResult | null>(null)
  // What the AUTOMATIC cycle last did. The card used to show nothing until
  // somebody pressed the button, on a feature whose own description says it
  // runs every fifteen minutes — so the only way to learn whether 802.11k was
  // working was to trigger it, which is not an observation.
  const [last, setLast] = useState<{
    ran: boolean
    at?: number
    error?: string
    devices_failed?: number
    // The full result, so the card can SHOW why a device failed instead of
    // guessing. api.lastNeighbours already returns it; the state type used to
    // discard it, and the summary then asserted a cause it had no evidence for.
    result?: NeighbourResult
  } | null>(null)
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')

  // What the card can say before it has run. Derived from the site model rather
  // than from a device, so it costs nothing and is honest about being a
  // statement of intent: the WLANs that ASKED for 802.11k, which is not the
  // same as the APs that can carry it.
  const asked = site.wlans.filter((w) => w.enabled && w.roaming.kv).map((w) => w.ssid)

  useEffect(() => {
    // Read-only: reports the last cycle, never triggers one. A card that had to
    // run the thing to tell you about it would make observing it change it.
    api
      .lastNeighbours()
      .then(setLast)
      .catch(() => {})
  }, [])

  async function run() {
    setBusy(true)
    try {
      setRes(await api.distributeNeighbours())
      setErr('')
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy(false)
    }
  }

  return (
    <Group
      title="Neighbour reports (802.11k)"
      anchor="neighbours"
      description={<>
        Refreshes automatically every 15 minutes and after Apply.{' '}
        <Why label="Why? About neighbour reports" title="802.11k neighbour reports">
          Each access point is told the BSSIDs and channels of the others carrying the same SSID, so a roaming client scans those channels instead of all of them. No AP can learn this by itself. An AP that restarts comes back with an empty list, so it is re-checked rather than assumed.
        </Why>
      </>}
      actions={
        <Button onClick={run} disabled={busy || asked.length === 0 || !!readOnly}>
          {busy ? 'Distributing…' : 'Distribute now'}
        </Button>
      }
    >
      {err && <div role="alert"><Banner tone="critical">{err}</Banner></div>}

      {asked.length === 0 ? (
        <div style={{ fontSize: 12, color: 'var(--text-secondary)' }}>
          No wireless network has neighbour reports switched on, so there is
          nothing to distribute. Turn on <strong>802.11k/v</strong> for a network
          above to use this.
        </div>
      ) : (
        <Row label="Networks">{asked.join(', ')}</Row>
      )}

      {/* The state on arrival, before anyone presses anything. */}
      {!res && last && asked.length > 0 && (
        <div style={{ fontSize: 12, color: 'var(--text-muted)', marginTop: 8 }}>
          {!last.ran
            ? 'No cycle has run since the controller started. The first lands within 15 minutes.'
            : last.error
              ? `Last automatic run failed: ${last.error}`
              : last.devices_failed
                ? // Cause-neutral. The reasons are printed below, verbatim.
                  // This line used to say "could not be reached", which sent an
                  // operator to check cabling for a device that was powered,
                  // on the network, answering, and refusing one ubus call —
                  // where the actual remedy is to re-adopt so its ACL is
                  // rewritten.
                  <><Age seconds={last.at} prefix="Last automatic run " />, but {last.devices_failed} device{last.devices_failed === 1 ? '' : 's'} reported an error.</>
                : <><Age seconds={last.at} prefix="Last automatic run " />, with no errors.</>}
        </div>
      )}

      {/* The reasons, verbatim, from the same row component the on-demand path
          uses. A count with a guessed cause sends people to the wrong place:
          an ACL narrowed by a sysupgrade and a device that is genuinely off
          the network produce the same number and need opposite responses. */}
      {!res && last?.ran && (last.devices_failed ?? 0) > 0 && last.result && (
        <div style={{ marginTop: 6, display: 'grid', gap: 6 }}>
          {last.result.devices
            .filter((d) => d.error)
            .map((d) => (
              <NeighbourDeviceRow key={d.device_id} d={d} />
            ))}
        </div>
      )}

      {res && (
        <div style={{ marginTop: 10, display: 'grid', gap: 8 }}>
          <div style={{ fontSize: 12 }}>
            {res.updated > 0
              ? `Updated ${res.updated} access point radio${res.updated === 1 ? '' : 's'}`
              : 'Every access point was already up to date'}
            {res.unchanged > 0 && (
              <span style={{ color: 'var(--text-muted)' }}>
                {' '}
                · {res.unchanged} already correct
              </span>
            )}
          </div>
          {res.note && (
            <div style={{ fontSize: 12, color: 'var(--text-secondary)' }}>{res.note}</div>
          )}
          {res.devices.map((d) => (
            <NeighbourDeviceRow key={d.device_id} d={d} />
          ))}
        </div>
      )}
    </Group>
  )
}

function NeighbourDeviceRow({ d }: { d: NeighbourDevice }) {
  return (
    <div
      style={{
        border: '1px solid var(--border)',
        borderRadius: 6,
        padding: '6px 8px',
        fontSize: 12,
      }}
    >
      <div style={{ fontWeight: 600 }}>{d.name}</div>
      {/* A failure and a standing limitation are rendered differently on
          purpose. "Could not reach this device" is something to go and fix now;
          "this device was adopted before the controller could ask" is a fact
          about the device that will not change until it is re-adopted. Colouring
          both red teaches people to ignore red. */}
      {d.error && (
        <div style={{ color: 'var(--critical)', marginTop: 2 }}>{d.error}</div>
      )}
      {d.skipped && (
        <div style={{ color: 'var(--text-muted)', marginTop: 2 }}>{d.skipped}</div>
      )}
      {d.bsses?.map((b) => (
        <div
          key={b.iface}
          style={{
            display: 'flex',
            flexWrap: 'wrap',
            gap: 8,
            marginTop: 3,
            color: b.failed ? 'var(--critical)' : 'var(--text-secondary)',
          }}
        >
          <code style={{ minWidth: 78 }}>{b.iface}</code>
          <span style={{ minWidth: 120 }}>{b.ssid}</span>
          <span>
            {b.failed
              ? b.failed
              : `knows ${b.neighbours} neighbour${b.neighbours === 1 ? '' : 's'}`}
          </span>
          {b.changed && !b.failed && (
            <span style={{ color: 'var(--text-muted)' }}>updated</span>
          )}
        </div>
      ))}
    </div>
  )
}

const roamingLetters = [
  { key: 'r', name: '802.11r' },
  { key: 'k', name: '802.11k' },
  { key: 'v', name: '802.11v' },
] as const

/** One letter's word. An "on" or "off" that not every radio showed carries its count, the rest being unknown:
 *  "on 1/4" in a table cell, "on at 1 of 4 radios" where there is room and in what a screen reader hears. */
function roamingWord(f: RoamingFlag, n?: number, of?: number, compact = false) {
  if (n == null || of == null || of <= 1 || n >= of || (f !== 'on' && f !== 'off')) return f
  return compact ? `${f} ${n}/${of}` : `${f} at ${n} of ${of} radios`
}

/** r, k and v in one cell. "unknown" is muted and "mixed" carries the warning
 *  colour; the words always print, so colour is never the only cue. A screen
 *  reader hears the full names from hidden text, since a label on a plain span
 *  is not announced; the grid's clipping check and tooltip skip that text. */
function RoamingFlagsCell({ flags, tally, compact }: { flags: RoamingFlags; tally?: RoamingTally; compact?: boolean }) {
  return (
    <span className="roam-flags">
      <span className="roam-sr dg-sr-only">
        {roamingLetters.map((l) => `${l.name} ${roamingWord(flags[l.key], tally?.[l.key], tally?.of)}`).join(', ')}
      </span>
      {roamingLetters.map((l) => (
        <span key={l.key} className="roam-flag" data-flag={flags[l.key]} aria-hidden>
          <span className="roam-flag-letter">{l.key}</span> {roamingWord(flags[l.key], tally?.[l.key], tally?.of, compact)}
        </span>
      ))}
    </span>
  )
}

/** A list row (below 720 px, or a Settings column too narrow for the table) has no headers, so the three evidence
 *  groups are one labelled block, labels aligned, each group wrapping only between whole r/k/v pairs. */
const roamingListFact: ListCell<RoamingSSID> = {
  header: 'Desired, read back and runtime',
  wide: true,
  render: (s) => (
    <span className="roam-list">
      <span className="roam-list-label">Desired</span><RoamingFlagsCell flags={s.desired} tally={s.desired_tally} />
      <span className="roam-list-label">Read back</span><RoamingFlagsCell flags={s.read_back} tally={s.read_back_tally} />
      <span className="roam-list-label">Runtime</span><RoamingFlagsCell flags={s.runtime} tally={s.runtime_tally} />
    </span>
  ),
}

/** What a roaming row prints, in table and list alike, for the grid's height cache: a refresh that changes none of
 *  it (a newer runtime time in the panel detail, say) keeps the row's measured height. */
const roamingRowDrawn = (s: RoamingSSID) => JSON.stringify([
  s.ssid, s.desired, s.desired_tally, s.read_back, s.read_back_tally, s.runtime, s.runtime_tally, s.drift, s.drift_count,
  s.aps.length, s.aps.filter((a) => a.drift === 'unknown').length, s.not_compared?.length ?? 0,
])

function RoamingDriftCell({ s, compact }: { s: RoamingSSID; compact?: boolean }) {
  const of = s.aps.length
  const unverified = s.aps.filter((a) => a.drift === 'unknown').length
  const skipped = s.not_compared?.length ?? 0
  if (s.drift === 'yes') {
    const base = of <= 1 ? 'Drift' : compact ? `Drift ${s.drift_count} of ${of}` : `Drift on ${s.drift_count} of ${of} radios`
    // Known drift must not hide radios or access points that could not be compared.
    const gaps = [
      unverified > 0 ? `${unverified} not compared` : '',
      skipped > 0 ? `${skipped} access point${skipped === 1 ? '' : 's'} left out` : '',
    ].filter(Boolean)
    const word = !compact && gaps.length > 0 ? `${base} · ${gaps.join(' · ')}` : base
    return <Status value="drift" tone="warning" word={word} />
  }
  if (s.drift === 'no') return <Status value="match" tone="neutral" word="Matches" />
  // Some radios compared and matched, others could not be: say so rather than "not compared" for the whole SSID.
  const partly = s.aps.some((a) => a.drift === 'no')
  return <Status value="unknown" word={partly ? (compact ? 'Incomplete' : 'Comparison incomplete') : 'Not compared'} />
}

/**
 * 802.11r/k/v per SSID: what the site settings ask for, what each access
 * point's configuration holds, and what the running access point showed.
 *
 * Three columns and never one, for the same reason the backhaul card is apart
 * from the mesh editor: a read-back is configuration, not what a radio is
 * advertising, and a runtime "unknown" is not "off". Drift compares the first
 * two only. The screen switches on the controller's words and never decides
 * for itself what a counter means.
 */
function RoamingStatus({ site, open, onOpen }: { site: Site; open: number | null; onOpen: (id: number | null) => void }) {
  const mode = usePanelMode()
  const [res, setRes] = useState<RoamingStatusResult | null>(null)
  const [loadedAt, setLoadedAt] = useState<number>()
  const [err, setErr] = useState('')
  const live = useRef(true)

  const load = useCallback(async () => {
    try {
      const r = await api.roamingStatus()
      if (!live.current) return
      setRes(r)
      setLoadedAt(Math.floor(Date.now() / 1000))
      setErr('')
    } catch (e) {
      // The last good result stays on screen, with its time, beside the failure.
      if (live.current) setErr(e instanceof Error ? e.message : String(e))
    }
  }, [])

  useEffect(() => {
    live.current = true
    void load()
    // Reads no device, so refreshing costs nobody's request budget.
    const t = setInterval(() => void load(), 30_000)
    return () => {
      live.current = false
      clearInterval(t)
    }
  }, [site, load])

  const columns: Column<RoamingSSID>[] = [
    {
      key: 'ssid', header: 'SSID', width: 100, minWidth: 100, required: true,
      render: (s) => <span data-roam-ssid={s.wlan_id}><strong>{s.ssid}</strong></span>,
      sortBy: (s) => s.ssid,
    },
    { key: 'desired', header: 'Desired', width: 124, render: (s) => <RoamingFlagsCell flags={s.desired} tally={s.desired_tally} compact /> },
    { key: 'read_back', header: 'Read back', width: 160, render: (s) => <RoamingFlagsCell flags={s.read_back} tally={s.read_back_tally} compact /> },
    {
      // Wide enough for "r unknown k on 1/4 v unknown" on one line. The five columns total 716 px, inside the 719 px
      // Settings group body (the subject column takes any spare width); narrower, including beside a docked panel,
      // the grid draws list rows, which keep all three evidence groups.
      key: 'runtime', header: 'Runtime', width: 220,
      render: (s) => <RoamingFlagsCell flags={s.runtime} tally={s.runtime_tally} compact />,
    },
    {
      key: 'drift', header: 'Drift', width: 112, render: (s) => <RoamingDriftCell s={s} compact />,
      sortBy: (s) => (s.drift === 'yes' ? 0 : s.drift === 'unknown' ? 1 : 2),
    },
  ]

  const selected = res?.ssids.find((s) => s.wlan_id === open) ?? null
  // A link to an SSID the report no longer lists (deleted, or no access point carries it) opens nothing: it is
  // dropped and a note beside the list says why. If the keyboard focus went with it, in the open panel or on the
  // SSID's own row (docked, the panel follows the row cursor while the focus stays in the table), the note takes the
  // focus. That is read while rendering the commit that removes them, before the panel's own cleanup hands the focus
  // back to a row (which may be another SSID's).
  // Counts the SSIDs dropped since one was last opened: 0 hides the note, and each new drop focuses it again.
  const [goneNote, setGoneNote] = useState(0)
  const goneRef = useRef<HTMLParagraphElement>(null)
  const panelShown = useRef(false)
  const focusGone = useRef(false)
  const vanished = res != null && open != null && selected == null
  if (vanished && !focusGone.current) {
    const active = document.activeElement
    focusGone.current = (panelShown.current && !!active?.closest('.property-panel')) ||
      !!active?.closest('tr')?.querySelector(`[data-roam-ssid="${open}"]`)
  }
  useEffect(() => {
    if (vanished) {
      setGoneNote((n) => n + 1)
      onOpen(null)
    } else if (open != null) {
      setGoneNote(0)
    }
    panelShown.current = selected != null
  }, [vanished, open, onOpen, selected])
  useEffect(() => {
    if (goneNote > 0 && focusGone.current) {
      focusGone.current = false
      goneRef.current?.focus()
    }
  }, [goneNote])

  return (
    <Group
      title="Roaming status"
      anchor="roaming-status"
      description="Desired is what the site settings ask for. Read back is the last configuration read from the access point. Runtime is what the running access point was observed doing; unknown means there was not enough evidence, not that it is off. Drift compares desired with read back."
    >
      {goneNote > 0 && (
        <p ref={goneRef} className="settings-note" role="status" tabIndex={-1}>
          This SSID is no longer in the roaming report: the site has no such SSID now, or no access point carries it.
        </p>
      )}
      {res && res.ssids.length === 0 && !err ? (
        <p className="settings-note">{res.note}</p>
      ) : (
        <DataGrid
          tableLabel="Roaming status"
          noun="SSIDs"
          rows={res?.ssids ?? []}
          rowKey={(s) => String(s.wlan_id)}
          columns={columns}
          note="Counts are of the radios listed for each SSID: one SSID on both bands of two access points is four. An access point that could not be compared is named in the SSID's panel and not counted."
          list={{ state: 'drift', facts: [roamingListFact] }}
          listWhenCramped
          rowsWrap={roamingRowDrawn}
          status={{ loading: !res && !err, error: err || undefined, onRetry: () => void load(), loadedAt, staleAfter: 60 }}
          empty={res?.note}
          onRowClick={(s) => onOpen(s.wlan_id)}
          panel={{
            key: open != null ? String(open) : null,
            docked: mode === 'docked',
            onFollow: (s) => onOpen(s.wlan_id),
            onClose: () => onOpen(null),
            onOrder: () => {},
          }}
        />
      )}
      {res && res.skipped.length > 0 && (
        <ul className="settings-note roam-skipped">
          {res.skipped.map((s) => <li key={s.device_id}>{s.device_name} is not included: {s.reason}</li>)}
        </ul>
      )}
      {selected && <RoamingPanel s={selected} onClose={() => onOpen(null)} />}
    </Group>
  )
}

function RoamingPanel({ s, onClose }: { s: RoamingSSID; onClose: () => void }) {
  return (
    <EditorPanel
      name={s.ssid}
      meta={<RoamingDriftCell s={s} />}
      rowAttr="roam-ssid"
      rowID={s.wlan_id}
      onClose={onClose}
    >
      {(s.desired_note || (s.not_compared?.length ?? 0) > 0) && (
        <PanelSection>
          {s.desired_note && <p className="settings-note">{s.desired_note}</p>}
          {s.not_compared && s.not_compared.length > 0 && (
            <ul className="settings-note roam-skipped">
              {s.not_compared.map((n) => <li key={n.device_id}>Not compared on {n.device_name}: {n.reason}.</li>)}
            </ul>
          )}
        </PanelSection>
      )}
      {s.aps.map((a) => (
        <PanelSection
          key={`${a.device_id}:${a.section}`}
          className="roam-panel-section"
          title={`${a.device_name} · ${a.band ? bandLabel(a.band) : a.radio}${!a.pending_removal ? '' : a.drift === 'yes' ? ' · pending removal' : ' · removal not confirmed'}`}
        >
          <PropList>
            <PropRow label="Desired">
              {a.pending_removal ? 'Not wanted on this radio' : <RoamingFlagsCell flags={a.desired} />}
            </PropRow>
            <PropRow label="Read back">
              <RoamingFlagsCell flags={a.read_back} />
              {a.read_back_at != null && <div className="settings-muted"><Age seconds={a.read_back_at} prefix="Read " /></div>}
              {a.read_back_note && <div className="settings-muted">{a.read_back_note}</div>}
            </PropRow>
            <PropRow label="Drift">
              {a.drift === 'yes' ? <Status value="drift" tone="warning" word="Drift" />
                : a.drift === 'no' ? <Status value="match" tone="neutral" word="Matches" />
                  : <Status value="unknown" word="Not compared" />}
              {a.drift_reason && <div className="settings-muted">{a.drift_reason}</div>}
            </PropRow>
            <PropRow label="Runtime">
              <RoamingFlagsCell flags={a.runtime} />
              <div className="settings-muted">{a.runtime_note}</div>
            </PropRow>
            {a.neighbour_reports_counted != null && (
              <PropRow label="Neighbour reports">
                <div>{a.neighbour_reports_counted.toLocaleString()} counted since the counter started</div>
                <div className="settings-muted">
                  {a.neighbour_report_rose_from != null && a.neighbour_report_rose_at != null
                    ? `Last rise seen between ${timeOfDay(a.neighbour_report_rose_from)} and ${timeOfDay(a.neighbour_report_rose_at)}.`
                    : 'No rise seen between two polls.'}
                </div>
              </PropRow>
            )}
            {a.transition && (
              <PropRow label="Transition frames">
                {a.transition.requests_sent.toLocaleString()} requests sent, {a.transition.responses_received.toLocaleString()} responses
                and {a.transition.queries_received.toLocaleString()} queries received
                <div className="settings-muted">Counted whether or not v is on, so they are not a reading of v.</div>
              </PropRow>
            )}
            <PropRow label="Section">{a.section}</PropRow>
            {a.iface && <PropRow label="Interface">{a.iface}</PropRow>}
          </PropList>
        </PanelSection>
      ))}
    </EditorPanel>
  )
}

function bandLabel(band: string) {
  return band === '2g' ? '2.4 GHz' : band === '5g' ? '5 GHz' : band === '6g' ? '6 GHz' : band
}

/** The state word and tone. Not running is a fact about the owner's router, not a fault: usteer is optional. */
const STEERING_WORD: Record<SteeringState, { word: string; tone: 'neutral' | 'warning' | 'critical' | 'paused' | 'unknown' }> = {
  running: { word: 'Running', tone: 'neutral' },
  partial: { word: 'Partly read', tone: 'warning' },
  not_running: { word: 'Not running', tone: 'unknown' },
  unreadable: { word: 'Not readable', tone: 'warning' },
  waiting: { word: 'Not read yet', tone: 'unknown' },
  access_needed: { word: 'Access needed', tone: 'unknown' },
  monitor_only: { word: 'Monitor-only', tone: 'paused' },
  paused: { word: 'Paused', tone: 'paused' },
  unknown: { word: 'Unknown', tone: 'critical' },
}

function SteeringStateCell({ d }: { d: SteeringDevice }) {
  const w = STEERING_WORD[d.state] ?? { word: d.state, tone: 'unknown' as const }
  return <Status value={d.state} word={w.word} tone={w.tone} />
}

const sumOf = (nodes: SteeringNode[] | null, pick: (n: SteeringNode) => number | null) =>
  nodes == null ? null : nodes.reduce((t, n) => t + (pick(n) ?? 0), 0)
/** Peer routers: usteer names a peer's access points "<router>#hostapd.<iface>", so one router can be several nodes. */
const peerKey = (n: SteeringNode) => n.peer || n.name
const peersOf = (d: SteeringDevice) => (d.remote == null ? null : new Set(d.remote.map(peerKey)).size)

function NotRead({ why }: { why?: string }) {
  return why ? <span className="settings-muted"><Unknown label="Not read" why={why} /></span>
    : <span className="settings-muted">Not read</span>
}

/** Why a value is missing: the failed read's own note, else what the row's state says. */
function missingWhy(d: SteeringDevice, note?: string): string | undefined {
  if (note) return note
  switch (d.state) {
    case 'access_needed': return 'The controller\'s access does not include the usteer read yet.'
    case 'not_running': return 'usteer is not running on this router.'
    case 'monitor_only': return 'Monitor-only devices are not read.'
    case 'waiting': return 'usteer has not been checked yet.'
    case 'paused': return 'Polling of this router is paused.'
    case 'unknown': return d.reason
    default: return undefined
  }
}

function SteeringReadCell({ d }: { d: SteeringDevice }) {
  if (d.read_at == null) return <NotRead why={missingWhy(d)} />
  return (
    <span>
      <Age seconds={d.read_at} />
      {d.stale && <span className="settings-muted"> · stale</span>}
      {d.paused && <span className="settings-muted"> · paused</span>}
    </span>
  )
}

/**
 * The list row's one line: short facts that fit 320 px. Freshness leads, so a line too long for its row loses the
 * least important tail (why a half was not read), never "Stale" or "Paused". The full reason is in the panel.
 */
export function steeringFacts(d: SteeringDevice): string {
  if (d.state === 'monitor_only') return 'Excluded from usteer reads'
  const facts: string[] = []
  if (d.stale) facts.push('Stale')
  if (d.paused) facts.push('Paused')
  const clients = sumOf(d.local, (n) => n.clients)
  if (clients != null) facts.push(`${clients} ${clients === 1 ? 'client' : 'clients'}`)
  else if (d.local_note) facts.push('Own APs not read')
  const peers = peersOf(d)
  if (peers != null) facts.push(`${peers} peer ${peers === 1 ? 'router' : 'routers'}`)
  else if (d.remote_note) facts.push('Peers not read')
  const note = d.local_note || d.remote_note
  if (note && (d.local == null || d.remote == null)) facts.push(note)
  if (facts.length === 0) {
    if (d.state === 'not_running') return 'No usteer service on this router'
    if (d.state === 'access_needed') return 'Controller access lacks the usteer read'
    if (d.state === 'waiting') return 'Not checked yet'
    if (d.state === 'paused') return 'Polling paused'
    return 'Open for details'
  }
  return facts.join(' · ')
}

const steeringReasonFact: ListCell<SteeringDevice> = {
  header: 'What the controller knows',
  wide: true,
  render: (d) => <span className="settings-muted">{steeringFacts(d)} <span aria-hidden="true">›</span></span>,
}

/**
 * What usteer, where the owner installed it, says it is doing (Phase 35,
 * read-only under D36). The controller never installs, configures, starts or
 * writes to usteer, and this screen offers nothing that would: it shows the
 * controller's state word and reason, and usteer's own numbers unconverted.
 * Like the cards above it, it switches on `state` and decides nothing itself.
 */
function SteeringStatus({ open, onOpen }: { open: number | null; onOpen: (id: number | null) => void }) {
  const mode = usePanelMode()
  const [res, setRes] = useState<SteeringStatusResult | null>(null)
  const [loadedAt, setLoadedAt] = useState<number>()
  const [err, setErr] = useState('')
  const live = useRef(true)

  const load = useCallback(async () => {
    try {
      const r = await api.steeringStatus()
      if (!live.current) return
      setRes(r)
      setLoadedAt(Math.floor(Date.now() / 1000))
      setErr('')
    } catch (e) {
      if (live.current) setErr(e instanceof Error ? e.message : String(e))
    }
  }, [])

  useEffect(() => {
    live.current = true
    void load()
    // Reads no device: the controller answers from the last poll.
    const t = setInterval(() => void load(), 30_000)
    return () => {
      live.current = false
      clearInterval(t)
    }
  }, [load])

  const selected = res?.devices.find((d) => d.device_id === open) ?? null
  // A link to an access point no longer listed (removed, or no longer wireless) opens nothing.
  useEffect(() => {
    if (res != null && open != null && selected == null) onOpen(null)
  }, [res, open, selected, onOpen])

  const columns: Column<SteeringDevice>[] = [
    {
      key: 'ap', header: 'Access point', required: true,
      render: (d) => <span data-steer-ap={d.device_id}><strong>{d.device_name}</strong></span>,
      sortBy: (d) => d.device_name,
    },
    // 140 px: "Access needed", the longest word, with its dot on one line. The six default columns fit the 743 px
    // the Wireless section gives at 1080 and 1440 px.
    { key: 'state', header: 'usteer', kind: 'state', width: 140, minWidth: 140, render: (d) => <SteeringStateCell d={d} />, sortBy: (d) => d.state },
    {
      key: 'clients', header: 'Clients', kind: 'number', width: 80,
      render: (d) => sumOf(d.local, (n) => n.clients) ?? <NotRead why={missingWhy(d, d.local_note)} />,
      sortBy: (d) => sumOf(d.local, (n) => n.clients) ?? 0, sortLast: (d) => d.local == null,
    },
    {
      key: 'peers', header: 'Peer routers', kind: 'number', width: 112, priority: 2,
      render: (d) => peersOf(d) ?? <NotRead why={missingWhy(d, d.remote_note)} />,
      sortBy: (d) => peersOf(d) ?? 0, sortLast: (d) => d.remote == null,
    },
    {
      key: 'roams', header: 'Roams in/out', kind: 'number', width: 112,
      render: (d) => d.remote == null ? <NotRead why={missingWhy(d, d.remote_note)} />
        : `${sumOf(d.remote, (n) => n.roams_in)} / ${sumOf(d.remote, (n) => n.roams_out)}`,
      sortBy: (d) => (sumOf(d.remote, (n) => n.roams_in) ?? 0) + (sumOf(d.remote, (n) => n.roams_out) ?? 0),
      sortLast: (d) => d.remote == null,
    },
    { key: 'read', header: 'Checked', kind: 'age', width: 96, render: (d) => <SteeringReadCell d={d} />, sortBy: (d) => d.read_at ?? 0, sortLast: (d) => d.read_at == null },
  ]
  const minutes = res ? Math.round(res.interval_s / 60) : null

  return (
    <Group
      title="Steering (usteer)"
      anchor="steering-status"
      description={`What usteer reports on each access point where you installed it yourself. The controller only reads usteer: it does not install, configure or start it, and does not steer clients.${minutes ? ` usteer is read about every ${minutes} minutes.` : ''}`}
    >
      {res && res.devices.length === 0 && !err ? (
        <p className="settings-note">{res.note}</p>
      ) : (
        <DataGrid
          tableLabel="usteer status"
          noun="access points"
          rows={res?.devices ?? []}
          rowKey={(d) => String(d.device_id)}
          columns={columns}
          note={mode === 'sheet' ? undefined : 'Roams in/out: roams usteer saw from a peer router to this one, and from this one to a peer. usteer keeps the counts per peer and drops them when it forgets a peer, so they cover the peers it knows now.'}
          list={{ state: 'state', facts: [steeringReasonFact] }}
          rowsWrap={(d) => d.state + d.reason}
          status={{ loading: !res && !err, error: err || undefined, onRetry: () => void load(), loadedAt, staleAfter: 60 }}
          empty={res?.note}
          onRowClick={(d) => onOpen(d.device_id)}
          panel={{
            key: open != null ? String(open) : null,
            docked: mode === 'docked',
            onFollow: (d) => onOpen(d.device_id),
            onClose: () => onOpen(null),
            onOrder: () => {},
          }}
        />
      )}
      {selected && <SteeringPanel d={selected} onClose={() => onOpen(null)} />}
    </Group>
  )
}

function steeringNodeTitle(n: SteeringNode, peer: boolean) {
  const band = n.band ? bandLabel(n.band) : `${n.freq_mhz} MHz`
  return [peer ? (n.iface || n.name) : (n.iface || n.name), n.ssid || 'No SSID', band].join(' · ')
}

function groupByPeer(nodes: SteeringNode[]): [string, SteeringNode[]][] {
  const out = new Map<string, SteeringNode[]>()
  for (const n of nodes) out.set(peerKey(n), [...(out.get(peerKey(n)) ?? []), n])
  return [...out]
}

function SteeringPanel({ d, onClose }: { d: SteeringDevice; onClose: () => void }) {
  const peers = d.remote == null ? null : groupByPeer(d.remote)
  return (
    <EditorPanel name={d.device_name} meta={<SteeringStateCell d={d} />} rowAttr="steer-ap" rowID={d.device_id} onClose={onClose}>
      <PanelSection>
        <p className="settings-note">{d.reason}</p>
        {d.read_at != null && (
          <p className="settings-muted">
            <Age seconds={d.read_at} prefix="Checked " />
            {d.stale && ' · stale: the router has not answered a usteer read since'}
            {d.paused && ' · polling paused'}
          </p>
        )}
        {d.local == null && d.local_note && <p className="settings-muted">This router&apos;s access points not read · {d.local_note}</p>}
        {d.remote == null && d.remote_note && <p className="settings-muted">Peer routers not read · {d.remote_note}</p>}
      </PanelSection>
      {d.local != null && (
        <PanelSection title={`This router's access points · ${d.local.length}`}>
          {d.local.length === 0 ? <p className="settings-muted">usteer lists none.</p> : d.local.map((n) => (
            <PropList key={n.name}>
              <PropRow label="Access point"><strong>{steeringNodeTitle(n, false)}</strong></PropRow>
              <PropRow label="Clients">{n.max_clients != null ? `${n.clients} of at most ${n.max_clients}` : n.clients}</PropRow>
              <PropRow label="Channel busy">
                {n.load_pct === 0 ? '0% reported · idle or awaiting the second survey' : `${n.load_pct}%`}
              </PropRow>
              <PropRow label="Noise">{n.noise_dbm != null ? `${n.noise_dbm} dBm` : <NotRead why="usteer has no survey yet" />}</PropRow>
              <PropRow label="BSSID"><code>{n.bssid}</code></PropRow>
            </PropList>
          ))}
        </PanelSection>
      )}
      {peers != null && (
        <PanelSection title={`Peer routers usteer hears · ${peers.length}`}>
          {peers.length === 0 ? <p className="settings-muted">usteer hears no peer.</p> : peers.map(([peer, nodes]) => (
            <PropList key={peer}>
              <PropRow label="Peer router"><strong>{peer}</strong></PropRow>
              <PropRow label="From this peer">{sumOf(nodes, (n) => n.roams_in)} roams here</PropRow>
              <PropRow label="To this peer">{sumOf(nodes, (n) => n.roams_out)} roams there</PropRow>
              <PropRow label="Counted">while usteer has known this peer</PropRow>
              {nodes.map((n) => (
                <PropRow key={n.name} label="Access point">
                  {steeringNodeTitle(n, true)} · {n.clients} {n.clients === 1 ? 'client' : 'clients'} · <code>{n.bssid}</code>
                </PropRow>
              ))}
            </PropList>
          ))}
        </PanelSection>
      )}
    </EditorPanel>
  )
}

/**
 * What each configured backhaul is actually doing.
 *
 * Deliberately a separate card from the mesh editor above it. That one is
 * desired state — what you want built. This is observed state — what is
 * running, or why nothing is. Merging them puts a green tick next to a form
 * field and invites the reading that saving the form made it true.
 *
 * The rule this card exists to hold: it switches on `state` and never decides
 * for itself what the other fields mean together. A screen that reads a null
 * peer count as zero is a second implementation of the controller's health
 * logic, and the two drift — which is how this project once had two screens
 * answering one question two different ways.
 */
function MeshHealth() {
  const [res, setRes] = useState<MeshHealthResult | null>(null)
  const [err, setErr] = useState('')

  useEffect(() => {
    let live = true
    const load = async () => {
      try {
        const r = await api.meshHealth()
        if (live) {
          setRes(r)
          setErr('')
        }
      } catch (e) {
        if (live) setErr(e instanceof Error ? e.message : String(e))
      }
    }
    load()
    // Cheap to ask: the controller reads no device to answer this, so a
    // refresh costs nothing on anyone's request budget.
    const t = setInterval(load, 30_000)
    return () => {
      live = false
      clearInterval(t)
    }
  }, [])

  if (err) return <Group title="Backhaul health" anchor="mesh-health"><div role="alert"><Banner tone="critical">{err}</Banner></div></Group>
  if (!res) return null

  return (
    <Group title="Backhaul health" anchor="mesh-health">
      {res.links.length === 0 ? (
        <div style={{ fontSize: 12, color: 'var(--text-secondary)' }}>
          {res.note}
        </div>
      ) : (
        <div style={{ display: 'grid', gap: 8 }}>
          {res.links.map((l) => (
            <MeshLinkRow key={`${l.device_id}:${l.mesh_id}`} l={l} />
          ))}
        </div>
      )}
    </Group>
  )
}

/** The tone-to-colour mapping, in one place. The controller decides the tone
 *  alongside the state, so a screen cannot disagree with another screen about
 *  how serious the same fact is. */
const meshTone: Record<string, string> = {
  ok: 'var(--good)',
  normal: 'var(--text-secondary)',
  muted: 'var(--text-muted)',
  warning: 'var(--warning)',
  critical: 'var(--critical)',
}

function MeshLinkRow({ l }: { l: MeshLink }) {
  return (
    <div
      style={{
        border: '1px solid var(--border)',
        borderLeft: `3px solid ${meshTone[l.tone] ?? 'var(--border)'}`,
        borderRadius: 6,
        padding: '6px 8px',
        fontSize: 12,
      }}
    >
      <div style={{ display: 'flex', justifyContent: 'space-between', gap: 8, flexWrap: 'wrap' }}>
        <span style={{ fontWeight: 600 }}>
          {l.name}{' '}
          <span style={{ fontWeight: 400, color: 'var(--text-muted)' }}>
            on {l.device_name}
            {l.iface ? ` · ${l.iface}` : ''}
          </span>
        </span>
        <span style={{ color: meshTone[l.tone] ?? 'inherit' }}>{l.state}</span>
      </div>
      <div style={{ color: 'var(--text-secondary)', marginTop: 2 }}>{l.reason}</div>
      {/* Peers render only when they were counted. `null` means nobody looked,
          and drawing "0 peers" for it would be the exact lie the state
          vocabulary exists to prevent. */}
      {l.peers && l.peers.length > 0 && (
        <div style={{ marginTop: 4, display: 'grid', gap: 2 }}>
          {l.peers.map((p) => (
            <div key={p.mac} style={{ color: 'var(--text-muted)' }}>
              <code>{p.mac}</code>
              {p.plink ? ` · ${p.plink}` : ' · link state not reported'}
              {p.signal_dbm != null ? ` · ${p.signal_dbm} dBm` : ''}
            </div>
          ))}
        </div>
      )}
    </div>
  )
}

/**
 * Wireless uplinks: devices that reach the network over the air.
 *
 * For the router in the room with no ethernet run to it — the awkward half of
 * "extend your network with hardware you already own", and the case a mesh
 * cannot cover when one end's driver refuses 802.11s.
 *
 * Two things this card insists on saying, because they are the two the
 * controller cannot check for anyone. A device bridged into a network it is
 * ALSO cabled to is a layer-2 loop, and OpenWrt bridges ship with STP off so
 * nothing breaks it. And once applied, that station is how the controller
 * reaches the device — so removing it later is editing the road while driving
 * down it.
 */
function Uplinks({
  site,
  devices,
  readOnly = '',
  onChanged,
}: {
  site: Site
  devices: Device[]
  readOnly?: string
  onChanged: () => void
}) {
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  const [note, setNote] = useState('')

  // Only networks that actually accept bridges. Offering the others would let
  // someone build the exact configuration whose failure mode is indisting-
  // uishable from a driver refusing 4-address frames.
  const bridgeable = site.wlans.filter((w) => w.enabled && w.allow_uplink)

  async function save(u: Partial<Uplink> & { id?: number }) {
    setBusy(true)
    try {
      const res = await api.saveUplink(u)
      setNote(res.note)
      setErr('')
      onChanged()
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy(false)
    }
  }

  async function remove(id: number) {
    setBusy(true)
    try {
      const res = await api.deleteUplink(id)
      setNote(res.note)
      setErr('')
      onChanged()
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy(false)
    }
  }

  const nameOf = (id: number) =>
    devices.find((d) => d.id === id)?.name ?? `device ${id}`
  const ssidOf = (id: number) => site.wlans.find((w) => w.id === id)?.ssid ?? '—'

  return (
    <Group
      title="Wireless uplinks"
      anchor="uplinks"
      description={<>
        Bridges an uncabled device over Wi-Fi; the target network must allow wireless bridges.{' '}
        <Why label="Why? About wireless uplinks" title="Wireless uplinks">
          The device joins as a 4-address bridge, putting its wired ports and
          its own access points on the network over the air. Enable{' '}
          <strong>Allow devices to join this network as a wireless bridge</strong>{' '}
          on the network itself before adding the uplink.
        </Why>
      </>}
    >
      {err && <div role="alert"><Banner tone="critical">{err}</Banner></div>}

      {bridgeable.length === 0 ? (
        <div style={{ fontSize: 12, color: 'var(--text-secondary)' }}>
          No network accepts wireless bridges yet, so there is nothing a device
          could join. Turn that on for a network above first.
        </div>
      ) : (
        <div style={{ display: 'grid', gap: 8 }}>
          {site.uplinks.length === 0 && (
            <div style={{ fontSize: 12, color: 'var(--text-secondary)' }}>
              No device is using a wireless uplink.
            </div>
          )}
          {site.uplinks.map((u) => (
            <div
              key={u.id}
              style={{
                border: '1px solid var(--border)',
                borderRadius: 6,
                padding: '6px 8px',
                fontSize: 12,
                display: 'flex',
                flexWrap: 'wrap',
                justifyContent: 'space-between',
                alignItems: 'center',
                gap: 8,
              }}
            >
              <span>
                <strong>{nameOf(u.device_id)}</strong>{' '}
                <span style={{ color: 'var(--text-muted)' }}>
                  joins {ssidOf(u.wlan_id)} on {u.band}
                  {u.enabled ? '' : ' (disabled)'}
                </span>
              </span>
              <Button
                aria-label={`Remove wireless uplink for ${nameOf(u.device_id)}`}
                onClick={() => remove(u.id)}
                disabled={busy || !!readOnly}
              >
                Remove
              </Button>
            </div>
          ))}

          <UplinkAdd
            devices={devices.filter(
              (d) => isManagedDevice(d) && !site.uplinks.some((u) => u.device_id === d.id),
            )}
            wlans={bridgeable}
            busy={busy || !!readOnly}
            onAdd={save}
          />
        </div>
      )}

      {/* The note comes from the server rather than being restated here, so
          there is one wording of a hazard rather than two that can drift. */}
      {note && (
        <div style={{ marginTop: 10 }}>
          <Banner tone="warning">{note}</Banner>
        </div>
      )}
    </Group>
  )
}

function UplinkAdd({
  devices,
  wlans,
  busy,
  onAdd,
}: {
  devices: Device[]
  wlans: WLAN[]
  busy: boolean
  onAdd: (u: Partial<Uplink>) => void
}) {
  const [deviceID, setDeviceID] = useState(0)
  const [wlanID, setWLANID] = useState(wlans[0]?.id ?? 0)
  const [band, setBand] = useState<'2g' | '5g'>('5g')

  if (devices.length === 0) {
    return (
      <div style={{ fontSize: 12, color: 'var(--text-muted)' }}>
        Every adopted device already has an uplink, or there are none to add.
        One per device: a router with two would bridge the same network to
        itself twice, which is a loop rather than redundancy.
      </div>
    )
  }

  return (
    <div style={{ display: 'flex', gap: 8, alignItems: 'flex-end', flexWrap: 'wrap' }}>
      {/* Not <Field>: that component renders an <input>, which is a void
          element, so giving it a <select> as children throws at render and
          takes the whole screen with it. Caught by a test rather than by
          somebody opening the page, which is the first time that has happened
          in this project. */}
      <Picker label="Device" value={deviceID} onChange={(v) => setDeviceID(Number(v))}>
        <option value={0}>Choose…</option>
        {devices.map((d) => (
          <option key={d.id} value={d.id}>
            {d.name}
          </option>
        ))}
      </Picker>
      <Picker label="Joins network" value={wlanID} onChange={(v) => setWLANID(Number(v))}>
        {wlans.map((w) => (
          <option key={w.id} value={w.id}>
            {w.ssid}
          </option>
        ))}
      </Picker>
      <Picker
        label="Band"
        value={band}
        onChange={(v) => setBand(String(v) as '2g' | '5g')}
      >
        <option value="5g">5 GHz</option>
        <option value="2g">2.4 GHz</option>
      </Picker>
      <Button
        kind="primary"
        disabled={busy || !deviceID || !wlanID}
        onClick={() => onAdd({ device_id: deviceID, wlan_id: wlanID, band, enabled: true })}
      >
        Add uplink
      </Button>
    </div>
  )
}

function isManagedDevice(device: Device): boolean {
  return device.adopted && (device.management_mode ?? 'managed') === 'managed'
}

/** A labelled <select>. Field renders an <input> and cannot take children. */
function Picker({
  label,
  value,
  onChange,
  children,
}: {
  label: string
  value: string | number
  onChange: (v: string | number) => void
  children: React.ReactNode
}) {
  return (
    <label style={{ display: 'block' }}>
      <div style={{ fontSize: 12, color: 'var(--text-secondary)', marginBottom: 4 }}>
        {label}
      </div>
      <select
        value={value}
        onChange={(e) =>
          onChange(typeof value === 'number' ? Number(e.target.value) : e.target.value)
        }
        style={{
          height: 30,
          padding: '0 8px',
          borderRadius: 6,
          background: 'var(--surface-0)',
          border: '1px solid var(--border-strong)',
          color: 'var(--text-primary)',
          fontSize: 13,
        }}
      >
        {children}
      </select>
    </label>
  )
}


/**
 * The PMF value a security mode can actually hold.
 *
 * Mirrors the renderer, which is the authority: nothing for Open, required for
 * WPA3 and Enhanced Open since both mandate it, and at least optional for
 * transitional WPA2/WPA3 where disabling it silently removes the WPA3 half of a
 * network still advertising it. Keeping the two in step matters because the
 * renderer will coerce regardless — and a form that shows one thing while the
 * device gets another is the failure this project keeps finding.
 */
function clampPMF(mode: WLAN['security_mode'], pmf: WLAN['pmf'] | undefined): WLAN['pmf'] {
  switch (mode) {
    case 'none':
      return '0'
    case 'sae':
    case 'owe':
      return '2'
    case 'sae-mixed':
      return pmf === '2' ? '2' : '1'
    default:
      return pmf ?? '1'
  }
}
