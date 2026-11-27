import { useCallback, useContext, useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from 'react'
import type { CSSProperties, KeyboardEvent as ReactKeyboardEvent, PointerEvent as ReactPointerEvent, ReactNode } from 'react'
import { api, ApiError } from '../lib/api'
import type { Client, Device, TopologyEdge, TopologyLayout, TopologyLayoutConflict, TopologyNode, TopologyPin, TopologySnapshot } from '../lib/api'
import { Banner, Button, Notice, Unknown } from '../components/ui'
import { Age } from '../components/Quantity'
import { DataGrid, type Column } from '../components/DataGrid'
import { GridPopover } from '../components/gridParts'
import { useUrlFilters } from '../components/gridHooks'
import { PanelSection, PropertyPanel, PropList, PropRow, usePanelMode } from '../components/PropertyPanel'
import { DeviceGlyph } from '../components/DeviceGlyph'
import { age, dateTimeMs, dbm, decimal, linkSpeed } from '../lib/format'
import { NARROW_QUERY, useMedia } from '../lib/media'
import { OpenPanelContext, focusPageHeading } from '../lib/pageHeading'
import { DeviceDetailPanel, deviceFunctions, deviceGlyph, functionNames } from './Devices'
import type { UnreachableSince } from './Devices'
import {
  LEVEL_GAP, MAP_MARGIN, NODE_H, NODE_W, buildTopologyMap, constrainTopologyPosition, pathToRoot, readBrowserLayout,
  removeBrowserLayout, topologyLayoutProblem, topologyLinkRoute, weakestConfidence,
  type BrowserLayout, type LinkRoute, type MapNode, type Position, type SavedPositions, type TopologyMap,
} from './Topology.layout'
import { TunnelList, TunnelPanel, TunnelSample, tunnelName } from './TopologyTunnels'
import { Evidence, LineSample, confidenceWords, mediumWords, type Confidence } from './topologyEvidence'
import { TopologyRack } from './TopologyRack'
import './Topology.css'

type Mode = 'current' | 'history'
type HistoryPreset = '1' | '24' | '168' | '744' | 'custom'
type HistoryRange =
  | { kind: 'preset'; hours: number }
  | { kind: 'custom'; from: number; to: number }

const hourMillis = 60 * 60 * 1000
const CLIENT_LIMIT = 5000
const HELD = 'Available once the action in the device panel finishes.'
const maxHistoryMillis = 31 * 24 * hourMillis
/** The current map and the client signals refresh once a minute; older than twice that, the map is stale (4.10). */
const REFRESH_MS = 60_000
const ZOOM_MIN = 0.25
const ZOOM_MAX = 2
const ZOOM_STEP = 1.25

/** One save of a mode's shared layout: a move or reset made here, or a browser's arrangement being moved over. */
interface LayoutJob {
  kind: 'move' | 'reset' | 'import' | 'replace'
  positions: SavedPositions
  /** The browser arrangement this save moves; removed from the browser only once the controller confirms it. */
  browser?: BrowserLayout
  /** The account the save was made for: an answer for another one is ignored. */
  site: string
  /**
   * The revision of the layout this one was drawn on. A move made while this view's own save was in flight is drawn
   * on that save's result, so it goes from the revision that save returns; any other newer revision is someone
   * else's, which the controller refuses the save over.
   */
  base: number
}
/** A pin change the controller confirmed, and how to say it once the map read after it is on screen. */
interface PinChange {
  /** What was done, true whatever the map shows. */
  done: string
  /** The placement, said only when the map read after the change shows it. */
  drawn: string
  /** The pin that map should hold for the node, or null for none. */
  expect: { parent: string; port: string } | null
}
/** What the last pin change for a node did, said once the map read after it is shown. */
interface PinStatus {
  child: string
  text: string
  /** Offered again when the map could not be read after the change. */
  retry?: PinChange
}
const layoutJobWords: Record<LayoutJob['kind'], { refused: string; unconfirmed: string; conflict: string; retry: string }> = {
  move: {
    refused: 'Your move was not saved.',
    unconfirmed: 'Your move may not have been saved.',
    conflict: 'Make the move again on their layout if it is still needed.',
    retry: 'move the node again if needed',
  },
  reset: {
    refused: 'The layout was not reset.',
    unconfirmed: 'The layout may not have been reset.',
    conflict: 'Reset it again if that is still wanted.',
    retry: 'reset it again if needed',
  },
  import: {
    refused: "This browser's arrangement was not moved to the shared layout.",
    unconfirmed: "This browser's arrangement may not have been moved to the shared layout.",
    conflict: 'This browser keeps its arrangement; choose Replace shared layout if it should replace theirs.',
    retry: 'choose Replace shared layout if it is still wanted',
  },
  replace: {
    refused: "This browser's arrangement did not replace the shared layout.",
    unconfirmed: "This browser's arrangement may not have replaced the shared layout.",
    conflict: 'This browser keeps its arrangement; choose Replace shared layout if it should replace theirs.',
    retry: 'choose Replace shared layout if it is still wanted',
  },
}

/** What the routers currently report about a pinned child, in words that never call the pin confirmed. */
function pinStateText(pin: TopologyPin): string {
  if (pin.state === 'contradicted') return 'A different connection'
  if (pin.state === 'agrees') return pin.port_unverified ? 'The same device, but no port' : 'The same connection'
  return pin.stale.length > 0 ? 'Nothing now; an earlier report is listed below' : 'Nothing: the pin is the only statement of where it connects'
}
const OPEN_ACCESS = { canWrite: true, reason: '' }
const radio = (medium: TopologyEdge['medium']) => medium === 'wireless' || medium === 'mesh'
/** A client group's medium: what its links say, with an unreported medium named rather than guessed. */
function groupMediumLine(edges: TopologyEdge[]) {
  const kinds = new Set(edges.map((edge) => radio(edge.medium) ? 'Wireless' : edge.medium === 'wired' ? 'Wired' : 'Medium not reported'))
  return (['Wired', 'Wireless', 'Medium not reported'] as const).filter((kind) => kinds.has(kind)).join(' · ')
}

function datetimeLocalValue(ms: number) {
  const date = new Date(ms)
  const part = (value: number) => String(value).padStart(2, '0')
  return `${date.getFullYear()}-${part(date.getMonth() + 1)}-${part(date.getDate())}T${part(date.getHours())}:${part(date.getMinutes())}`
}

function normalizeTopologySnapshot(snapshot: TopologySnapshot): TopologySnapshot {
  const edges = (value: TopologyEdge[] | null | undefined) => (Array.isArray(value) ? value : []).map((edge) => ({
    ...edge,
    evidence: (Array.isArray(edge.evidence) ? edge.evidence : [])
      .filter((item) => item != null && typeof item === 'object')
      .map((item) => ({
        ...item,
        detail: item.detail && typeof item.detail === 'object' ? item.detail : {},
      })),
    ambiguities: (Array.isArray(edge.ambiguities) ? edge.ambiguities : [])
      .filter((ambiguity) => typeof ambiguity === 'string'),
  }))

  return {
    ...snapshot,
    nodes: Array.isArray(snapshot.nodes) ? snapshot.nodes : [],
    edges: edges(snapshot.edges),
    last_known_edges: edges(snapshot.last_known_edges),
    gaps: (Array.isArray(snapshot.gaps) ? snapshot.gaps : [])
      .filter((gap) => typeof gap === 'string'),
    pins: (Array.isArray(snapshot.pins) ? snapshot.pins : []).map((pin) => ({
      ...pin, port_unverified: pin.port_unverified === true,
      agreeing: edges(pin.agreeing), contradicting: edges(pin.contradicting), stale: edges(pin.stale), loop: edges(pin.loop),
    })),
  }
}

/** The layout a 409 returns: the one someone else saved after this browser read it. */
function layoutConflict(body: unknown): TopologyLayout | null {
  const conflict = body as Partial<TopologyLayoutConflict> | undefined
  const layout = conflict?.code === 'layout_changed' ? conflict.layout : undefined
  return layout && typeof layout.revision === 'number' && layout.positions && typeof layout.positions === 'object' ? layout : null
}

function detailValue(value: unknown): string {
  if (Array.isArray(value)) return `[${value.map(detailValue).join(', ')}]`
  if (value && typeof value === 'object') {
    return `{${Object.entries(value as Record<string, unknown>)
      .sort(([a], [b]) => a.localeCompare(b))
      .map(([key, nested]) => `${key}: ${detailValue(nested)}`)
      .join(', ')}}`
  }
  return value === null ? 'null' : String(value)
}

export function detailText(detail: Record<string, unknown>) {
  return Object.entries(detail)
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([key, value]) => `${key}: ${detailValue(value)}`)
    .join(' · ')
}

function edgeVLAN(edge: TopologyEdge) {
  for (const evidence of edge.evidence) {
    const value = evidence.detail.vlan ?? evidence.detail.vlan_id
    if (typeof value === 'number' && Number.isInteger(value) && value >= 0) return String(value)
    if (typeof value === 'string' && /^\d{1,4}$/.test(value)) return value
  }
  return 'unknown'
}

export function topologyEdgesAt(edges: TopologyEdge[], at: number) {
  return edges.filter((edge) => edge.valid_from <= at && (edge.valid_to == null || at < edge.valid_to))
}

const topologyCapabilitySource = /^device:(\d+)\/(?:brctl\.showmacs|brctl\.showstp|ip-[46]-neigh): source call failure: (.+)$/i

function topologyCapabilityDeviceCount(gaps: string[]) {
  const devices = new Set<string>()
  for (const gap of gaps) {
    const match = gap.match(topologyCapabilitySource)
    if (match?.[2].split(', ').includes('access/permission denied')) devices.add(match[1])
  }
  return devices.size
}

function lldpCapabilityDeviceCount(gaps: string[]) {
  const devices = new Set<string>()
  for (const gap of gaps) {
    const match = gap.match(/^device:(\d+)\/lldp:/i)
    if (match) devices.add(match[1])
  }
  return devices.size
}

const plural = (count: number, one: string, many = `${one}s`) => `${decimal(count)} ${count === 1 ? one : many}`

function GlobeGlyph({ size }: { size: number }) {
  return (
    <svg width={size} height={size} viewBox="0 0 64 64" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" aria-hidden="true" focusable="false">
      <circle cx="32" cy="32" r="22" />
      <ellipse cx="32" cy="32" rx="10" ry="22" />
      <path d="M10 32h44M14 21h36M14 43h36" />
    </svg>
  )
}

/** What the map, the list and the panels know about the subject of one snapshot node. */
interface Subject {
  name: string
  glyph: ReactNode
  /** The second line: role, client count, and the state word when not online. */
  line: string
  offline: boolean
  /** An operator paused polling of this device: not offline, and drawn apart from it. */
  paused: boolean
}

/** Clients drawn under a device: those routers report there, and those only a pin places there. */
interface ClientCount { observed: number; pinned: number }

function describeNode(node: TopologyNode, device: Device | undefined, counts: ClientCount | undefined, glyphSize: number): Subject {
  const offline = node.online === false
  // The state word leads the line: a map node truncates it, and a state cut off by the ellipsis would leave the
  // mark as the only signal.
  if (node.synthetic) return { name: node.name || node.id, glyph: <GlobeGlyph size={glyphSize} />, line: 'Upstream, not managed', offline, paused: false }
  if (node.kind === 'client') return { name: node.name || node.mac || node.id, glyph: <DeviceGlyph kind="client" size={glyphSize} />, line: offline ? 'Offline · Client' : 'Client', offline, paused: false }
  const role = device ? functionNames(deviceFunctions(device)) : 'Device'
  // Clients placed only by a pin are counted apart: a pin is not a router reporting them there.
  const observed = counts?.observed ?? 0
  const pinned = counts?.pinned ?? 0
  const clients = observed + pinned === 0 ? ''
    : ` · ${pinned === 0 ? plural(observed, 'client') : observed === 0 ? plural(pinned, 'pinned client') : `${plural(observed + pinned, 'client')} (${decimal(pinned)} pinned)`}`
  const paused = device?.status === 'paused'
  const state = paused ? 'Paused · ' : offline ? 'Offline · ' : ''
  return {
    name: node.name || device?.name || node.id,
    glyph: <DeviceGlyph kind={device ? deviceGlyph(device) : 'unknown'} size={glyphSize} />,
    line: `${state}${role}${clients}`,
    offline: offline && !paused,
    paused,
  }
}

/** The subject's state mark: a critical dot when offline, two bars when paused, nothing when online. */
function SubjectMark({ subject }: { subject: Subject }) {
  if (subject.paused) return <span className="topology-dot" data-tone="paused" aria-hidden="true" />
  if (subject.offline) return <span className="topology-dot" data-tone="critical" aria-hidden="true" />
  return null
}

/** One line drawn on the map: a snapshot link, or the summary of a collapsed group's links. */
interface MapLink {
  key: string
  parent: string
  child: string
  edges: TopologyEdge[]
  confidence: Confidence
  route: LinkRoute
  port: string
  wireless: boolean
  signal: string
  /** A pinned link the routers' current reports contradict. */
  disputed: boolean
}

/**
 * Topology (design direction 4.6): the map of the network as a layered tree
 * from the root down, filling the page under a 40 px toolbar. Below 720 px the
 * same links as an indented list are the default view and the map is the
 * alternative. Selecting a node or a link opens the property panel; the open
 * subject and the view live in the URL (`/topology?open=device:3`,
 * `?open=link:7`, `?view=table`).
 */
export function Topology({ onReviewCapabilities, userKey, devices = [], onOpenClient, editAccess = OPEN_ACCESS }: {
  onReviewCapabilities?: () => void
  userKey?: string
  /** The shell's device list: each device node's role glyph and role line. */
  devices?: Device[]
  /** Opens a client's own panel on the Clients screen. */
  onOpenClient?: (client: Client) => void
  /** Who may arrange the shared layout and pin: an Operator or above, never the demo. */
  editAccess?: { canWrite: boolean; reason: string }
} = {}) {
  const canEdit = editAccess.canWrite
  const [mode, setMode] = useState<Mode>('current')
  const [historyRange, setHistoryRange] = useState<HistoryRange>({ kind: 'preset', hours: 24 })
  const [rangeChoice, setRangeChoice] = useState<HistoryPreset>('24')
  const [customFrom, setCustomFrom] = useState('')
  const [customTo, setCustomTo] = useState('')
  const [customRangeError, setCustomRangeError] = useState('')
  const [loaded, setLoaded] = useState<{ query: string; data: TopologySnapshot; from: number; to: number; receivedAt: number; receivedMono: number } | null>(null)
  const [failure, setFailure] = useState<{ query: string; message: string } | null>(null)
  const [loadingQuery, setLoadingQuery] = useState<string | null>(null)
  const [historyAt, setHistoryAt] = useState(0)
  const [vlan, setVLAN] = useState('all')
  const [showClients, setShowClients] = useState(true)
  const [expanded, setExpanded] = useState<ReadonlySet<string>>(() => new Set())
  const [zoom, setZoom] = useState(1)
  // A node focused by the keyboard that is wider than the canvas at this zoom (a phone at a high zoom) is drawn only
  // as wide as the canvas shows, its name cut with an ellipsis rather than by the canvas's edge. In map units.
  const [fitNode, setFitNode] = useState<{ id: string; zoom: number; width: number } | null>(null)
  const [panning, setPanning] = useState(false)
  const [arranging, setArranging] = useState(false)
  const [layoutNodeID, setLayoutNodeID] = useState('')
  const [layoutMessage, setLayoutMessage] = useState('')
  // What the last pin change did: said in the panel showing that node (on a phone it covers the page), else here.
  const [pinStatus, setPinStatus] = useState<PinStatus | null>(null)
  const [activeID, setActiveID] = useState('')
  // The tree is being walked from the keyboard (a key pressed in it since the last pointer press). The focused node
  // then draws its ring whether or not the browser's own heuristic would (WebKit, after a pointer press, may not).
  const [keyboardNav, setKeyboardNav] = useState(false)
  const [unplacedOpen, setUnplacedOpen] = useState(false)
  const [coverageOpen, setCoverageOpen] = useState(false)
  const [clientList, setClientList] = useState<Client[]>([])
  // More clients than one request returns: the rest have no reading here, which is not "no signal".
  const [clientsCut, setClientsCut] = useState(false)
  const [clientsFailed, setClientsFailed] = useState(false)
  const [now, setNow] = useState(() => Date.now())
  // Seconds on a monotonic clock, as the ports view ages a port reading: a change to the system clock cannot stretch it.
  const [mono, setMono] = useState(() => performance.now() / 1000)
  const [focusRequest, setFocusRequest] = useState(0)
  const [tableOrder, setTableOrder] = useState<string[]>([])
  // Bumped by Refresh: the rack is read again with the map.
  const [rackReload, setRackReload] = useState(0)
  const [{ open, view: viewParam }, setQuery] = useUrlFilters({ open: '', view: '' })
  const narrow = useMedia(NARROW_QUERY)
  const panelMode = usePanelMode()
  const unreachableSince = useRef<UnreachableSince>(new Map()).current
  // `?view=rack`: the physical rack (Phase 39), drawn from the current map only.
  const view: 'map' | 'table' | 'rack' = viewParam === 'map' || viewParam === 'table' || viewParam === 'rack' ? viewParam : narrow ? 'table' : 'map'
  // History is not drawn as a rack: however the view was reached (the Rack button, a link, Back), it shows the current map.
  useEffect(() => { if (view === 'rack' && mode !== 'current') setMode('current') }, [view, mode])

  // The arrangement is the site's one shared layout (owner decision D28), one per mode. `shared` is what each mode
  // draws: the controller's layout, with this view's moves on top while they are being saved. The site is the
  // signed-in account's: the controller behind a session is the one serving this page.
  const site = userKey ?? ''
  const siteRef = useRef(site)
  const layoutScope = mode
  const [shared, setShared] = useState<Partial<Record<Mode, TopologyLayout>>>({})
  const [layoutReadError, setLayoutReadError] = useState('')
  // The arrangement this browser kept before layouts were shared, per mode: moved onto the shared layout once.
  const [browserLayout, setBrowserLayout] = useState<Partial<Record<Mode, BrowserLayout>>>({})
  // The modes whose browser arrangement is being moved: drawn at once, but not arranged until the controller has it,
  // so no move can be built on the empty layout it replaces. Each mode's move-over is its own.
  const [importing, setImportingState] = useState<Partial<Record<Mode, true>>>({})
  const importingRef = useRef<Partial<Record<Mode, true>>>({})
  const setImporting = useCallback((forMode: Mode, on: boolean) => {
    const next = { ...importingRef.current }
    if (on) next[forMode] = true
    else delete next[forMode]
    importingRef.current = next
    setImportingState(next)
  }, [])
  // A save the controller refused or did not confirm: said where the move was made, until the next one. `onRead` is
  // what it says once a later read of the layout succeeds (after an unconfirmed save whose reread failed).
  const [layoutAlert, setLayoutAlert] = useState<{ id: number; mode: Mode; title: string; text: string; onRead?: string } | null>(null)
  const layoutAlertID = useRef(0)
  // The controller's latest layout per mode. Revisions only grow: a read or save answered after a newer one, even
  // from an earlier visit to the mode, never rolls it back.
  const server = useRef<Partial<Record<Mode, TopologyLayout>>>({})
  // Saves go one at a time, with the latest move of each mode queued behind, so quick keyboard moves never conflict
  // with each other, only with someone else's save. A mode change neither drops nor redirects a queued move.
  const queued = useRef<Partial<Record<Mode, LayoutJob>>>({})
  const saving = useRef(false)
  const modeRef = useRef(mode)
  modeRef.current = mode
  const [previewPosition, setPreviewPosition] = useState<{ key: string; id: string; position: Position } | null>(null)
  const nodeDrag = useRef<{
    id: string; pointerID: number; x: number; y: number; start: Position; position: Position; moved: boolean; key: string
    /** The revision of the layout the drag began on: a layout read meanwhile never becomes its base. */
    base: number
  } | null>(null)
  const draggedRecently = useRef(false)
  const pageRef = useRef<HTMLDivElement>(null)
  const viewportRef = useRef<HTMLDivElement>(null)
  const coverageRef = useRef<HTMLButtonElement>(null)
  const unplacedID = useId()
  const layoutHelpID = useId()
  const generation = useRef(0)
  const activeRequest = useRef<AbortController | null>(null)
  const clientGeneration = useRef(0)
  const pan = useRef<{ pointerID: number; x: number; y: number; left: number; top: number; moved: boolean } | null>(null)
  const rangeKey = historyRange.kind === 'preset'
    ? `preset:${historyRange.hours}`
    : `custom:${historyRange.from}:${historyRange.to}`
  const query = mode === 'current' ? 'current' : `history:${rangeKey}`
  // The coverage popover does not reopen on its own after a load.
  useEffect(() => setCoverageOpen(false), [query])

  // A layout is taken only when it is newer than the one held: revisions only grow, so a slow read cannot undo a save.
  const adoptLayout = useCallback((forMode: Mode, layout: TopologyLayout) => {
    const known = server.current[forMode]
    if (known && layout.revision <= known.revision) return false
    server.current[forMode] = layout
    setShared((current) => ({ ...current, [forMode]: layout }))
    return true
  }, [])

  const cancelDrag = useCallback(() => {
    nodeDrag.current = null
    setPreviewPosition(null)
  }, [])

  // A status line belongs to the mode it is about; a save finishing for the other mode says nothing here.
  const announce = useCallback((forMode: Mode, text: string) => {
    if (forMode === modeRef.current) setLayoutMessage(text)
  }, [])

  const finishBrowserLayout = useCallback((forMode: Mode, browser: BrowserLayout) => {
    const result = removeBrowserLayout(browser)
    setBrowserLayout((current) => {
      const next = { ...current }
      delete next[forMode]
      return next
    })
    const moved = 'The arrangement this browser had saved is now the shared layout: everyone on this site sees it.'
    announce(forMode, {
      removed: moved,
      'kept-partial': `${moved} ${plural(browser.skipped, 'entry', 'entries')} could not be moved and stay in this browser.`,
      'kept-changed': `${moved} This browser's copy changed in another tab meanwhile, so it was kept.`,
      'kept-denied': `${moved} This browser's copy could not be removed from its storage, so it is offered again next time.`,
    }[result])
  }, [announce])

  // The controller's layout as it is now, drawn whatever this view had on top: after a save with no answer. Resolves
  // whether the controller answered, so the screen can say which layout it shows.
  const rereadLayout = useCallback(async (forMode: Mode, forSite: string): Promise<boolean> => {
    let answered = false
    try {
      const layout = await api.topologyLayout(forMode)
      if (forSite !== siteRef.current) return false
      const known = server.current[forMode]
      if (!known || layout.revision >= known.revision) server.current[forMode] = layout
      answered = true
    } catch {
      // The last layout the controller confirmed is drawn instead.
    }
    if (forSite !== siteRef.current || queued.current[forMode]) return answered
    const held = server.current[forMode]
    if (held) setShared((current) => ({ ...current, [forMode]: held }))
    return answered
  }, [])

  const flushLayout = useCallback(async () => {
    if (saving.current) return
    saving.current = true
    // Per mode, the revision this view's last save went from and the one it returned: a move queued behind that save
    // was drawn on its result, so it goes from the returned revision.
    const chained: Partial<Record<Mode, { from: number; to: number }>> = {}
    try {
      for (;;) {
        const forMode = (['current', 'history'] as const).find((value) => queued.current[value])
        if (!forMode) break
        const job = queued.current[forMode]!
        delete queued.current[forMode]
        if (!server.current[forMode] || job.site !== siteRef.current) continue
        const words = layoutJobWords[job.kind]
        const problem = topologyLayoutProblem(job.positions)
        const base = chained[forMode]?.from === job.base ? chained[forMode]!.to : job.base
        try {
          if (problem) throw new ApiError(400, problem)
          const stored = await api.saveTopologyLayout(forMode, base, job.positions)
          if (job.site !== siteRef.current) continue
          chained[forMode] = { from: base, to: stored.revision }
          const known = server.current[forMode]
          const newest = !known || stored.revision >= known.revision
          if (newest) server.current[forMode] = stored
          // A move made while this save was in flight stays drawn; it is saved next, from this revision. A newer
          // layout read meanwhile (someone else's) stays drawn instead of this older answer.
          if (newest) {
            setShared((current) => ({
              ...current,
              [forMode]: queued.current[forMode] && current[forMode] ? { ...stored, positions: current[forMode]!.positions } : stored,
            }))
          }
          setLayoutAlert((current) => current?.mode === forMode ? null : current)
          if (job.browser) {
            setImporting(forMode, false)
            finishBrowserLayout(forMode, job.browser)
          } else {
            announce(forMode, Object.keys(stored.positions).length
              ? 'Layout saved for everyone on this site.'
              : 'Automatic layout restored for everyone on this site.')
          }
        } catch (e) {
          if (job.site !== siteRef.current) continue
          // Moves made on top of the one that was not saved go with it: they were built from it.
          delete queued.current[forMode]
          if (forMode === modeRef.current) cancelDrag()
          setImporting(forMode, false)
          const id = ++layoutAlertID.current
          const theirs = e instanceof ApiError && e.status === 409 ? layoutConflict(e.body) : null
          if (theirs) {
            const known = server.current[forMode]
            if (!known || theirs.revision > known.revision) server.current[forMode] = theirs
            const held = server.current[forMode]!
            setShared((current) => ({ ...current, [forMode]: held }))
            setLayoutAlert({
              id, mode: forMode, title: words.refused,
              text: `${theirs.updated_by || 'Someone'} saved the shared layout at ${dateTimeMs(theirs.updated_at)}, after this map was read, and their layout is shown. ${words.conflict}`,
            })
          } else if (e instanceof ApiError && e.status >= 400 && e.status < 500) {
            const held = server.current[forMode]!
            setShared((current) => ({ ...current, [forMode]: held }))
            setLayoutAlert({ id, mode: forMode, title: words.refused, text: `The controller refused it: ${e.message} The map shows the shared layout as saved.` })
          } else {
            const why = `The controller did not confirm it (${e instanceof Error ? e.message : String(e)}).`
            setLayoutAlert({ id, mode: forMode, title: words.unconfirmed, text: `${why} Checking the shared layout…` })
            void rereadLayout(forMode, job.site).then((answered) => setLayoutAlert((current) => current?.id !== id ? current : {
              ...current,
              text: answered
                ? `${why} The map shows the shared layout as the controller has it now; check it, then ${words.retry}.`
                : `${why} The shared layout could not be read again either, so the map shows the last layout the controller confirmed. Select Refresh to read it again.`,
              onRead: answered ? undefined : `${why} The map shows the shared layout as the controller has it now; check it, then ${words.retry}.`,
            }))
          }
        }
      }
    } finally {
      saving.current = false
    }
  }, [announce, cancelDrag, finishBrowserLayout, rereadLayout, setImporting])

  // Draw the browser's arrangement at once and save it as the shared layout: quietly onto a layout nobody has saved,
  // or as the reader's choice to replace one.
  const moveBrowserLayout = useCallback((forMode: Mode, browser: BrowserLayout, kind: 'import' | 'replace') => {
    const held = server.current[forMode]
    if (!held) return
    setLayoutAlert(null)
    setImporting(forMode, true)
    setShared((current) => ({ ...current, [forMode]: { ...(current[forMode] ?? held), positions: browser.positions } }))
    queued.current[forMode] = { kind, positions: browser.positions, browser, site: siteRef.current, base: held.revision }
    void flushLayout()
  }, [flushLayout, setImporting])

  // Other people's saves appear with the map's own refresh; never in the middle of a drag, a save or a move-over.
  const refreshLayout = useCallback(async () => {
    const forMode = modeRef.current
    const forSite = siteRef.current
    try {
      const layout = await api.topologyLayout(forMode)
      if (forSite !== siteRef.current) return
      setLayoutReadError('')
      setLayoutAlert((current) => current?.mode === forMode && current.onRead ? { ...current, text: current.onRead, onRead: undefined } : current)
      if (saving.current || queued.current[forMode] || nodeDrag.current || importingRef.current[forMode]) return
      const first = !server.current[forMode]
      if (adoptLayout(forMode, layout) && !first) {
        announce(forMode, `${layout.updated_by || 'Someone'} changed the shared layout at ${dateTimeMs(layout.updated_at)}; the map shows it now.`)
      }
    } catch {
      // The map keeps the layout it has; the next refresh reads again.
    }
  }, [adoptLayout, announce])

  // Another account: nothing of the last one carries over, and its answers are ignored.
  useEffect(() => {
    siteRef.current = site
    server.current = {}
    queued.current = {}
    importingRef.current = {}
    setImportingState({})
    setShared({})
    setBrowserLayout({})
    setLayoutAlert(null)
  }, [site])

  useEffect(() => {
    cancelDrag()
    setArranging(false)
    setLayoutNodeID('')
    setLayoutMessage('')
    setLayoutReadError('')
    const browser = readBrowserLayout(userKey, mode)
    setBrowserLayout((current) => {
      const next = { ...current }
      if (browser) next[mode] = browser
      else delete next[mode]
      return next
    })
    let live = true
    api.topologyLayout(mode).then((layout) => {
      if (!live) return
      adoptLayout(mode, layout)
      // A browser's arrangement is never made the shared one unasked: the notice offers it. Its key never named the
      // controller, so it may have been made for another one served at this address.
    }, (e: unknown) => {
      if (live) setLayoutReadError(e instanceof Error ? e.message : String(e))
    })
    return () => { live = false }
  }, [site, userKey, mode, adoptLayout, cancelDrag])

  // Each response is bound to the request that started it: a refresh begun before a mode or range change, or before a
  // newer refresh, is dropped. `force` replaces a refresh in flight, so a map read after a pin change is drawn from a
  // request started after it, never from one begun before. Resolves with that snapshot once it is shown, else null.
  const load = useCallback(async (force = false): Promise<TopologySnapshot | null> => {
    if (activeRequest.current) {
      if (!force) return null
      activeRequest.current.abort()
      activeRequest.current = null
    }
    const controller = new AbortController()
    activeRequest.current = controller
    const request = ++generation.current
    setLoadingQuery(query)
    try {
      const to = mode === 'history' && historyRange.kind === 'custom'
        ? historyRange.to
        : Date.now()
      const from = mode === 'history'
        ? historyRange.kind === 'custom'
          ? historyRange.from
          : to - historyRange.hours * hourMillis
        : to
      const response = mode === 'current'
        ? await api.topology(undefined, controller.signal)
        : await api.topologyHistory(from, to, controller.signal)
      if (request !== generation.current) return null
      const next = normalizeTopologySnapshot(response)
      const loadedFrom = mode === 'current' ? next.at : from
      setLoaded({ query, data: next, from: loadedFrom, to, receivedAt: Date.now(), receivedMono: performance.now() / 1000 })
      if (mode === 'history') setHistoryAt(Math.max(loadedFrom, to - 1))
      setFailure(null)
      return next
    } catch (e) {
      if (request !== generation.current) return null
      setFailure({ query, message: e instanceof Error ? e.message : String(e) })
      return null
    } finally {
      if (activeRequest.current === controller) activeRequest.current = null
      if (request === generation.current) setLoadingQuery(null)
    }
  }, [historyRange, mode, query])

  // A client's signal is a live reading: it labels current links only.
  const loadClients = useCallback(async () => {
    const request = ++clientGeneration.current
    try {
      const page = await api.clients({ limit: CLIENT_LIMIT })
      if (request !== clientGeneration.current) return
      setClientList(page.clients ?? [])
      setClientsCut((page.total ?? 0) > (page.clients ?? []).length)
      setClientsFailed(false)
    } catch {
      // A reading that cannot be refreshed is no longer current: drop it rather than show it as live.
      if (request === clientGeneration.current) { setClientList([]); setClientsCut(false); setClientsFailed(true) }
    }
  }, [])

  useEffect(() => {
    void load()
    if (mode === 'current') void loadClients()
    const timer = mode === 'current'
      ? window.setInterval(() => {
        void load()
        void loadClients()
        void refreshLayout()
      }, REFRESH_MS)
      : undefined
    return () => {
      window.clearInterval(timer)
      generation.current++
      clientGeneration.current++
      activeRequest.current?.abort()
      activeRequest.current = null
    }
  }, [load, loadClients, refreshLayout, mode])

  useEffect(() => {
    const timer = window.setInterval(() => { setNow(Date.now()); setMono(performance.now() / 1000) }, 15_000)
    return () => window.clearInterval(timer)
  }, [])

  const data = loaded?.query === query ? loaded.data : null
  const bounds = loaded?.query === query ? loaded : null
  const error = failure?.query === query ? failure.message : ''
  const loading = loadingQuery === query
  const stale = mode === 'current' && bounds != null && now - bounds.receivedAt > 2 * REFRESH_MS

  const selectHistoryRange = (value: HistoryPreset) => {
    setRangeChoice(value)
    setCustomRangeError('')
    if (value !== 'custom') {
      setHistoryRange({ kind: 'preset', hours: Number(value) })
      return
    }
    if (!customFrom || !customTo) {
      const to = bounds?.to ?? Date.now()
      const from = bounds?.from ?? to - 24 * hourMillis
      setCustomFrom(datetimeLocalValue(from))
      setCustomTo(datetimeLocalValue(to))
    }
  }

  const applyCustomRange = () => {
    const from = new Date(customFrom).getTime()
    const to = new Date(customTo).getTime()
    if (!Number.isFinite(from) || !Number.isFinite(to)) {
      setCustomRangeError('Enter both the start and end of the custom range.')
      return
    }
    if (to <= from) {
      setCustomRangeError('Custom range must start before it ends.')
      return
    }
    if (to - from > maxHistoryMillis) {
      setCustomRangeError('Custom topology history cannot exceed 31 days.')
      return
    }
    setCustomRangeError('')
    setHistoryRange({ kind: 'custom', from, to })
  }

  const intervalEdges = useMemo(
    () => mode === 'history' && data ? topologyEdgesAt(data.edges, historyAt) : (data?.edges ?? []),
    [data, historyAt, mode],
  )
  const vlanOptions = useMemo(
    () => [...new Set(intervalEdges.map(edgeVLAN))].sort((a, b) => a.localeCompare(b, undefined, { numeric: true })),
    [intervalEdges],
  )
  useEffect(() => {
    if (data && vlan !== 'all' && !vlanOptions.includes(vlan)) setVLAN('all')
  }, [data, vlan, vlanOptions])
  const knownVLANs = vlanOptions.filter((value) => value !== 'unknown')
  const unknownVLANCount = intervalEdges.filter((edge) => edgeVLAN(edge) === 'unknown').length
  const visible = useCallback((edge: TopologyEdge) => vlan === 'all' || edgeVLAN(edge) === vlan, [vlan])

  // A client the controller has recorded but no router currently places is not on the map, yet it may be pinned
  // (Clients → "Show on topology map"). Opened by the address, it is looked up by MAC and joins the lookups only:
  // it is never drawn, and the drawing keeps placing nothing for it.
  const [recorded, setRecorded] = useState<{ id: string; node: TopologyNode | null; failed?: string } | null>(null)
  const recordedID = mode === 'current' && open.startsWith('client:') && data && !data.nodes.some((node) => node.id === open) ? open : ''
  useEffect(() => {
    if (!recordedID || recorded?.id === recordedID) return
    let stale = false
    const mac = recordedID.slice('client:'.length)
    api.clients({ mac, all: true }).then((page) => {
      if (stale) return
      const client = (page.clients ?? []).find((item) => item.mac.toLowerCase() === mac)
      setRecorded({ id: recordedID, node: client ? { id: recordedID, kind: 'client', name: client.name || mac, mac, synthetic: false } : null })
    }, (e: unknown) => {
      // A failed lookup is not an answer: the address stays, and the reader can look again.
      if (!stale) setRecorded({ id: recordedID, node: null, failed: e instanceof Error ? e.message : String(e) })
    })
    return () => { stale = true }
  }, [recordedID, recorded])
  const nodeByID = useMemo(() => {
    const byID = new Map((data?.nodes ?? []).map((node) => [node.id, node]))
    if (recordedID && recorded?.id === recordedID && recorded.node) byID.set(recordedID, recorded.node)
    return byID
  }, [data, recordedID, recorded])
  // Pins exist on the current map only: history shows what routers reported, never an operator's statement.
  const pins = useMemo(() => mode === 'current' ? data?.pins ?? [] : [], [data, mode])
  const pinByChild = useMemo(() => new Map(pins.map((pin) => [pin.child_id, pin])), [pins])
  const contradictedPins = useMemo(() => pins.filter((pin) => pin.state === 'contradicted'), [pins])
  const disputedEdges = useMemo(() => new Set(contradictedPins.map((pin) => String(pin.edge_id))), [contradictedPins])
  const deviceByID = useMemo(() => new Map(devices.map((device) => [device.id, device])), [devices])
  const clientByMAC = useMemo(() => new Map(clientList.map((client) => [client.mac.toLowerCase(), client])), [clientList])
  // Filtering hides evidence; it does not move a node or turn a placed node into an unplaced one.
  const map = useMemo(
    () => buildTopologyMap(data?.nodes ?? [], intervalEdges, { showClients, expanded }),
    [data, intervalEdges, showClients, expanded],
  )
  const mapRef = useRef<TopologyMap>(map)
  mapRef.current = map
  const clientCounts = useMemo(() => {
    const counts = new Map<string, ClientCount>()
    for (const edge of intervalEdges) {
      if (nodeByID.get(edge.child_id)?.kind !== 'client') continue
      const count = counts.get(edge.parent_id) ?? { observed: 0, pinned: 0 }
      if (edge.confidence === 'pinned') count.pinned++
      else count.observed++
      counts.set(edge.parent_id, count)
    }
    return counts
  }, [intervalEdges, nodeByID])
  const subjectOf = useCallback((node: TopologyNode, glyphSize = 16) => describeNode(
    node, node.device_id != null ? deviceByID.get(node.device_id) : undefined, clientCounts.get(node.id), glyphSize,
  ), [clientCounts, deviceByID])
  const noSignalWhy = clientsFailed
    ? 'Signal could not be refreshed: the client list failed to load.'
    : clientsCut
    ? `This site has more than ${decimal(CLIENT_LIMIT)} clients; signal is read for the first ${decimal(CLIENT_LIMIT)} only.`
    : 'No managed access point reports a signal for this client.'
  // A signal is measured by the access point the client is associated with. A pinned client's drawn link is the
  // operator's statement, so no reading is put beside it, even when it agrees: the reading was not made on the pin.
  const signalOf = useCallback((node: TopologyNode | undefined) => {
    if (mode !== 'current' || node?.kind !== 'client' || !node.mac || pinByChild.has(node.id)) return undefined
    return clientByMAC.get(node.mac.toLowerCase())?.signal
  }, [clientByMAC, mode, pinByChild])
  const lastKnown = useMemo(() => {
    const latest = new Map<string, TopologyEdge>()
    if (mode !== 'current') return latest
    for (const edge of data?.last_known_edges ?? []) {
      const seen = latest.get(edge.child_id)
      if (!seen || (edge.valid_to ?? edge.last_seen ?? 0) > (seen.valid_to ?? seen.last_seen ?? 0)) latest.set(edge.child_id, edge)
    }
    return latest
  }, [data, mode])

  // ---- the arrangement ----

  const positions = useMemo(() => shared[mode]?.positions ?? {}, [shared, mode])
  // Arranging needs the controller's layout for this mode, and waits while a browser's arrangement is moved onto it.
  const arrangeReady = canEdit && shared[mode] != null && !importing[mode]
  // A move-over starting, or the layout going away, ends arranging: no move is built on a layout being replaced.
  useEffect(() => {
    if (arrangeReady) return
    setArranging(false)
    cancelDrag()
  }, [arrangeReady, cancelDrag])
  const layout = useMemo(() => {
    const result = new Map(map.positions)
    const moved = new Set<string>()
    for (const id of result.keys()) {
      const position = previewPosition?.key === layoutScope && previewPosition.id === id ? previewPosition.position : positions[id]
      if (!position) continue
      result.set(id, constrainTopologyPosition(position))
      moved.add(id)
    }
    let width = map.width
    let height = map.height
    for (const position of result.values()) {
      width = Math.max(width, position.x + NODE_W / 2 + MAP_MARGIN)
      height = Math.max(height, position.y + NODE_H / 2 + MAP_MARGIN)
    }
    return { positions: result, moved, width, height }
  }, [map, positions, previewPosition, layoutScope])
  const mapNodeIDs = map.order
  const editableNode = mapNodeIDs.find((id) => id === layoutNodeID) ?? mapNodeIDs[0]

  const savePositions = (next: SavedPositions, kind: 'move' | 'reset', base = shared[mode]?.revision) => {
    if (!arrangeReady || !server.current[mode] || base == null) return
    if (kind === 'move') setLayoutAlert(null)
    setShared((current) => current[mode] ? { ...current, [mode]: { ...current[mode]!, positions: next } } : current)
    queued.current[mode] = { kind, positions: next, site: siteRef.current, base }
    void flushLayout()
  }

  // The arrangement this browser kept: moved onto a never-saved layout without asking, or, onto a saved one, as the
  // reader's choice to replace it for everyone.
  const kept = browserLayout[mode]
  const applyBrowserLayout = () => {
    if (!kept || !canEdit || !server.current[mode]) return
    moveBrowserLayout(mode, kept, server.current[mode]!.revision > 0 ? 'replace' : 'import')
  }
  const discardBrowserLayout = () => {
    if (!kept) return
    const result = removeBrowserLayout(kept, true)
    setBrowserLayout((current) => {
      const next = { ...current }
      delete next[mode]
      return next
    })
    setLayoutMessage(result === 'removed'
      ? "This browser's earlier arrangement was removed. The shared layout is unchanged."
      : result === 'kept-changed'
      ? "This browser's earlier arrangement changed in another tab, so it was kept. The shared layout is unchanged."
      : "This browser's earlier arrangement could not be removed from its storage. The shared layout is unchanged.")
  }

  const saveNodePosition = (id: string, position: Position, base?: number) => {
    if (!map.positions.has(id)) return
    // Only the moved node changes: positions of nodes this view does not show (another history range, a collapsed
    // group, clients turned off, a truncated response) are other people's arrangement too, and stay.
    savePositions({ ...positions, [id]: constrainTopologyPosition(position) }, 'move', base)
  }

  const moveNode = (id: string, dx: number, dy: number) => {
    const position = layout.positions.get(id)
    if (position) saveNodePosition(id, { x: position.x + dx, y: position.y + dy })
  }

  const startNodeDrag = (event: ReactPointerEvent<HTMLElement>, id: string) => {
    if (!arranging || event.button !== 0) return
    const position = layout.positions.get(id)
    if (!position) return
    event.stopPropagation()
    event.preventDefault()
    event.currentTarget.focus()
    setLayoutNodeID(id)
    nodeDrag.current = { id, pointerID: event.pointerId, x: event.clientX, y: event.clientY, start: position, position, moved: false, key: layoutScope, base: shared[mode]!.revision }
    event.currentTarget.setPointerCapture?.(event.pointerId)
  }

  const moveNodeDrag = (event: ReactPointerEvent<HTMLElement>) => {
    const drag = nodeDrag.current
    if (!drag || drag.pointerID !== event.pointerId || drag.key !== layoutScope) return
    const dx = event.clientX - drag.x
    const dy = event.clientY - drag.y
    if (!drag.moved && Math.hypot(dx, dy) < 4) return
    event.preventDefault()
    drag.moved = true
    drag.position = constrainTopologyPosition({ x: drag.start.x + dx / zoom, y: drag.start.y + dy / zoom })
    setPreviewPosition({ key: layoutScope, id: drag.id, position: drag.position })
  }

  const finishNodeDrag = (event: ReactPointerEvent<HTMLElement>, cancel = false) => {
    const drag = nodeDrag.current
    if (!drag || drag.pointerID !== event.pointerId) return
    nodeDrag.current = null
    setPreviewPosition(null)
    if (event.currentTarget.hasPointerCapture?.(event.pointerId)) event.currentTarget.releasePointerCapture?.(event.pointerId)
    draggedRecently.current = drag.moved
    if (!cancel && drag.moved && drag.key === layoutScope) saveNodePosition(drag.id, drag.position, drag.base)
  }

  // ---- panning and zoom ----

  const startPan = (event: ReactPointerEvent<HTMLDivElement>) => {
    if (event.button !== 0 || (event.target as Element).closest('button, [role="treeitem"], .topology-link-label, .topology-link-hit, input, select')) return
    pan.current = { pointerID: event.pointerId, x: event.clientX, y: event.clientY, left: event.currentTarget.scrollLeft, top: event.currentTarget.scrollTop, moved: false }
    event.currentTarget.setPointerCapture?.(event.pointerId)
    setPanning(true)
  }
  const movePan = (event: ReactPointerEvent<HTMLDivElement>) => {
    const drag = pan.current
    if (!drag || drag.pointerID !== event.pointerId) return
    const x = event.clientX - drag.x
    const y = event.clientY - drag.y
    if (!drag.moved && Math.hypot(x, y) < 4) return
    drag.moved = true
    event.preventDefault()
    event.currentTarget.scrollLeft = drag.left - x
    event.currentTarget.scrollTop = drag.top - y
  }
  const stopPan = (event: ReactPointerEvent<HTMLDivElement>) => {
    if (pan.current?.pointerID !== event.pointerId) return
    if (event.currentTarget.hasPointerCapture?.(event.pointerId)) event.currentTarget.releasePointerCapture?.(event.pointerId)
    pan.current = null
    setPanning(false)
  }

  // A zoom keeps the point at the middle of the viewport where it was.
  const zoomRef = useRef(zoom)
  useLayoutEffect(() => {
    const previous = zoomRef.current
    zoomRef.current = zoom
    const viewport = viewportRef.current
    if (!viewport || previous === zoom) return
    const factor = zoom / previous
    viewport.scrollLeft = (viewport.scrollLeft + viewport.clientWidth / 2) * factor - viewport.clientWidth / 2
    viewport.scrollTop = (viewport.scrollTop + viewport.clientHeight / 2) * factor - viewport.clientHeight / 2
    // A focused node is fitted and revealed again at the new zoom (a node fitted for the old one is the wrong width).
    refitFocused()
  }, [zoom])
  const zoomBy = (factor: number) => setZoom((value) => Math.min(ZOOM_MAX, Math.max(ZOOM_MIN, Math.round(value * factor * 100) / 100)))
  const fitScale = () => {
    const viewport = viewportRef.current
    if (!viewport || viewport.clientWidth === 0) return 1
    // The world's padding keeps the drawing clear of the "Not currently placed" handle above and the legend and
    // zoom controls below; a fitted drawing fits between them.
    const world = viewport.querySelector<HTMLElement>('.topology-world')
    const style = world ? getComputedStyle(world) : null
    const pad = style ? parseFloat(style.paddingTop) + parseFloat(style.paddingBottom) : 0
    return Math.min(1, (viewport.clientWidth - 16) / drawnWidth, (viewport.clientHeight - 16 - pad) / drawnHeight)
  }
  const fit = () => setZoom(Math.max(ZOOM_MIN, Math.round(fitScale() * 100) / 100))

  // The first drawing of a request opens at full size where it fits, smaller
  // (not below 80%, so its 12 px labels stay readable) where it does not, with
  // the first device under the root in view. Fit shows the whole drawing on request.
  const fitted = useRef('')
  const pendingScroll = useRef<{ x: number; scale: number } | null>(null)
  const hasMap = view === 'map' && map.order.length > 0
  useLayoutEffect(() => {
    if (!hasMap || fitted.current === query) return
    const viewport = viewportRef.current
    if (!viewport) return
    fitted.current = query
    const scale = Math.max(0.8, Math.round(fitScale() * 100) / 100)
    const root = map.nodes.get(map.roots[0])
    const focus = root?.node?.synthetic && root.children[0] ? root.children[0] : map.roots[0]
    const position = layout.positions.get(focus)
    // Scrolled once the drawing has its new size, in the layout effect after this render.
    pendingScroll.current = position ? { x: position.x * scale, scale } : null
    zoomRef.current = scale
    setZoom(scale)
  })
  useLayoutEffect(() => {
    const viewport = viewportRef.current
    const pending = pendingScroll.current
    if (!viewport || !pending || pending.scale !== zoom) return
    pendingScroll.current = null
    // The drawing is centred inside a wider world when it is narrower than the canvas.
    const sizer = viewport.querySelector<HTMLElement>('.topology-sizer')
    const offset = sizer ? sizer.offsetLeft : 0
    viewport.scrollLeft = Math.max(0, offset + pending.x - viewport.clientWidth / 2)
  })

  // ---- the open subject ----

  const openLinkID = open.startsWith('link:') && open.length > 5 ? open.slice(5) : null
  const openEdge = openLinkID == null ? undefined
    : (mode === 'history' ? data?.edges : intervalEdges)?.find((edge) => String(edge.id) === openLinkID)
  // `pin:<node>`: where a node connects, on its own. A device's own panel watches it (focused polling); this one reads
  // nothing from a router, so a device no router places can be pinned without touching one.
  const openPinID = open.startsWith('pin:') && open.length > 4 ? open.slice(4) : null
  const openPinNode = openPinID != null && mode === 'current' ? nodeByID.get(openPinID) : undefined
  const openNode = openLinkID == null && openPinID == null && open ? nodeByID.get(open) : undefined
  // `tunnel:<id>`: a WireGuard peer of one router (Phase 34), on the current map only.
  const tunnels = useMemo(() => (mode === 'current' ? data?.tunnels ?? [] : []), [data, mode])
  const openTunnelID = open.startsWith('tunnel:') && open.length > 7 ? open.slice(7) : null
  const openTunnel = openTunnelID == null ? undefined : tunnels.find((tunnel) => tunnel.id === openTunnelID)
  const shown = useRef(open)
  if (open) shown.current = open
  // While the device panel removes a device or runs a router action, it keeps its subject (as on Devices).
  const pinned = useRef(false)
  // The same as state, for the controls that would replace the snapshot (and unmount the panel).
  const [held, setHeld] = useState(false)
  const show = useCallback((target: string) => {
    if (pinned.current) return
    setQuery({ open: target })
    setFocusRequest((n) => n + 1)
  }, [setQuery])
  const close = useCallback(() => setQuery({ open: '' }), [setQuery])
  // The peers of the map mark that opened the tunnel panel (a mark can stand for several); null from the list.
  const [tunnelMark, setTunnelMark] = useState<string[] | null>(null)
  const openTunnelMark = (ids: string[]) => {
    if (arranging) return
    setTunnelMark(ids.length > 1 ? ids : null)
    show(`tunnel:${ids[0]}`)
  }
  const selectedMapID = openEdge ? map.shownAs.get(openEdge.child_id) : (openNode ?? openPinNode) ? map.shownAs.get((openNode ?? openPinNode)!.id) : undefined
  const selectedPath = useMemo(() => new Set(selectedMapID && !openEdge ? pathToRoot(map, selectedMapID) : []), [map, selectedMapID, openEdge])

  // Focus goes back to the subject on the map, else its row in the list, else the page heading.
  const focusSubject = useCallback(() => {
    const page = pageRef.current
    if (!page) return false
    const target = shown.current
    const linkID = target.startsWith('link:') ? target.slice(5) : null
    // A tunnel's panel returns to the row of the list that opens it.
    const tunnelRow = target.startsWith('tunnel:')
      ? Array.from(page.querySelectorAll<HTMLElement>('[data-tunnel-row]')).find((el) => el.dataset.tunnelRow === target.slice(7))
      : undefined
    if (tunnelRow) {
      tunnelRow.focus({ preventScroll: true })
      return true
    }
    // In the rack: back to the link's or the device's row in its lists.
    const rackRow = linkID != null
      ? page.querySelector<HTMLElement>(`[data-rack-link="${CSS.escape(linkID)}"]`)
      : target ? page.querySelector<HTMLElement>(`[data-rack-node="${CSS.escape(target)}"]`) : null
    if (rackRow) {
      rackRow.focus({ preventScroll: true })
      return true
    }
    const current = mapRef.current
    const childID = linkID != null
      ? [...current.nodes.values()].find((node) => node.edges.some((edge) => String(edge.id) === linkID))?.id ?? ''
      : target.startsWith('pin:') ? target.slice(4) : target
    // Opened from an unplaced device's own button: back to it while it is still listed.
    const origin = target.startsWith('pin:')
      ? Array.from(page.querySelectorAll<HTMLElement>('[data-pin-for]')).find((el) => el.dataset.pinFor === childID)
      : undefined
    if (origin) {
      origin.focus({ preventScroll: true })
      return true
    }
    const mapID = current.shownAs.get(childID) ?? childID
    const item = Array.from(page.querySelectorAll<HTMLElement>('[role="treeitem"]')).find((el) => el.dataset.mapId === mapID)
    if (item) {
      setActiveID(mapID)
      item.focus({ preventScroll: true })
      return true
    }
    const row = Array.from(page.querySelectorAll<HTMLElement>('[data-link-row]')).find((el) => el.dataset.linkRow === linkID)?.closest<HTMLElement>('tr[data-row]')
      ?? page.querySelector<HTMLElement>('tr[data-row][tabindex="0"]')
      ?? page.querySelector<HTMLElement>('[role="treeitem"][tabindex="0"]')
    if (row) {
      row.focus({ preventScroll: true })
      return true
    }
    return focusPageHeading()
  }, [])

  // A refresh that no longer holds the open link or node closes its panel and says where
  // focus went, rather than leaving the panel gone, focus on <body> and the link in the URL.
  useEffect(() => {
    if (!open || !data || loading || held || openEdge || openNode || openPinNode || openTunnel) return
    // A recorded client off the map is being looked up: it closes only if the controller holds no such client.
    if (recordedID && (recorded?.id !== recordedID || recorded.failed)) return
    const hadFocus = document.activeElement === document.body || Boolean(document.activeElement?.closest('.property-panel'))
    setQuery({ open: '' })
    if (hadFocus) requestAnimationFrame(() => { focusSubject() })
  }, [open, data, loading, held, openEdge, openNode, openPinNode, openTunnel, recordedID, recorded, setQuery, focusSubject])

  // ---- what is drawn ----

  const links = useMemo(() => {
    const result: MapLink[] = []
    const lanes = new Map<string, number>()
    // The automatic layout never puts a node in a link's way; a hand-arranged one can, and then every link is routed
    // around the nodes, so a line never seems to hang from a node it only passes through.
    const arranged = layout.moved.size > 0
    const placed = [...layout.positions]
    const add = (key: string, parent: MapNode, child: MapNode, edges: TopologyEdge[], comb: boolean, extra = false) => {
      const shownEdges = edges.filter(visible)
      const from = layout.positions.get(parent.id)
      const to = layout.positions.get(child.id)
      if (!shownEdges.length || !from || !to) return
      const lane = lanes.get(child.id) ?? 0
      lanes.set(child.id, lane + 1)
      const spineX = comb && !layout.moved.has(parent.id) && !layout.moved.has(child.id) ? child.spineX : undefined
      const ports = [...new Set(shownEdges.map((edge) => edge.parent_port).filter((port): port is string => Boolean(port)))]
      const single = shownEdges.length === 1 ? shownEdges[0] : undefined
      const signal = single ? signalOf(nodeByID.get(single.child_id)) : undefined
      result.push({
        key, parent: parent.id, child: child.id, edges: shownEdges,
        confidence: weakestConfidence(shownEdges),
        route: topologyLinkRoute(from, to, {
          spineX, lane,
          obstacles: extra || arranged ? placed.filter(([id]) => id !== parent.id && id !== child.id).map(([, position]) => position) : undefined,
        }),
        port: ports.length > 1 ? `${decimal(ports.length)} ports` : ports[0] ?? '',
        wireless: shownEdges.every((edge) => radio(edge.medium)),
        signal: signal == null ? '' : dbm(signal),
        disputed: shownEdges.some((edge) => disputedEdges.has(String(edge.id))),
      })
    }
    for (const id of map.order) {
      const child = map.nodes.get(id)!
      const parent = child.parent ? map.nodes.get(child.parent) : undefined
      if (parent) add(child.kind === 'clients' ? `group:${id}` : `link:${child.edges[0]?.id}`, parent, child, child.edges, child.collapsible === true)
    }
    for (const edge of map.extraEdges) {
      const parent = map.nodes.get(edge.parent_id)
      const child = map.nodes.get(edge.child_id)
      if (parent && child) add(`link:${edge.id}`, parent, child, [edge], false, true)
    }
    return result
  }, [disputedEdges, layout, map, nodeByID, signalOf, visible])
  // A resolved tunnel whose two ends are each drawn as themselves is a dashed route between them, apart from the
  // tree's links: it is a WireGuard peer, not a placement, so it never joins the tree. A client folded into a group
  // is not the group, and an end not on the map has no place to draw to: those tunnels are rows of the list below.
  // The two directions of one tunnel (each router's peer of the other) are one route. A route leaves each end
  // through the gap above its row, so it never crosses a node: ends on one row are joined across that gap; ends on
  // two rows meet on a vertical lane right of every node between them. Its label sits on the route. A router's
  // unresolved peers are one dotted stub ending in a leaf marked "unresolved": there is no far end to draw to.
  const tunnelDrawing = useMemo(() => {
    const drawnAsItself = (id: string) => (map.shownAs.get(id) === id ? layout.positions.get(id) : undefined)
    const pairs = new Map<string, { ids: string[]; ports: string[]; from: Position; to: Position }>()
    const stubs = new Map<string, { ids: string[]; ports: string[]; at: Position }>()
    for (const tunnel of tunnels) {
      const from = drawnAsItself(tunnel.parent_id)
      if (!from) continue
      if (!tunnel.resolved) {
        const stub = stubs.get(tunnel.parent_id) ?? { ids: [], ports: [], at: from }
        stub.ids.push(tunnel.id)
        if (!stub.ports.includes(tunnel.parent_port)) stub.ports.push(tunnel.parent_port)
        stubs.set(tunnel.parent_id, stub)
        continue
      }
      const to = tunnel.child_id === tunnel.parent_id ? undefined : drawnAsItself(tunnel.child_id)
      if (!to) continue
      const key = [tunnel.parent_id, tunnel.child_id].sort().join(' ')
      const pair = pairs.get(key) ?? { ids: [], ports: [], from, to }
      pair.ids.push(tunnel.id)
      if (!pair.ports.includes(tunnel.parent_port)) pair.ports.push(tunnel.parent_port)
      pairs.set(key, pair)
    }
    type Box = { left: number; right: number; top: number; bottom: number }
    const nodeBoxes: Box[] = []
    for (const id of map.order) {
      const at = layout.positions.get(id)
      if (at) nodeBoxes.push({ left: at.x - NODE_W / 2, right: at.x + NODE_W / 2, top: at.y - NODE_H / 2, bottom: at.y + NODE_H / 2 })
    }
    // Each tree label is a box around its centre; a tunnel label's box starts at its point and runs right.
    const boxes: Box[] = links.filter((link) => link.port || link.wireless || link.signal || link.confidence !== 'measured')
      .map((link) => ({ left: link.route.label.x - 60, right: link.route.label.x + 60, top: link.route.label.y - 9, bottom: link.route.label.y + 9 }))
    boxes.push(...nodeBoxes)
    const clear = (x: number, y: number, w: number) => !boxes.some((box) => x < box.right && x + w > box.left && y - 9 < box.bottom && y + 9 > box.top)
    const labelWidth = (text: string) => 8 + 7 * text.length
    // A route leaves a node from its top edge, off the centre where the tree's own link arrives, and runs in the
    // lane just above the row: below the tree's labels (centred about 30 px above a row), above the node. Routes
    // through one gap take the next lane up, three at most.
    const gapLanes = new Map<number, number>()
    const gapAbove = (top: number) => {
      const lane = gapLanes.get(top) ?? 0
      gapLanes.set(top, lane + 1)
      return top - 10 - (lane % 3) * 6
    }
    // A lane, and the node edge it leaves from: above the node unless that lane (and a label on it) would leave the
    // top of the canvas, as on the first row; then below it.
    const laneFor = (at: Position) => {
      const top = at.y - NODE_H / 2
      if (top - 10 - 12 >= 0) return { edge: top, y: gapAbove(top) }
      const bottom = at.y + NODE_H / 2
      return { edge: bottom, y: -gapAbove(-bottom) }
    }
    const exitX = (at: Position) => at.x + NODE_W / 2 - 24
    const R = 8
    // An orthogonal route with rounded corners, through the given points.
    const route = (points: Position[]) => points.map((p, i) => {
      if (i === 0) return `M ${p.x} ${p.y}`
      if (i === points.length - 1) return `L ${p.x} ${p.y}`
      const prev = points[i - 1], next = points[i + 1]
      const r = Math.min(R, Math.hypot(p.x - prev.x, p.y - prev.y) / 2, Math.hypot(next.x - p.x, next.y - p.y) / 2)
      const a = { x: p.x - Math.sign(p.x - prev.x) * r, y: p.y - Math.sign(p.y - prev.y) * r }
      const b = { x: p.x + Math.sign(next.x - p.x) * r, y: p.y + Math.sign(next.y - p.y) * r }
      return `L ${a.x} ${a.y} Q ${p.x} ${p.y}, ${b.x} ${b.y}`
    }).join(' ')
    const arcs: { id: string; ids: string[]; path: string; label: Position; ports: string }[] = []
    const verticalLanes = new Map<number, number>()
    let width = layout.width
    let height = layout.height
    for (const pair of pairs.values()) {
      const ports = pair.ports.join(' · ')
      const labelW = labelWidth(`${ports} tunnel`)
      const from = laneFor(pair.from), to = laneFor(pair.to)
      const fromX = exitX(pair.from), toX = exitX(pair.to)
      let points: Position[]
      let label: Position
      if (Math.abs(pair.from.y - pair.to.y) < NODE_H) {
        const y = from.edge < pair.from.y ? Math.min(from.y, to.y) : Math.max(from.y, to.y)
        points = [{ x: fromX, y: from.edge }, { x: fromX, y }, { x: toX, y }, { x: toX, y: to.edge }]
        // Above the run across the gap, centred, moved along it until it covers nothing.
        const left = Math.min(fromX, toX), span = Math.abs(toX - fromX)
        const starts = Array.from({ length: 9 }, (_, i) => left + span / 2 - labelW / 2 + (i % 2 ? 1 : -1) * Math.ceil(i / 2) * 24)
        label = { x: starts.find((x) => x >= left && x + labelW <= left + span && clear(x, y, labelW)) ?? left + span / 2 - labelW / 2, y }
      } else {
        const top = Math.min(pair.from.y, pair.to.y) - NODE_H / 2, bottom = Math.max(pair.from.y, pair.to.y) + NODE_H / 2
        // Right of every node and every tree label between the two rows, so the lane crosses neither.
        const beside = boxes.filter((box) => box.bottom > top - LEVEL_GAP && box.top < bottom).map((box) => box.right)
        const right = Math.max(pair.from.x, pair.to.x, ...beside)
        const lane = verticalLanes.get(right) ?? 0
        verticalLanes.set(right, lane + 1)
        const x = right + 24 + lane * 20
        const yFrom = from.y, yTo = to.y
        points = [{ x: fromX, y: from.edge }, { x: fromX, y: yFrom }, { x, y: yFrom }, { x, y: yTo }, { x: toX, y: yTo }, { x: toX, y: to.edge }]
        // On the vertical lane, right of the line, from its middle outwards.
        const mid = (yFrom + yTo) / 2, half = Math.abs(yTo - yFrom) / 2 - 10
        const ys = Array.from({ length: 13 }, (_, i) => mid + (i % 2 ? 1 : -1) * Math.ceil(i / 2) * 20).filter((y) => Math.abs(y - mid) <= half)
        label = { x: x + 4, y: ys.find((y) => clear(x + 4, y, labelW)) ?? mid }
      }
      boxes.push({ left: label.x, right: label.x + labelW, top: label.y - 9, bottom: label.y + 9 })
      width = Math.max(width, label.x + labelW + 8, ...points.map((p) => p.x + 8))
      height = Math.max(height, label.y + 14, ...points.map((p) => p.y + 8))
      arcs.push({ id: pair.ids[0], ids: pair.ids, label, ports, path: route(points) })
    }
    const leaves: { id: string; ids: string[]; path: string; label: Position; alignEnd: boolean; text: string }[] = []
    for (const stub of stubs.values()) {
      const text = `${stub.ports.join(' · ')} · ${decimal(stub.ids.length)} unresolved`
      const labelW = labelWidth(text) + 8
      // From the router's top edge near a corner, up into the lane above it, then out to the leaf; left of the
      // router where that is clear, else right, else the same below it.
      const top = stub.at.y - NODE_H / 2, bottom = stub.at.y + NODE_H / 2
      const laneAbove = gapAbove(top), laneBelow = bottom + 10
      const tries = [
        { x0: stub.at.x - NODE_W / 2 + 24, edge: top, y: laneAbove, dir: -1 },
        { x0: stub.at.x + NODE_W / 2 - 40, edge: top, y: laneAbove - 6, dir: 1 },
        { x0: stub.at.x - NODE_W / 2 + 24, edge: bottom, y: laneBelow, dir: -1 },
        { x0: stub.at.x + NODE_W / 2 - 40, edge: bottom, y: laneBelow, dir: 1 },
      ].map((t) => ({ ...t, lx: t.dir < 0 ? t.x0 - 32 - labelW : t.x0 + 32 }))
      const side = tries.find((t) => t.lx >= 4 && t.y - 12 >= 0 && clear(t.lx, t.y, labelW))
        ?? tries.find((t) => t.lx >= 4 && t.y - 12 >= 0) ?? tries[3]
      const label = { x: side.lx, y: side.y }
      boxes.push({ left: label.x, right: label.x + labelW, top: label.y - 9, bottom: label.y + 9 })
      width = Math.max(width, label.x + labelW + 8)
      height = Math.max(height, label.y + 14)
      // The label is placed by the end it shares with the stub, so its real width never parts the two.
      const end = side.dir < 0 ? label.x + labelW : label.x
      leaves.push({ id: stub.ids[0], ids: stub.ids, label: { x: end, y: side.y }, alignEnd: side.dir < 0, text,
        path: route([{ x: side.x0, y: side.edge }, { x: side.x0, y: side.y }, { x: end, y: side.y }]) })
    }
    return { arcs, leaves, width, height }
  }, [layout, links, map, tunnels])
  const tunnelArcs = tunnelDrawing.arcs
  const tunnelLeaves = tunnelDrawing.leaves
  const drawnWidth = tunnelDrawing.width
  const drawnHeight = tunnelDrawing.height
  const highlighted = (link: MapLink) => openEdge
    ? link.edges.length === 1 && link.edges[0].id === openEdge.id
    : selectedPath.has(link.child) && selectedPath.has(link.parent)
  const mapLinkOrder = useMemo(() => links.filter((link) => link.edges.length === 1 && link.key.startsWith('link:')).map((link) => String(link.edges[0].id)), [links])
  const [rackLinkOrder, setRackLinkOrder] = useState<string[]>([])
  // Previous and next follow the order on screen: the table's own, the rack's lists, or the map's tree order.
  const linkOrder = view === 'table' ? tableOrder : view === 'rack' ? rackLinkOrder : mapLinkOrder

  const openLink = (link: MapLink) => {
    if (arranging) return
    const owner = map.nodes.get(link.child)
    if (owner?.kind === 'clients') toggleGroup(owner)
    else show(`link:${link.edges[0].id}`)
  }

  // A group just opened, whose clients are scrolled into view once they are drawn.
  const reveal = useRef<string | null>(null)
  const toggleGroup = (group: MapNode) => {
    const parent = group.parent
    if (!parent) return
    if (!expanded.has(parent)) reveal.current = group.id
    setExpanded((current) => {
      const next = new Set(current)
      if (next.has(parent)) next.delete(parent)
      else next.add(parent)
      return next
    })
  }
  // Scrolls the map by no more than it takes to show these nodes clear of the canvas's edges, of the legend and zoom
  // controls drawn over its foot, and of the closed "Not currently placed" handle drawn over its top, at the zoom the
  // reader chose. False, and nothing scrolled, when they cannot
  // all be shown at once. With `eachAxis` (one node, focused) each axis is scrolled on its own: one the node does not
  // fit (a wide node on a phone at a high zoom) brings in its start, so its name and the focus ring's leading edge show,
  // and the other still clears the legend; true unless the node is not drawn.
  const revealNodes = (ids: string[], eachAxis = false) => {
    const viewport = viewportRef.current
    if (!viewport) return false
    let [minX, minY, maxX, maxY] = [Infinity, Infinity, -Infinity, -Infinity]
    for (const id of ids) {
      const position = layout.positions.get(id)
      if (!position) continue
      minX = Math.min(minX, position.x - NODE_W / 2)
      maxX = Math.max(maxX, position.x + NODE_W / 2)
      minY = Math.min(minY, position.y - NODE_H / 2)
      maxY = Math.max(maxY, position.y + NODE_H / 2)
    }
    if (minX > maxX) return false
    const sizer = viewport.querySelector<HTMLElement>('.topology-sizer')
    const legend = viewport.parentElement?.querySelector<HTMLElement>('.topology-legend')
    const box = viewport.getBoundingClientRect()
    const under = legend ? Math.max(0, box.bottom - legend.getBoundingClientRect().top) : 0
    // Closed, the handle floats over the canvas; open, it is docked beside it and covers nothing.
    const handle = viewport.parentElement?.querySelector<HTMLElement>('.topology-unplaced:not([data-open="true"])')
    const over = handle ? Math.max(0, handle.getBoundingClientRect().bottom - box.top) : 0
    const MARGIN = 16
    const ox = sizer?.offsetLeft ?? 0
    const oy = sizer?.offsetTop ?? 0
    const [left, right] = [ox + minX * zoom - MARGIN, ox + maxX * zoom + MARGIN]
    const [top, bottom] = [oy + minY * zoom - MARGIN - over, oy + maxY * zoom + MARGIN + under]
    const fitsX = right - left <= viewport.clientWidth
    const fitsY = bottom - top <= viewport.clientHeight
    if (!eachAxis && (!fitsX || !fitsY)) return false
    const into = (from: number, to: number, scroll: number, size: number, fits: boolean) =>
      !fits ? Math.max(0, from) : from < scroll ? Math.max(0, from) : to > scroll + size ? to - size : scroll
    viewport.scrollLeft = into(left, right, viewport.scrollLeft, viewport.clientWidth, fitsX)
    viewport.scrollTop = into(top, bottom, viewport.scrollTop, viewport.clientHeight, fitsY)
    if (eachAxis) setFitNode(fitsX ? null : { id: ids[0], zoom, width: Math.max(44, (viewport.clientWidth - 2 * MARGIN) / zoom) })
    return true
  }
  // The focused node of the tree, fitted and revealed again: after a zoom, a resize of the canvas, or focus arriving
  // from the keyboard (Tab) rather than by the arrow keys, which reveal it themselves.
  const refitFocused = () => {
    const item = document.activeElement
    const id = item instanceof HTMLElement && item.getAttribute('role') === 'treeitem' && pageRef.current?.contains(item) ? item.dataset.mapId : undefined
    if (id) revealNodes([id], true)
  }
  const refitRef = useRef(refitFocused)
  refitRef.current = refitFocused
  useEffect(() => {
    const viewport = viewportRef.current
    if (!hasMap || !viewport || typeof ResizeObserver === 'undefined') return
    const observer = new ResizeObserver(() => refitRef.current())
    observer.observe(viewport)
    return () => observer.disconnect()
  }, [hasMap])
  // The opened group and its clients are scrolled into view: a new branch drawn off the edge, or under the legend,
  // would otherwise go unseen. A branch too big for the canvas brings the group itself into view, so the focus
  // ring stays in sight; the reader arrows on from there. Focus stays where it is.
  useLayoutEffect(() => {
    const id = reveal.current
    const group = id ? map.nodes.get(id) : undefined
    if (!id || !group?.children.length) return
    reveal.current = null
    if (!revealNodes([id, ...group.children])) revealNodes([id], true)
  }, [map, layout, zoom])

  // ---- the keyboard model of the tree (4.6) ----

  const active = map.nodes.has(activeID) ? activeID : (map.order[0] ?? '')
  const siblingsOf = (id: string) => {
    const node = map.nodes.get(id)
    return node?.parent ? map.nodes.get(node.parent)!.children : map.roots
  }
  // The node focused by the keyboard is brought clear of the legend too, not only inside the canvas.
  const focusItem = (id: string | undefined) => {
    if (!id) return
    setActiveID(id)
    requestAnimationFrame(() => {
      const item = Array.from(pageRef.current?.querySelectorAll<HTMLElement>('[role="treeitem"]') ?? []).find((el) => el.dataset.mapId === id)
      if (!item) return
      item.focus({ preventScroll: true })
      if (!revealNodes([id], true)) item.scrollIntoView({ block: 'nearest', inline: 'nearest' })
    })
  }
  const activate = (id: string) => {
    const node = map.nodes.get(id)
    if (!node) return
    if (node.kind === 'clients') toggleGroup(node)
    else if (node.node) show(node.node.id)
  }
  const onItemKey = (event: ReactKeyboardEvent<HTMLElement>, id: string) => {
    if (arranging) {
      const directions: Record<string, [number, number]> = { ArrowLeft: [-1, 0], ArrowRight: [1, 0], ArrowUp: [0, -1], ArrowDown: [0, 1] }
      const direction = directions[event.key]
      if (direction) {
        event.preventDefault()
        setLayoutNodeID(id)
        const step = event.shiftKey ? 6 : 24
        moveNode(id, direction[0] * step, direction[1] * step)
      } else if (event.key === 'Escape') {
        event.preventDefault()
        nodeDrag.current = null
        setPreviewPosition(null)
      }
      return
    }
    const node = map.nodes.get(id)!
    const siblings = siblingsOf(id)
    const at = siblings.indexOf(id)
    switch (event.key) {
      case 'ArrowDown': focusItem(siblings[at + 1]); break
      case 'ArrowUp': focusItem(siblings[at - 1]); break
      case 'ArrowLeft':
        if (node.kind === 'clients' && node.children.length) toggleGroup(node)
        else focusItem(node.parent ?? undefined)
        break
      case 'ArrowRight':
        if (node.kind === 'clients' && !node.children.length) toggleGroup(node)
        else focusItem(node.children[0])
        break
      case 'Home': focusItem(siblings[0]); break
      case 'End': focusItem(siblings[siblings.length - 1]); break
      case 'Enter':
      case ' ':
        activate(id)
        break
      case '+':
      case '=':
        zoomBy(ZOOM_STEP)
        break
      case '-':
      case '−':
        zoomBy(1 / ZOOM_STEP)
        break
      case '0':
        fit()
        break
      case 'Escape':
        if (!open) return
        close()
        break
      default:
        return
    }
    event.preventDefault()
  }

  const capabilityDeviceCount = mode === 'current' && data ? topologyCapabilityDeviceCount(data.gaps) : 0
  const lldpDeviceCount = mode === 'current' && data ? lldpCapabilityDeviceCount(data.gaps) : 0
  const coverageIncomplete = data != null && (!data.complete || data.gaps.length > 0)
  const coverageNote = data && data.gaps.length > 0 ? `${plural(data.gaps.length, 'source')} not observed` : 'Coverage incomplete'
  const unplaced = data ? map.unplaced : []

  /**
   * The parent port's speed as the ports view reads it, for the current map: the speed (with "half duplex" for a
   * half-duplex link) or "unknown" with why, under the ports view's freshness rule; null when the controller does not
   * read that port, so the map says nothing rather than "unknown" on every link of a router without a Ports view.
   */
  const portSpeedOf = (edges: TopologyEdge[], port: string): { text: string; short: string; why?: string } | null => {
    if (mode !== 'current' || !bounds || !port) return null
    const speed = edges.find((edge) => edge.parent_port === port && edge.parent_port_speed)?.parent_port_speed
    if (!speed) return null
    const unknown = (why: string) => ({ text: 'unknown', short: 'unknown', why })
    if (speed.fresh_for_seconds == null || mono - bounds.receivedMono > speed.fresh_for_seconds) {
      // A reading that was fresh says only that it is too old; one already unknown keeps its own reason.
      const old = 'The port\u2019s last reading is too old to rely on.'
      return unknown(speed.mbps != null || !speed.reason ? old : speed.reason)
    }
    if (speed.mbps == null) return unknown(speed.reason || 'The router did not report this port\u2019s speed.')
    const half = speed.duplex === 'half'
    return {
      text: `${linkSpeed(speed.mbps)}${half ? ' half duplex' : ''}`, short: `${linkSpeed(speed.mbps)}${half ? ' half' : ''}`,
      why: speed.duplex ? undefined : speed.reason,
    }
  }

  const linkLabelOf = (link: MapLink) => {
    // An open group's clients hang from the group in the drawing, but their link is to the group's parent.
    let parent = map.nodes.get(link.parent)
    if (parent?.kind === 'clients' && parent.parent) parent = map.nodes.get(parent.parent)
    const name = parent?.node ? subjectOf(parent.node).name : ''
    const speed = portSpeedOf(link.edges, link.port)
    return [
      `linked to ${name}`, link.port && `on ${link.port}`, speed && (speed.text === 'unknown' ? 'speed unknown' : `at ${speed.text}`),
      confidenceWords[link.confidence].toLowerCase(),
      link.disputed && 'disputed by what the routers report',
    ].filter(Boolean).join(', ')
  }

  const stage = () => {
    if (!data) {
      if (error) {
        return (
          <div className="topology-state" role="alert">
            <span className="topology-dot" data-tone="critical" aria-hidden="true" />
            <span>{error} — no graph is available for this request.</span>
            <button type="button" className="topology-text-button" onClick={() => void load()}>Retry</button>
          </div>
        )
      }
      return (
        <div className="topology-skeleton">
          <span role="status" className="dg-sr-only">Loading topology…</span>
          <div className="topology-skeleton-tree" aria-hidden="true">
            <span /><span /><span />
          </div>
          <div className="topology-still-loading" aria-hidden="true">Still loading…</div>
        </div>
      )
    }
    // The rack is reachable with an empty map: a saved rack whose last device was removed can still be seen and edited.
    if (view === 'rack') {
      if (mode !== 'current') return null
      return (
        <TopologyRack
          nodes={data.nodes}
          edges={intervalEdges}
          disputed={disputedEdges}
          nameOf={nameOf}
          canEdit={canEdit}
          editReason={editAccess.reason}
          openLinkID={openLinkID}
          reloadKey={rackReload}
          snapshotAt={data.at}
          onShowLink={(id) => show(`link:${id}`)}
          onShowNode={show}
          onLinkOrder={setRackLinkOrder}
        />
      )
    }
    if (data.nodes.length === 0) {
      return (
        <div className="topology-state">
          {data.complete ? 'No devices adopted yet.' : 'Topology is unknown until at least one source can be observed.'}
        </div>
      )
    }
    const unplacedList = unplaced.length > 0 ? (
      <div className="topology-unplaced" data-open={unplacedOpen || undefined}>
        <button type="button" className="topology-unplaced-handle" aria-expanded={unplacedOpen} aria-controls={unplacedID}
          onClick={() => setUnplacedOpen((value) => !value)}>
          <span>Not currently placed</span>
          <span className="topology-count">{decimal(unplaced.length)}</span>
          <svg width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" aria-hidden="true" focusable="false">
            <path d={unplacedOpen ? 'm4 10 4-4 4 4' : 'm4 6 4 4 4-4'} />
          </svg>
        </button>
        {unplacedOpen && (
          <ul id={unplacedID} className="topology-unplaced-list" aria-label="Not currently placed">
            {unplaced.map((node) => {
              const subject = subjectOf(node)
              const last = lastKnown.get(node.id)
              const parent = last ? nodeByID.get(last.parent_id) : undefined
              return (
                <li key={node.id} className="topology-unplaced-row">
                  <button type="button" className="topology-unplaced-item" onClick={() => show(node.id)}>
                    <span className="topology-node-glyph">{subject.glyph}</span>
                    <span className="topology-node-text">
                      <span className="topology-node-name">{subject.name}</span>
                      {(subject.paused || subject.offline) && (
                        <span className="ui-status topology-table-state" data-tone={subject.paused ? 'paused' : 'critical'}>
                          <span className="ui-status-word">{subject.paused ? 'paused' : 'offline'}</span>
                        </span>
                      )}
                      <span className="topology-node-line">
                        {last
                          ? `last on ${[parent ? subjectOf(parent).name : '', last.parent_port].filter(Boolean).join(' ')}, ${age(Math.floor((last.valid_to ?? last.last_seen ?? 0) / 1000), now)}`
                          : mode === 'current' ? 'No current link evidence' : 'No link at the selected time'}
                      </span>
                    </span>
                    <SubjectMark subject={subject} />
                  </button>
                  {/* A client's own panel already holds the pin form and reads nothing from a router. */}
                  {mode === 'current' && node.kind === 'device' && (
                    <button type="button" className="topology-tool topology-unplaced-pin" data-pin-for={node.id}
                      aria-label={`${canEdit ? 'Pin' : 'View connection of'} ${subject.name}`}
                      onClick={() => show(`pin:${node.id}`)}>{canEdit ? 'Pin' : 'View connection'}</button>
                  )}
                </li>
              )
            })}
          </ul>
        )}
      </div>
    ) : null
    if (view === 'table') {
      return (
        <>
        <TopologyTable
          mode={mode}
          nodes={data.nodes}
          edges={mode === 'history' ? data.edges : intervalEdges}
          map={map}
          visible={visible}
          showClients={showClients}
          subjectOf={subjectOf}
          signalOf={signalOf}
          complete={data.complete}
          openLinkID={openLinkID}
          docked={panelMode === 'docked'}
          onOpen={(id) => show(`link:${id}`)}
          onFollow={(id) => { if (!pinned.current) setQuery({ open: `link:${id}` }) }}
          onClose={close}
          onOrder={setTableOrder}
          disputed={disputedEdges}
          portSpeedOf={(edge) => portSpeedOf([edge], edge.parent_port ?? '')}
        />
        {/* The table has no "Not currently placed" column, so the list follows it. */}
        {unplacedList}
        </>
      )
    }
    return (
      <div className="topology-stage" data-unplaced={unplaced.length > 0 ? (unplacedOpen ? 'open' : 'closed') : undefined}>

        {unplacedList}
        <div
          ref={viewportRef}
          className="topology-viewport"
          data-panning={panning || undefined}
          data-arranging={arranging || undefined}
          onPointerDown={startPan}
          onPointerMove={movePan}
          onPointerUp={stopPan}
          onPointerCancel={stopPan}
        >
          {map.order.length === 0 ? (
            <div className="topology-state">
              {mode === 'current' ? 'No links were observed; every node is listed under Not currently placed.' : 'No links at the selected time.'}
            </div>
          ) : (
            <div className="topology-world">
            <div className="topology-sizer" style={{ width: drawnWidth * zoom, height: drawnHeight * zoom }}>
              <div className="topology-plane" style={{ width: drawnWidth, height: drawnHeight, transform: `scale(${zoom})` }}>
                <svg className="topology-links" width={drawnWidth} height={drawnHeight} aria-hidden="true" focusable="false" style={{ '--zoom': zoom } as CSSProperties}>
                  {links.map((link) => (
                    <g key={link.key} className="topology-link" data-confidence={link.confidence} data-disputed={link.disputed || undefined} data-highlighted={highlighted(link) || undefined}
                      data-edges={link.edges.map((edge) => edge.id).join(' ')}>
                      <path className="topology-link-hit" d={link.route.path} onClick={() => openLink(link)} />
                      <path className="topology-link-line" d={link.route.path} />
                    </g>
                  ))}
                  {tunnelArcs.map((arc) => (
                    <g key={arc.id} className="topology-tunnel" data-highlighted={(openTunnelID != null && arc.ids.includes(openTunnelID)) || undefined}>
                      <path className="topology-link-hit" d={arc.path} onClick={() => openTunnelMark(arc.ids)} />
                      <path className="topology-tunnel-line" d={arc.path} />
                    </g>
                  ))}
                  {tunnelLeaves.map((leaf) => (
                    <g key={leaf.id} className="topology-tunnel" data-resolved="false" data-highlighted={(openTunnelID != null && leaf.ids.includes(openTunnelID)) || undefined}>
                      <path className="topology-link-hit" d={leaf.path} onClick={() => openTunnelMark(leaf.ids)} />
                      <path className="topology-tunnel-line" d={leaf.path} />
                    </g>
                  ))}
                </svg>
                <div className="topology-labels" aria-hidden="true">
                  {tunnelArcs.map((arc) => (
                    <div key={arc.id} className="topology-link-label topology-tunnel-label" data-highlighted={(openTunnelID != null && arc.ids.includes(openTunnelID)) || undefined}
                      style={{ left: arc.label.x, top: arc.label.y }} onClick={() => openTunnelMark(arc.ids)}>
                      <span>{arc.ports}</span><span className="topology-label-inferred">tunnel</span>
                    </div>
                  ))}
                  {tunnelLeaves.map((leaf) => (
                    <div key={leaf.id} className="topology-link-label topology-tunnel-label" data-resolved="false" data-highlighted={(openTunnelID != null && leaf.ids.includes(openTunnelID)) || undefined}
                      data-align={leaf.alignEnd ? 'end' : undefined}
                      style={{ left: leaf.label.x, top: leaf.label.y }} onClick={() => openTunnelMark(leaf.ids)}>
                      {leaf.text}
                    </div>
                  ))}
                  {links.map((link) => (link.port || link.wireless || link.signal || link.confidence !== 'measured') && (
                    <div key={link.key} className="topology-link-label" data-highlighted={highlighted(link) || undefined}
                      style={{ left: link.route.label.x, top: link.route.label.y }} onClick={() => openLink(link)}>
                      {link.wireless && <DeviceGlyph kind="wireless" size={12} />}
                      {link.port && <span>{link.port}</span>}
                      {(() => {
                        const speed = portSpeedOf(link.edges, link.port)
                        return speed && <span className="topology-label-speed">{speed.short}</span>
                      })()}
                      {link.confidence === 'inferred' && <span className="topology-label-inferred">inferred</span>}
                      {link.confidence === 'ambiguous' && <span className="topology-label-ambiguous">?</span>}
                      {link.confidence === 'pinned' && (
                        <span className="topology-label-pinned" data-disputed={link.disputed || undefined}>{link.disputed ? 'pinned, disputed' : 'pinned'}</span>
                      )}
                      {link.signal && <span className="topology-label-signal">{link.signal}</span>}
                    </div>
                  ))}
                </div>
                <div role="tree" aria-label={mode === 'current' ? 'Network map' : `Network map at ${dateTimeMs(historyAt)}`}
                  aria-describedby={arranging ? layoutHelpID : undefined} className="topology-tree"
                  data-keyboard={keyboardNav || undefined}
                  onKeyDown={() => { if (!keyboardNav) setKeyboardNav(true) }}
                  onPointerDownCapture={() => { if (keyboardNav) setKeyboardNav(false) }}>
                  {map.order.map((id) => {
                    const node = map.nodes.get(id)!
                    const position = layout.positions.get(id)
                    if (!position) return null
                    const siblings = siblingsOf(id)
                    const subject: Subject = node.node ? subjectOf(node.node) : {
                      name: plural(node.members.length, 'client'),
                      glyph: <DeviceGlyph kind="client" size={16} />,
                      line: groupMediumLine(node.edges),
                      offline: false,
                      paused: false,
                    }
                    const uplink = links.find((link) => link.child === id && link.parent === node.parent)
                    const selected = id === selectedMapID
                    return (
                      <div
                        key={id}
                        role="treeitem"
                        data-map-id={id}
                        data-kind={node.kind === 'clients' ? 'clients' : node.node?.kind}
                        data-selected={selected || undefined}
                        data-on-path={(selectedPath.has(id) && !selected) || undefined}
                        data-arranging={arranging && editableNode === id ? 'true' : undefined}
                        className="topology-node"
                        tabIndex={id === active ? 0 : -1}
                        aria-level={node.depth + 1}
                        aria-setsize={siblings.length}
                        aria-posinset={siblings.indexOf(id) + 1}
                        aria-expanded={node.kind === 'clients' ? node.children.length > 0 : node.children.length ? true : undefined}
                        aria-selected={selected}
                        aria-label={[
                          arranging ? `Arrange ${subject.name}` : subject.name,
                          subject.line,
                          uplink ? linkLabelOf(uplink) : '',
                        ].filter(Boolean).join(', ')}
                        style={{
                          left: position.x - NODE_W / 2, top: position.y - NODE_H / 2,
                          width: fitNode && fitNode.id === id && fitNode.zoom === zoom ? Math.min(NODE_W, fitNode.width) : undefined,
                        }}
                        onFocus={(event) => {
                          setActiveID(id)
                          let keyboard = false
                          try { keyboard = event.currentTarget.matches(':focus-visible') } catch { keyboard = false }
                          if (keyboard) refitFocused()
                        }}
                        onClick={() => {
                          if (draggedRecently.current) {
                            draggedRecently.current = false
                            return
                          }
                          setActiveID(id)
                          if (arranging) setLayoutNodeID(id)
                          else activate(id)
                        }}
                        onKeyDown={(event) => onItemKey(event, id)}
                        onPointerDown={(event) => startNodeDrag(event, id)}
                        onPointerMove={moveNodeDrag}
                        onPointerUp={(event) => finishNodeDrag(event)}
                        onPointerCancel={(event) => finishNodeDrag(event, true)}
                        onLostPointerCapture={(event) => finishNodeDrag(event, true)}
                      >
                        {/* A group's chevron leads, so it shows wherever the node's start does. */}
                        {node.kind === 'clients' && (
                          <svg className="topology-node-chevron" data-open={node.children.length > 0 || undefined} width="16" height="16" viewBox="0 0 16 16"
                            fill="none" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true" focusable="false">
                            <path d="m6 4 4 4-4 4" />
                          </svg>
                        )}
                        <span className="topology-node-glyph">{subject.glyph}</span>
                        <span className="topology-node-text">
                          <span className="topology-node-name">{subject.name}</span>
                          {/* A space, so the text read out is "name line" and is contained in the label (WCAG 2.5.3). */}
                          {' '}
                          <span className="topology-node-line">{subject.line}</span>
                        </span>
                        <SubjectMark subject={subject} />
                      </div>
                    )
                  })}
                </div>
              </div>
            </div>
            </div>
          )}
        </div>

        {arranging && editableNode && (
          <div className="topology-arrange" role="group" aria-label="Move topology node">
            <label>
              <span>Node to arrange</span>
              <select aria-label="Node to arrange" value={editableNode} onChange={(event) => setLayoutNodeID(event.target.value)}>
                {map.order.map((id) => {
                  const node = map.nodes.get(id)!
                  const name = node.node ? subjectOf(node.node).name : `${plural(node.members.length, 'client')} of ${subjectOf(map.nodes.get(node.parent!)!.node!).name}`
                  return <option key={id} value={id}>{name}</option>
                })}
              </select>
            </label>
            <div className="topology-arrange-buttons">
              <Button aria-label="Move selected node left" onClick={() => moveNode(editableNode, -24, 0)}>←</Button>
              <Button aria-label="Move selected node up" onClick={() => moveNode(editableNode, 0, -24)}>↑</Button>
              <Button aria-label="Move selected node down" onClick={() => moveNode(editableNode, 0, 24)}>↓</Button>
              <Button aria-label="Move selected node right" onClick={() => moveNode(editableNode, 24, 0)}>→</Button>
            </div>
            <span id={layoutHelpID}>
              Drag a node or use its arrow keys; Shift makes a smaller move. The layout is shared: everyone on this site
              sees your moves. Appearance only: no router or link changes.
            </span>
          </div>
        )}

        <div className="topology-foot">
        <div className="topology-legend" role="group" aria-label="Link evidence">
          {(['measured', 'inferred', 'ambiguous', 'pinned'] as const).map((confidence) => <Evidence key={confidence} confidence={confidence} />)}
          <span className="topology-evidence"><DeviceGlyph kind="wireless" size={12} />Wireless</span>
          {tunnels.some((tunnel) => tunnel.resolved) && <span className="topology-evidence"><TunnelSample />WireGuard tunnel, inferred</span>}
          {tunnels.some((tunnel) => !tunnel.resolved) && <span className="topology-evidence"><TunnelSample resolved={false} />Tunnel peer, far end unresolved</span>}
        </div>
        {map.order.length > 0 && (
          <div className="topology-zoom" role="group" aria-label="Zoom">
            <button type="button" className="topology-icon-button" aria-label="Zoom out" onClick={() => zoomBy(1 / ZOOM_STEP)} disabled={zoom <= ZOOM_MIN}>
              <svg width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" aria-hidden="true" focusable="false"><path d="M3.5 8h9" /></svg>
            </button>
            <button type="button" className="topology-icon-button" aria-label="Zoom in" onClick={() => zoomBy(ZOOM_STEP)} disabled={zoom >= ZOOM_MAX}>
              <svg width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" aria-hidden="true" focusable="false"><path d="M3.5 8h9M8 3.5v9" /></svg>
            </button>
            <button type="button" className="topology-icon-button" aria-label="Fit to view" onClick={fit}>
              <svg width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true" focusable="false">
                <path d="M2.5 6V2.5H6M10 2.5h3.5V6M13.5 10v3.5H10M6 13.5H2.5V10" />
              </svg>
            </button>
          </div>
        )}
        </div>
      </div>
    )
  }

  // ---- the property panel ----

  const reportOpen = useContext(OpenPanelContext)
  const nameOf = useCallback((id: string) => {
    const node = nodeByID.get(id)
    return node ? subjectOf(node).name : id
  }, [nodeByID, subjectOf])
  const linkName = (edge: TopologyEdge) => `${nameOf(edge.child_id)} to ${nameOf(edge.parent_id)}`
  const panelEdges = intervalEdges
  const selfNamed = openEdge ? linkName(openEdge) : openTunnel ? tunnelName(openTunnel, nameOf)
    : openNode && openNode.device_id == null ? subjectOf(openNode).name : ''
  useEffect(() => {
    if (!selfNamed) return
    reportOpen({ name: selfNamed, close })
    return () => reportOpen(null)
  }, [selfNamed, close, reportOpen])

  const linkButton = (edge: TopologyEdge, from: string) => {
    const other = edge.child_id === from ? edge.parent_id : edge.child_id
    return (
      <li key={edge.id}>
        <button type="button" className="topology-text-button" onClick={() => show(`link:${edge.id}`)}>
          <LineSample confidence={edge.confidence} />
          <span>{[
            edge.child_id === from ? `To ${nameOf(other)}` : `From ${nameOf(other)}`, edge.parent_port, mediumWords[edge.medium],
            edge.confidence === 'pinned'
              ? disputedEdges.has(String(edge.id)) ? 'pinned by operator; routers report a different connection' : 'pinned by operator'
              : '',
          ].filter(Boolean).join(' · ')}</span>
        </button>
      </li>
    )
  }
  const nodeLinks = (id: string) => {
    const touching = panelEdges.filter((edge) => edge.child_id === id || edge.parent_id === id)
    return (
      <PanelSection title="Links">
        {touching.length > 0
          ? <ul className="topology-panel-list">{touching.map((edge) => linkButton(edge, id))}</ul>
          : <p className="topology-panel-note">{mode === 'current' ? 'No current link evidence.' : 'No link at the selected time.'}</p>}
      </PanelSection>
    )
  }

  // Where a device or client connects, as an operator states it: current map only, never history. A parent must be
  // an adopted device, as the controller requires: a node the inventory no longer holds keeps only its MAC.
  const pinParents = useMemo(() => (data?.nodes ?? [])
    .filter((node) => node.kind === 'device' && !node.synthetic && node.device_id != null
      && deviceByID.get(node.device_id)?.adopted !== false)
    .map((node) => ({ id: node.id, name: subjectOf(node).name }))
    .sort((a, b) => a.name.localeCompare(b.name, undefined, { numeric: true })), [data, deviceByID, subjectOf])
  const pinSection = (childID: string) => {
    const node = nodeByID.get(childID)
    if (mode !== 'current' || !node || (node.kind !== 'device' && node.kind !== 'client')) return null
    return (
      <PinSection
        key={childID}
        childID={childID}
        pin={pinByChild.get(childID)}
        parents={pinParents.filter((parent) => parent.id !== childID)}
        nameOf={nameOf}
        canEdit={canEdit}
        reason={editAccess.reason}
        status={pinStatus?.child === childID ? pinStatus : null}
        onSettle={(change) => settlePin(childID, change)}
      />
    )
  }
  // The placement is announced only from a map read after the change, and only as that map shows it. After a switch
  // to History the change is drawn when Current is next read, and that view's own read is left alone.
  const pinStatusFrom = (childID: string, change: PinChange, snapshot: TopologySnapshot): PinStatus => {
    const now = (snapshot.pins ?? []).find((item) => item.child_id === childID)
    const shown = change.expect
      ? now != null && now.parent_id === change.expect.parent && (now.parent_port ?? '') === change.expect.port
      : now == null
    return { child: childID, text: shown ? change.drawn : `${change.done} The pin was changed again since, by someone else: the map shows it as it is now.` }
  }
  const settlePin = async (childID: string, change: PinChange) => {
    setPinStatus(null)
    const elsewhere = { child: childID, text: `${change.done} The Current map draws it when it is next shown.` }
    if (modeRef.current !== 'current') {
      setPinStatus(elsewhere)
      return
    }
    const snapshot = await load(true)
    if (snapshot) setPinStatus(pinStatusFrom(childID, change, snapshot))
    // A switch to History cancelled the read: not a failure, and nothing to refresh there.
    else if (modeRef.current !== 'current') setPinStatus(elsewhere)
    else setPinStatus({ child: childID, text: `${change.done} This view still shows the earlier placement: the map could not be read again.`, retry: change })
  }
  // A later Current map (the periodic refresh, the toolbar's Refresh) settles a change whose own read failed.
  const currentSnapshot = mode === 'current' ? data : undefined
  useEffect(() => {
    if (!currentSnapshot) return
    setPinStatus((status) => status?.retry ? pinStatusFrom(status.child, status.retry, currentSnapshot) : status)
    // eslint-disable-next-line react-hooks/exhaustive-deps -- pinStatusFrom reads only its arguments
  }, [currentSnapshot])
  const panelChild = openEdge?.child_id ?? openNode?.id ?? openPinNode?.id

  const panel = () => {
    if (!data) return null
    const common = { onClose: close, focusRow: focusSubject, focusRequest }
    if (openEdge) {
      const at = linkOrder.indexOf(String(openEdge.id))
      const child = nodeByID.get(openEdge.child_id)
      const signal = signalOf(child)
      const wireless = radio(openEdge.medium)
      return (
        <PropertyPanel
          // One panel for every link: following rows in the table must not remount it,
          // since a mount puts focus on its heading.
          key="link-panel"
          {...common}
          name={linkName(openEdge)}
          glyph={wireless ? <DeviceGlyph kind="wireless" size={20} /> : <LineSample confidence={openEdge.confidence} />}
          meta={<span>{confidenceWords[openEdge.confidence]} · {mediumWords[openEdge.medium]}</span>}
          stepper={at >= 0 ? {
            noun: 'link',
            onPrevious: at > 0 ? () => show(`link:${linkOrder[at - 1]}`) : undefined,
            onNext: at < linkOrder.length - 1 ? () => show(`link:${linkOrder[at + 1]}`) : undefined,
          } : undefined}
        >
          <PanelSection title="Ends">
            <PropList>
              {(['parent_id', 'child_id'] as const).map((end) => {
                const node = nodeByID.get(openEdge[end])
                const subject = node ? subjectOf(node) : undefined
                return (
                  <PropRow key={end} label={end === 'parent_id' ? 'Parent' : 'Child'}>
                    {node && subject ? (
                      <button type="button" className="topology-text-button" onClick={() => show(node.id)}>
                        {subject.glyph}<span>{subject.name}</span>
                      </button>
                    ) : openEdge[end]}
                  </PropRow>
                )
              })}
            </PropList>
          </PanelSection>
          {/* Pinning from the link panel reads nothing more from a router: the device panel asks for fresher stats. */}
          {pinSection(openEdge.child_id)}
          <PanelSection title="Link">
            <PropList>
              <PropRow label="Port">{openEdge.parent_port || <Unknown why={openEdge.confidence === 'pinned' ? 'The pin names no port.' : "The source did not report the parent's port for this link."} />}</PropRow>
              {(() => {
                const speed = portSpeedOf([openEdge], openEdge.parent_port ?? '')
                if (!speed) return null
                return (
                  <PropRow label="Port speed">
                    {speed.text === 'unknown' ? <Unknown why={speed.why ?? 'Not reported.'} /> : speed.text}
                    {speed.text !== 'unknown' && speed.why && <small className="topology-note"> {speed.why}</small>}
                  </PropRow>
                )
              })()}
              <PropRow label="Medium">
                <span className="topology-inline">{wireless && <DeviceGlyph kind="wireless" size={12} />}{mediumWords[openEdge.medium]}</span>
              </PropRow>
              {child?.kind === 'client' && wireless && mode === 'current' && openEdge.confidence !== 'pinned' && (
                <PropRow label="Signal">{signal == null ? <Unknown why={noSignalWhy} /> : dbm(signal)}</PropRow>
              )}
              <PropRow label="Evidence"><Evidence confidence={openEdge.confidence} /></PropRow>
              <PropRow label="VLAN">{edgeVLAN(openEdge) === 'unknown' ? <Unknown why="No evidence item for this link carries VLAN metadata." /> : edgeVLAN(openEdge)}</PropRow>
              {openEdge.confidence === 'pinned' ? (
                <PropRow label="Pinned">{dateTimeMs(openEdge.valid_from)}</PropRow>
              ) : (
                <>
                  <PropRow label="First seen">{dateTimeMs(openEdge.valid_from)}</PropRow>
                  <PropRow label="Last seen">{openEdge.last_seen != null ? <Age ms={openEdge.last_seen} now={now} /> : <Unknown why="The source did not report when this link was last seen." />}</PropRow>
                </>
              )}
              {openEdge.valid_to != null && <PropRow label="Ended">{dateTimeMs(openEdge.valid_to)}</PropRow>}
            </PropList>
          </PanelSection>
          <PanelSection title="Evidence">
            {openEdge.evidence.length > 0 ? (
              <ul className="topology-evidence-list">
                {openEdge.evidence.map((evidence, index) => (
                  <li key={`${evidence.source}-${evidence.kind}-${index}`}>
                    <span className="topology-evidence-kind">{evidence.kind}</span>
                    <span className="topology-evidence-source">via {evidence.source}</span>
                    {Object.keys(evidence.detail).length > 0 && <span className="topology-evidence-detail">{detailText(evidence.detail)}</span>}
                  </li>
                ))}
              </ul>
            ) : <p className="topology-panel-note">The source returned no evidence items for this link.</p>}
          </PanelSection>
          {openEdge.ambiguities.length > 0 && (
            <PanelSection title="Alternatives">
              <ul className="topology-evidence-list">
                {openEdge.ambiguities.map((ambiguity) => <li key={ambiguity}>{ambiguity}</li>)}
              </ul>
            </PanelSection>
          )}
        </PropertyPanel>
      )
    }
    if (openTunnel) {
      // Opened from a map mark standing for several peers (a router's unresolved peers, or both directions of one
      // tunnel): steps through that mark's peers only. Opened from the list: through the list's order.
      const mark = tunnelMark && tunnelMark.includes(openTunnel.id) ? tunnelMark : null
      const list = mark ? tunnels.filter((tunnel) => mark.includes(tunnel.id)) : tunnels
      const at = list.indexOf(openTunnel)
      // A resolved tunnel the map does not draw: say why, and offer what would show it.
      let mapNote: ReactNode
      if (openTunnel.resolved && view === 'map') {
        const hidden = [openTunnel.parent_id, openTunnel.child_id].find((id) => map.shownAs.get(id) !== id || !layout.positions.has(id))
        const group = hidden ? map.nodes.get(map.shownAs.get(hidden) ?? '') : undefined
        if (hidden && group?.kind === 'clients') {
          mapNote = <>Not drawn on the map: {nameOf(hidden)} is inside a collapsed client group.{' '}
            <button type="button" className="topology-text-button" onClick={() => toggleGroup(group)}>Expand client group</button></>
        } else if (hidden) {
          mapNote = `Not drawn on the map: ${hidden === openTunnel.child_id && openTunnel.child_name ? openTunnel.child_name : nameOf(hidden)} is not placed on it.`
        }
      }
      return (
        <TunnelPanel
          {...common}
          tunnel={openTunnel}
          nameOf={nameOf}
          onShow={(id) => (nodeByID.has(id) ? () => show(id) : undefined)}
          now={now}
          markPosition={mark ? `${decimal(at + 1)} of ${decimal(list.length)} peers on this mark` : undefined}
          mapNote={mapNote}
          stepper={{
            noun: mark ? 'peer on this mark' : 'tunnel',
            onPrevious: at > 0 ? () => show(`tunnel:${list[at - 1].id}`) : undefined,
            onNext: at < list.length - 1 ? () => show(`tunnel:${list[at + 1].id}`) : undefined,
          }}
        />
      )
    }
    if (openPinNode) {
      const subject = subjectOf(openPinNode, 20)
      return (
        <PropertyPanel
          key={open}
          {...common}
          name={subject.name}
          glyph={subject.glyph}
          meta={<span className="topology-inline"><SubjectMark subject={subject} />{subject.line}</span>}
        >
          {pinSection(openPinNode.id)}
          {openPinNode.device_id != null && (
            <PanelSection>
              <p className="topology-panel-note">The device's own panel asks its router for fresher stats while it is open.</p>
              <div className="topology-panel-actions">
                <Button onClick={() => show(openPinNode.id)}>Device details</Button>
              </div>
            </PanelSection>
          )}
        </PropertyPanel>
      )
    }
    // A recorded client off the map keeps its panel while it is looked up; a failed lookup is said there, with Retry.
    if (!openNode && recordedID && open === recordedID) {
      const failed = recorded?.id === recordedID ? recorded.failed : undefined
      return (
        <PropertyPanel key={open} {...common} name={recordedID.slice('client:'.length)}>
          <PanelSection>
            {failed ? (
              <div role="alert" className="topology-panel-note">
                This client could not be looked up ({failed}).{' '}
                <button type="button" className="topology-text-button" onClick={() => setRecorded(null)}>Retry</button>
              </div>
            ) : <p role="status" className="topology-panel-note">Looking up this client&hellip;</p>}
          </PanelSection>
        </PropertyPanel>
      )
    }
    if (!openNode) return null
    if (openNode.device_id != null) {
      return (
        <DeviceDetailPanel
          unreachableSince={unreachableSince}
          key={open}
          id={openNode.device_id}
          listed={deviceByID.get(openNode.device_id)}
          // From the rack the panel reads stored state only: opening a slot must not raise a poll rate (Phase 39).
          watch={view !== 'rack'}
          onPinned={(value) => { pinned.current = value; setHeld(value) }}
          {...common}
          extra={pinSection(openNode.id)}
          onChanged={() => void load(true)}
          onRemoved={() => {
            close()
            void load(true)
          }}
        />
      )
    }
    const subject = subjectOf(openNode, 20)
    const client = openNode.kind === 'client' && openNode.mac ? clientByMAC.get(openNode.mac.toLowerCase()) : undefined
    const uplink = panelEdges.find((edge) => edge.child_id === openNode.id)
    const signal = signalOf(openNode)
    return (
      <PropertyPanel
        key={open}
        {...common}
        name={subject.name}
        glyph={subject.glyph}
        meta={(
          <span className="topology-inline">
            <SubjectMark subject={subject} />
            {subject.line}
          </span>
        )}
      >
        <PanelSection>
          <PropList>
            {openNode.mac && <PropRow label="MAC" copy><span className="topology-mono">{openNode.mac}</span></PropRow>}
            {openNode.kind === 'client' && (
              <PropRow label={uplink?.confidence === 'pinned' ? 'Pinned to' : 'Connected to'}>
                {uplink ? [nameOf(uplink.parent_id), uplink.parent_port].filter(Boolean).join(' · ') : 'Not currently placed'}
              </PropRow>
            )}
            {openNode.kind === 'client' && uplink && uplink.confidence !== 'pinned' && radio(uplink.medium) && mode === 'current' && (
              <PropRow label="Signal">{signal == null ? <Unknown why={noSignalWhy} /> : dbm(signal)}</PropRow>
            )}
          </PropList>
          {client && onOpenClient && (
            <div className="topology-panel-actions">
              <Button onClick={() => onOpenClient(client)}>Open in Clients</Button>
            </div>
          )}
        </PanelSection>
        {nodeLinks(openNode.id)}
        {openNode.kind === 'client' && pinSection(openNode.id)}
      </PropertyPanel>
    )
  }

  // ---- the page ----

  const coverageButton = coverageIncomplete && (
    <>
      <button ref={coverageRef} type="button" className="topology-coverage" aria-expanded={coverageOpen} aria-haspopup="dialog"
        onClick={() => setCoverageOpen((value) => !value)}>
        <span className="topology-dot" data-tone="warning" aria-hidden="true" />
        {coverageNote}
      </button>
      {coverageOpen && (
        <GridPopover anchor={coverageRef} label="Topology coverage" sheet={narrow} width={360} onClose={() => setCoverageOpen(false)}>
          <div className="topology-coverage-body" role="status">
            <p><strong>Topology is partial.</strong> Missing evidence is not treated as an empty network.</p>
            {data!.gaps.length > 0
              ? <ul>{data!.gaps.map((gap) => <li key={gap}>{gap}</li>)}</ul>
              : <p>The source did not return a per-source explanation for this snapshot.</p>}
          </div>
        </GridPopover>
      )}
    </>
  )

  const freshness = () => {
    if (!bounds) return null
    if (error) {
      return (
        <span className="topology-freshness">
          <span className="topology-dot" data-tone="critical" aria-hidden="true" />
          <span role="alert">Refresh failed: {error}.</span> Showing <Age ms={bounds.receivedAt} now={now} prefix="the map from " />
          <button type="button" className="topology-text-button" onClick={() => void load()}>Retry</button>
        </span>
      )
    }
    if (stale) return <span className="topology-freshness"><Age ms={bounds.receivedAt} now={now} prefix="Updated " /></span>
    return null
  }

  const toggleArranging = () => {
    nodeDrag.current = null
    setPreviewPosition(null)
    setArranging((value) => !value)
  }

  // The tunnels sit under the map, but above the table: below 720 px the table is the default view and runs to every
  // link of the site, so after it the tunnels would be out of reach.
  const tunnelList = mode === 'current' && data ? (
    <TunnelList
      tunnels={tunnels}
      states={data.wireguard ?? []}
      nameOf={nameOf}
      deviceNode={(id) => data.nodes.find((node) => node.device_id === id)?.id}
      openID={openTunnelID}
      onOpen={(id) => { setTunnelMark(null); show(`tunnel:${id}`) }}
    />
  ) : null
  return (
    <div ref={pageRef} className="topology-screen" data-layout={view}>
      <div className="topology-toolbar" role="group" aria-label="Topology controls">
        <div className="topology-segment" role="group" aria-label="Time">
          <button type="button" aria-pressed={mode === 'current'} disabled={held} title={held ? HELD : undefined} onClick={() => setMode('current')}>Current</button>
          {/* The rack is drawn on the current map only: its slots are today's, as entered. */}
          <button type="button" aria-pressed={mode === 'history'} disabled={held || view === 'rack'}
            title={held ? HELD : view === 'rack' ? 'The rack is drawn on the current map only.' : undefined} onClick={() => setMode('history')}>History</button>
        </div>
        {mode === 'history' && (
          <select className="topology-select" aria-label="Topology history range" value={rangeChoice} disabled={held} title={held ? HELD : undefined}
            onChange={(event) => selectHistoryRange(event.target.value as HistoryPreset)}>
            <option value={1}>1 hour</option>
            <option value={24}>24 hours</option>
            <option value={168}>7 days</option>
            <option value={744}>31 days</option>
            <option value="custom">Custom…</option>
          </select>
        )}
        <label className="topology-check">
          <input type="checkbox" checked={showClients} onChange={(event) => setShowClients(event.target.checked)} />
          Show clients
        </label>
        {knownVLANs.length > 0 && (
          <select className="topology-select" aria-label="Network" value={vlan} onChange={(event) => setVLAN(event.target.value)}>
            <option value="all">All networks</option>
            {vlanOptions.map((value) => (
              <option key={value} value={value}>
                {value === 'unknown' ? `No VLAN metadata (${plural(unknownVLANCount, 'link')})` : `VLAN ${value}`}
              </option>
            ))}
          </select>
        )}
        {coverageButton}
        {freshness()}
        <span className="topology-toolbar-end">
          {view === 'map' && map.order.length > 0 && (
            <>
              <button type="button" className="topology-tool" aria-pressed={arranging} onClick={toggleArranging}
                disabled={!arrangeReady} aria-describedby={canEdit ? undefined : `${layoutHelpID}-access`}>
                {arranging ? 'Done arranging' : 'Arrange layout'}
              </button>
              {/* The consequence is said beside Reset while there is a saved layout to reset; with none it is disabled. */}
              <button type="button" className="topology-tool" disabled={!arrangeReady || Object.keys(positions).length === 0}
                aria-describedby={canEdit ? (Object.keys(positions).length > 0 ? `${layoutHelpID}-reset` : undefined) : `${layoutHelpID}-access`} onClick={() => {
                cancelDrag()
                savePositions({}, 'reset')
              }}>Reset shared layout</button>
              {canEdit && Object.keys(positions).length > 0 && <span id={`${layoutHelpID}-reset`} className="topology-note">Reset restores the automatic layout for everyone on this site.</span>}
              {!canEdit && <span id={`${layoutHelpID}-access`} className="topology-note">{editAccess.reason}</span>}
            </>
          )}
          <button type="button" className="topology-tool" onClick={() => {
            setArranging(false)
            setQuery({ view: view === 'map' ? 'table' : 'map' })
          }}>{view === 'map' ? 'View as table' : 'View as map'}</button>
          <button type="button" className="topology-tool" aria-pressed={view === 'rack'} onClick={() => {
            setArranging(false)
            if (view !== 'rack') setMode('current')
            setQuery({ view: view === 'rack' ? 'map' : 'rack' })
          }}>Rack</button>
          <button type="button" className="topology-tool" onClick={() => { void load(); void refreshLayout(); setRackReload((n) => n + 1) }} disabled={loading}>Refresh</button>
        </span>
      </div>
      {layoutAlert?.mode === mode && (
        <Banner tone="warning" expanded>
          <div role="alert"><strong>{layoutAlert.title}</strong> {layoutAlert.text}</div>
        </Banner>
      )}

      {mode === 'history' && rangeChoice === 'custom' && (
        <fieldset className="topology-custom-range">
          <legend>Custom topology history range (maximum 31 days)</legend>
          <label>
            From
            <input aria-label="Custom topology history start" type="datetime-local" value={customFrom} max={customTo || undefined}
              onChange={(event) => {
                setCustomFrom(event.target.value)
                setCustomRangeError('')
              }} />
          </label>
          <label>
            To
            <input aria-label="Custom topology history end" type="datetime-local" value={customTo} min={customFrom || undefined}
              onChange={(event) => {
                setCustomTo(event.target.value)
                setCustomRangeError('')
              }} />
          </label>
          <Button onClick={applyCustomRange} disabled={held}>Apply custom range</Button>
          {customRangeError && <div role="alert" className="topology-error">{customRangeError}</div>}
        </fieldset>
      )}
      {mode === 'history' && data && bounds && (
        <label className="topology-time">
          <span>Selected time <strong>{dateTimeMs(historyAt)}</strong></span>
          <input
            aria-label="Selected topology history time"
            type="range"
            min={bounds.from}
            max={Math.max(bounds.from, bounds.to - 1)}
            step={1000}
            value={historyAt}
            aria-valuetext={dateTimeMs(historyAt)}
            onChange={(event) => setHistoryAt(Number(event.target.value))}
          />
        </label>
      )}
      {data?.truncated && (
        <div role="status" className="topology-note">
          Topology history reached its retained or response limit. The graph and interval details are truncated.
        </div>
      )}

      {capabilityDeviceCount > 0 && (
        <Notice
          tone="accent"
          component="Bridge and neighbor sources"
          summary={(
            <div role="status">
              Topology evidence is unavailable on {decimal(capabilityDeviceCount)}{' '}
              {capabilityDeviceCount === 1 ? 'router' : 'routers'}.
            </div>
          )}
          closedLabel="More information about topology sources"
          openLabel="Hide topology source information"
          details="Optional controller access may restore bridge and neighbor evidence when permissions are the cause. It never runs automatically; review the capability before authorizing a change."
          actions={onReviewCapabilities ? (
            <Button onClick={onReviewCapabilities}>Review optional capability</Button>
          ) : undefined}
        />
      )}
      {lldpDeviceCount > 0 && (
        <Notice
          tone="accent"
          component="LLDP source"
          summary={(
            <div role="status">
              Wired peer and port evidence is unavailable on {decimal(lldpDeviceCount)}{' '}
              {lldpDeviceCount === 1 ? 'router' : 'routers'}.
            </div>
          )}
          closedLabel="More information about LLDP"
          openLabel="Hide LLDP information"
          details={(
            <>
              The optional official OpenWrt <code>lldpd</code> capability can add this evidence.
              It is never installed automatically; review the exact package-manager plan and rollback first.
            </>
          )}
          actions={onReviewCapabilities
            ? <Button onClick={onReviewCapabilities}>Review LLDP capability</Button>
            : undefined}
        />
      )}
      {layoutReadError && (
        <div role="status" className="topology-note">
          The shared layout could not be read ({layoutReadError}). The map shows the automatic placement and cannot be
          arranged until the layout loads.
        </div>
      )}
      {/* A browser's arrangement becomes the shared one only when the reader chooses it, even onto a layout nobody
        * has saved: its key never named the controller, so it may have been made for another one at this address. */}
      {kept && shared[mode] && !importing[mode] && (
        <Notice
          tone="accent"
          component="Arrangement saved in this browser"
          summary={(
            <div role="status">
              {shared[mode]!.revision > 0
                ? 'This browser kept its own arrangement from before layouts were shared. The map shows the shared layout.'
                : 'This browser kept its own arrangement from before layouts were shared; it is not the shared layout yet. The map shows the automatic layout.'}
              {canEdit && ' Replacing it changes the map for everyone on this site.'}
            </div>
          )}
          closedLabel="More information about this browser's arrangement"
          openLabel="Hide information about this browser's arrangement"
          details={canEdit
            ? 'Every browser now shows one layout per site. You can make this browser\u2019s arrangement the shared one, replacing the current layout for everyone, or remove it from this browser.'
            : `Every browser now shows one layout per site. ${editAccess.reason} This browser keeps its copy until someone who can arrange the map signs in here.`}
          actions={canEdit ? (
            <>
              <Button onClick={applyBrowserLayout}>Replace shared layout</Button>
              <Button onClick={discardBrowserLayout}>Remove it from this browser</Button>
            </>
          ) : undefined}
        />
      )}
      {contradictedPins.length > 0 && (
        <Banner tone="warning" expanded>
          <strong>
            {contradictedPins.length === 1 ? 'A pin disagrees' : `${decimal(contradictedPins.length)} pins disagree`} with what the routers report.
          </strong>{' '}
          The map draws {contradictedPins.length === 1 ? 'it' : 'them'} as an operator stated, not as measured. Open
          {contradictedPins.length === 1 ? ' it' : ' each'} to review the pin.
          <ul className="topology-pin-list">
            {contradictedPins.map((pin) => {
              const report = (edge: TopologyEdge) =>
                `${[nameOf(edge.parent_id), edge.parent_port].filter(Boolean).join(' ')} (${confidenceWords[edge.confidence].toLowerCase()})`
              return (
                <li key={pin.id}>
                  <button type="button" className="topology-text-button" onClick={() => show(pin.child_id)}>{nameOf(pin.child_id)}</button>
                  {' '}is pinned to {[nameOf(pin.parent_id), pin.parent_port].filter(Boolean).join(' ')} by {pin.created_by};
                  {pin.contradicting.length > 0 && ` the routers report ${pin.contradicting.map(report).join(' and ')}`}
                  {pin.contradicting.length > 0 && pin.loop.length > 0 && ';'}
                  {pin.loop.length > 0 && ` the routers place it above ${nameOf(pin.parent_id)}`}.
                </li>
              )
            })}
          </ul>
        </Banner>
      )}
      {layoutMessage && <div role="status" className="topology-note">{layoutMessage}</div>}
      {pinStatus && pinStatus.child !== panelChild && (
        <div role="status" className="topology-note">
          {pinStatus.text}
          {pinStatus.retry && (
            <> <button type="button" className="topology-tool" onClick={() => void settlePin(pinStatus.child, pinStatus.retry!)}>Refresh map</button></>
          )}
        </div>
      )}

      {view === 'table' && tunnelList}
      {stage()}
      {view === 'map' && tunnelList}
      {panel()}
    </div>
  )
}

interface LinkRow {
  edge: TopologyEdge
  depth: number
}

/**
 * "View as table" (4.6): the same links as the map, one row each, in the
 * order of the tree with the child indented under its parent. Below 720 px the
 * grid draws them as list rows, so this is also the indented list.
 */
function TopologyTable({
  mode, nodes, edges, map, visible, showClients, subjectOf, signalOf, complete, openLinkID, docked, onOpen, onFollow, onClose, onOrder, disputed, portSpeedOf,
}: {
  mode: Mode
  nodes: TopologyNode[]
  edges: TopologyEdge[]
  map: TopologyMap
  visible: (edge: TopologyEdge) => boolean
  showClients: boolean
  subjectOf: (node: TopologyNode, glyphSize?: number) => Subject
  signalOf: (node: TopologyNode | undefined) => number | undefined
  complete: boolean
  openLinkID: string | null
  docked: boolean
  onOpen: (id: string) => void
  onFollow: (id: string) => void
  onClose: () => void
  onOrder: (ids: string[]) => void
  /** Pinned links the routers' current reports contradict. */
  disputed: ReadonlySet<string>
  /** The parent port's speed as the map labels it (current view only), or null where the controller reads no port. */
  portSpeedOf: (edge: TopologyEdge) => { text: string; short: string; why?: string } | null
}) {
  const byID = useMemo(() => new Map(nodes.map((node) => [node.id, node])), [nodes])
  const rows = useMemo(() => {
    const rank = new Map(map.order.map((id, index) => [id, index]))
    const depthOf = (id: string) => map.nodes.get(map.shownAs.get(id) ?? id)?.depth
    const primaryOf = (edge: TopologyEdge) => map.nodes.get(edge.child_id)?.edges[0]?.id === edge.id
      || map.nodes.get(map.shownAs.get(edge.child_id) ?? '')?.kind === 'clients'
    const memberIndex = (edge: TopologyEdge) => {
      const group = map.nodes.get(map.shownAs.get(edge.child_id) ?? '')
      return group?.kind === 'clients' ? group.members.findIndex((member) => member.id === edge.child_id) : 0
    }
    const isClient = (id: string) => byID.get(id)?.kind === 'client'
    return edges
      .filter((edge) => visible(edge) && byID.has(edge.parent_id) && byID.has(edge.child_id)
        && (showClients || (!isClient(edge.child_id) && !isClient(edge.parent_id))))
      .map((edge): LinkRow & { rank: number; primary: boolean; member: number } => {
        const parentDepth = depthOf(edge.parent_id)
        return {
          edge,
          depth: parentDepth == null ? 0 : parentDepth + 1,
          rank: rank.get(map.shownAs.get(edge.child_id) ?? '') ?? Number.MAX_SAFE_INTEGER,
          primary: primaryOf(edge),
          member: memberIndex(edge),
        }
      })
      .sort((a, b) => a.rank - b.rank || Number(b.primary) - Number(a.primary) || a.member - b.member
        || a.edge.valid_from - b.edge.valid_from || String(a.edge.id).localeCompare(String(b.edge.id), undefined, { numeric: true }))
  }, [byID, edges, map, showClients, visible])

  const nameOf = (id: string) => {
    const node = byID.get(id)
    return node ? subjectOf(node).name : id
  }
  const columns: Column<LinkRow>[] = [
    {
      key: 'child', header: 'Child', kind: 'name', required: true,
      render: (row) => {
        const node = byID.get(row.edge.child_id)!
        const subject = subjectOf(node)
        return (
          <span className="topology-table-child" data-link-row={String(row.edge.id)} style={{ paddingInlineStart: Math.max(0, Math.min(row.depth - 1, 6)) * 16 }}>
            <SubjectMark subject={subject} />
            {subject.glyph}
            <span className="topology-table-name">{subject.name}</span>
            {(subject.paused || subject.offline) && (
              <span className="ui-status topology-table-state" data-tone={subject.paused ? 'paused' : 'critical'}>
                <span className="ui-status-word">{subject.paused ? 'paused' : 'offline'}</span>
              </span>
            )}
          </span>
        )
      },
    },
    { key: 'parent', header: 'Parent', kind: 'text', render: (row) => nameOf(row.edge.parent_id) },
    { key: 'port', header: 'Port', kind: 'text', width: 96, render: (row) => row.edge.parent_port || '—' },
    ...(mode === 'current' ? [{
      key: 'speed', header: 'Port speed', kind: 'text' as const, width: 136, priority: 2 as const,
      render: (row: LinkRow) => {
        const speed = portSpeedOf(row.edge)
        if (!speed) return '—'
        return speed.text === 'unknown' ? <Unknown label="Unknown" why={speed.why ?? 'Not reported.'} /> : speed.text
      },
    }] : []),
    {
      key: 'medium', header: 'Medium', kind: 'text', width: 112,
      render: (row) => (
        <span className="topology-inline">{radio(row.edge.medium) && <DeviceGlyph kind="wireless" size={12} />}{mediumWords[row.edge.medium]}</span>
      ),
    },
    {
      key: 'evidence', header: 'Evidence', kind: 'state', width: 200,
      render: (row) => (
        <span className="topology-inline topology-table-evidence">
          <Evidence confidence={row.edge.confidence} />
          {disputed.has(String(row.edge.id)) && <span className="topology-label-pinned" data-disputed="true">disputed</span>}
        </span>
      ),
    },
    ...(mode === 'current' ? [{
      key: 'signal', header: 'Signal', kind: 'number' as const, priority: 2 as const,
      render: (row: LinkRow) => {
        const signal = radio(row.edge.medium) ? signalOf(byID.get(row.edge.child_id)) : undefined
        return signal == null ? '—' : dbm(signal)
      },
    }] : [
      { key: 'from', header: 'From', kind: 'text' as const, width: 168, render: (row: LinkRow) => dateTimeMs(row.edge.valid_from) },
      { key: 'until', header: 'Until', kind: 'text' as const, width: 168, render: (row: LinkRow) => row.edge.valid_to == null ? 'Still current' : dateTimeMs(row.edge.valid_to) },
    ]),
    // A pin is stated, never seen: its row has no sighting to age.
    { key: 'seen', header: 'Last seen', kind: 'age', render: (row) => row.edge.last_seen == null ? '—' : <Age ms={row.edge.last_seen} /> },
  ]

  return (
    <div className="topology-table">
      <DataGrid
        tableLabel="Topology links"
        noun="links"
        count={plural(rows.length, 'link')}
        rows={rows}
        columns={columns}
        rowKey={(row) => String(row.edge.id)}
        onRowClick={(row) => onOpen(String(row.edge.id))}
        empty={complete ? 'No links were observed.' : 'No links could be observed; coverage is incomplete.'}
        list={{
          state: 'evidence',
          facts: [{
            header: 'Connected to',
            render: (row) => {
              const speed = portSpeedOf(row.edge)
              const port = row.edge.parent_port && speed ? `${row.edge.parent_port} ${speed.text === 'unknown' ? '(speed unknown)' : speed.short}` : row.edge.parent_port
              return [nameOf(row.edge.parent_id), port, radio(row.edge.medium) ? mediumWords[row.edge.medium] : ''].filter(Boolean).join(' · ')
            },
          }],
        }}
        // A row grows to hold its words: a name, a port or "Pinned by operator disputed" is wrapped, never cut.
        rowsWrap={(row) => [
          row.edge.child_id, row.edge.parent_id, row.edge.parent_port, row.edge.medium, row.edge.confidence, portSpeedOf(row.edge)?.short,
          disputed.has(String(row.edge.id)), nameOf(row.edge.child_id), nameOf(row.edge.parent_id), row.depth,
        ].join('|')}
        panel={{
          key: openLinkID,
          docked,
          onFollow: (row) => onFollow(String(row.edge.id)),
          onClose,
          onOrder: (ordered) => onOrder(ordered.map((row) => String(row.edge.id))),
        }}
      />
    </div>
  )
}

/**
 * Where a device or client connects, as an operator states it. A pin changes only the drawing: it is never sent to a
 * router, never drawn or counted as measured, and removing it draws what the routers report again. When the routers
 * report something else the section says so, rather than trusting either side; what they last reported from a
 * source that stopped answering is named as such, never as a current report.
 */
function PinSection({ childID, pin, parents, nameOf, canEdit, reason, status, onSettle }: {
  childID: string
  pin?: TopologyPin
  /** Adopted devices: the parents a pin may name. */
  parents: { id: string; name: string }[]
  nameOf: (id: string) => string
  canEdit: boolean
  reason: string
  /**
   * What the last change for this node did. Kept by the screen: an unpin can remove the link whose panel this is,
   * and the page then says it instead.
   */
  status: PinStatus | null
  /** Reads the map again after a change and says, from what that read shows, what the change did. */
  onSettle: (change: PinChange) => Promise<void>
}) {
  const [parent, setParent] = useState('')
  const [port, setPort] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const parentID = useId()
  const portID = useId()
  const where = (id: string, at?: string) => [nameOf(id), at].filter(Boolean).join(' ')
  const observed = (edge: TopologyEdge) => {
    const sources = edge.evidence.map((item) => `${item.kind} via ${item.source}`).join('; ')
    // A report set aside for closing a loop places another node: it is named, so it never reads as this one's place.
    const placed = edge.child_id === childID ? '' : `${nameOf(edge.child_id)} under `
    return `${placed}${where(edge.parent_id, edge.parent_port)} (${confidenceWords[edge.confidence].toLowerCase()}${sources ? `: ${sources}` : ''})`
  }
  // The placement is announced only from a map read after the change, and only as that map shows it.
  const run = async (action: () => Promise<PinChange>) => {
    setBusy(true)
    setError('')
    try {
      await onSettle(await action())
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy(false)
    }
  }
  const add = () => run(async () => {
    const at = port.trim()
    await api.setTopologyPin(childID, parent, at)
    return {
      done: 'Pinned. No router was contacted.',
      drawn: `Pinned: the map draws ${nameOf(childID)} under ${where(parent, at)} as an operator's statement. No router was contacted.`,
      expect: { parent, port: at },
    }
  })
  // The pin as read: one re-pinned since is not removed on the strength of this reading.
  const remove = (current: TopologyPin) => run(async () => {
    await api.removeTopologyPin(current.id, current.created_at)
    return {
      done: 'Pin removed. No router was contacted.',
      drawn: `Pin removed: the map draws what the routers report for ${nameOf(childID)}. No router was contacted.`,
      expect: null,
    }
  })

  const list = (edges: TopologyEdge[]) => <ul>{edges.map((edge) => <li key={edge.id}>{observed(edge)}</li>)}</ul>
  // A wireless client is moved by where it associates, not by a cable.
  const check = pin && [...pin.contradicting, ...pin.loop].some((edge) => radio(edge.medium))
    ? 'Check which access point it is associated with, then keep or remove the pin.'
    : 'Check the cabling, then keep or remove the pin.'

  return (
    <PanelSection title="Where it connects">
      {status && (
        <div role="status" className="topology-panel-note">
          {status.text}
          {status.retry && (
            <div className="topology-panel-actions">
              <Button disabled={busy} onClick={() => void run(async () => status.retry!)}>Refresh map</Button>
            </div>
          )}
        </div>
      )}
      {pin ? (
        <>
          <PropList>
            <PropRow label="Pinned to">{where(pin.parent_id, pin.parent_port)}</PropRow>
            <PropRow label="Pinned by">{pin.created_by} · {dateTimeMs(pin.created_at)}</PropRow>
            <PropRow label="Routers report">{pinStateText(pin)}</PropRow>
          </PropList>
          {!parents.some((option) => option.id === pin.parent_id) && (
            <p className="topology-panel-note">
              {nameOf(pin.parent_id)} is no longer an adopted device. The pin still draws it; remove the pin or pin
              this elsewhere.
            </p>
          )}
          {pin.state === 'contradicted' && (
            <div className="topology-pin-conflict">
              {pin.contradicting.length > 0 && (
                <><strong>The routers report a different connection.</strong> The map draws the pin, which is not proof of it:{list(pin.contradicting)}</>
              )}
              {pin.loop.length > 0 && (
                <><strong>The routers place {nameOf(childID)} above {nameOf(pin.parent_id)}.</strong> The map draws the pin and sets this report aside:{list(pin.loop)}</>
              )}
              {pin.agreeing.length > 0 && (
                <>Other reports name the pinned device:<ul>{pin.agreeing.map((edge) => (
                  <li key={edge.id}>
                    {observed(edge)}
                    {pin.parent_port && !edge.parent_port && '. This report names no port.'}
                  </li>
                ))}</ul>
                {pin.port_unverified && `No report names ${pin.parent_port}: only the pin does. `}</>
              )}
              {check}
            </div>
          )}
          {pin.state === 'agrees' && (
            <p className="topology-panel-note">
              Reported as: {pin.agreeing.map(observed).join('; ')}.
              {pin.port_unverified && ` The same device; the routers did not report a port, so ${pin.parent_port} is the pin's alone.`}
            </p>
          )}
          {pin.stale.length > 0 && (
            <div className="topology-panel-note">
              Last reported by sources that no longer answer, so not what the routers report now:{list(pin.stale)}
            </div>
          )}
          <p className="topology-panel-note">
            A pin is an operator&rsquo;s statement, never a measurement. It changes only this map; no router is contacted
            or changed. Removing it draws what the routers report again.
          </p>
          {canEdit
            ? <div className="topology-panel-actions"><Button disabled={busy} onClick={() => void remove(pin)}>Remove pin</Button></div>
            : <p className="topology-panel-note">{reason}</p>}
        </>
      ) : (
        <>
          <p className="topology-panel-note">
            When the routers cannot show where this connects, or show it wrongly, you can state it. A pin changes only
            this map: no router is contacted or changed, and it is drawn and labelled as an operator&rsquo;s statement,
            never as measured.
          </p>
          {canEdit ? (
            <div className="topology-pin-form">
              <label htmlFor={parentID}>Connects to</label>
              <select id={parentID} className="topology-select" value={parent} onChange={(event) => setParent(event.target.value)}>
                <option value="">Choose a device…</option>
                {parents.map((option) => <option key={option.id} value={option.id}>{option.name}</option>)}
              </select>
              <label htmlFor={portID}>Port (optional)</label>
              <input id={portID} className="topology-pin-port" value={port} maxLength={32} autoComplete="off" spellCheck={false}
                placeholder="lan2" onChange={(event) => setPort(event.target.value)} />
              <p className="topology-panel-note">Everyone on this site sees the pin on the Current map.</p>
              <div className="topology-panel-actions">
                <Button disabled={busy || !parent} onClick={() => void add()}>Pin here</Button>
              </div>
            </div>
          ) : <p className="topology-panel-note">{reason}</p>}
        </>
      )}
      {error && <div role="alert" className="topology-error">{error}</div>}
    </PanelSection>
  )
}
