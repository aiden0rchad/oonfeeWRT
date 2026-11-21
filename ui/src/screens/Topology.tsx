import { useCallback, useContext, useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from 'react'
import type { KeyboardEvent as ReactKeyboardEvent, PointerEvent as ReactPointerEvent, ReactNode } from 'react'
import { api } from '../lib/api'
import type { Client, Device, TopologyEdge, TopologyNode, TopologySnapshot } from '../lib/api'
import { Button, Notice, Unknown } from '../components/ui'
import { Age } from '../components/Quantity'
import { DataGrid, type Column } from '../components/DataGrid'
import { GridPopover } from '../components/gridParts'
import { useUrlFilters } from '../components/gridHooks'
import { PanelSection, PropertyPanel, PropList, PropRow, usePanelMode } from '../components/PropertyPanel'
import { DeviceGlyph } from '../components/DeviceGlyph'
import { age, dateTimeMs, dbm, decimal } from '../lib/format'
import { NARROW_QUERY, useMedia } from '../lib/media'
import { OpenPanelContext, focusPageHeading } from '../lib/pageHeading'
import { DeviceDetailPanel, deviceFunctions, deviceGlyph, functionNames } from './Devices'
import type { UnreachableSince } from './Devices'
import {
  MAP_MARGIN, NODE_H, NODE_W, buildTopologyMap, constrainTopologyPosition, discardLegacyTopologyLayout, pathToRoot,
  readTopologyPositions, topologyLayoutKey, topologyLinkRoute, weakestConfidence,
  type LinkRoute, type MapNode, type Position, type SavedPositions, type TopologyMap,
} from './Topology.layout'
import './Topology.css'

type Mode = 'current' | 'history'
type HistoryPreset = '1' | '24' | '168' | '744' | 'custom'
type HistoryRange =
  | { kind: 'preset'; hours: number }
  | { kind: 'custom'; from: number; to: number }
type Confidence = TopologyEdge['confidence']

const hourMillis = 60 * 60 * 1000
const CLIENT_LIMIT = 5000
const HELD = 'Available once the action in the device panel finishes.'
const maxHistoryMillis = 31 * 24 * hourMillis
/** The current map and the client signals refresh once a minute; older than twice that, the map is stale (4.10). */
const REFRESH_MS = 60_000
const ZOOM_MIN = 0.25
const ZOOM_MAX = 2
const ZOOM_STEP = 1.25

const confidenceWords: Record<Confidence, string> = { measured: 'Measured', inferred: 'Inferred', ambiguous: 'Ambiguous' }
const mediumWords: Record<TopologyEdge['medium'], string> = {
  wired: 'Wired', wireless: 'Wireless', mesh: 'Mesh', uplink: 'Uplink', unknown: 'Unknown',
}
const radio = (medium: TopologyEdge['medium']) => medium === 'wireless' || medium === 'mesh'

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
  }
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

/** The drawn sample of a line style, for the legend, the table and the link panel. */
function LineSample({ confidence }: { confidence: Confidence }) {
  return (
    <svg className="topology-line-sample" data-confidence={confidence} width="24" height="8" viewBox="0 0 24 8" aria-hidden="true" focusable="false">
      <line x1="1" y1="4" x2="23" y2="4" />
    </svg>
  )
}

function Evidence({ confidence }: { confidence: Confidence }) {
  return <span className="topology-evidence"><LineSample confidence={confidence} />{confidenceWords[confidence]}</span>
}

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

function describeNode(node: TopologyNode, device: Device | undefined, clientCount: number, glyphSize: number): Subject {
  const offline = node.online === false
  // The state word leads the line: a map node truncates it, and a state cut off by the ellipsis would leave the
  // mark as the only signal.
  if (node.synthetic) return { name: node.name || node.id, glyph: <GlobeGlyph size={glyphSize} />, line: 'Upstream, not managed', offline, paused: false }
  if (node.kind === 'client') return { name: node.name || node.mac || node.id, glyph: <DeviceGlyph kind="client" size={glyphSize} />, line: offline ? 'Offline · Client' : 'Client', offline, paused: false }
  const role = device ? functionNames(deviceFunctions(device)) : 'Device'
  const clients = clientCount > 0 ? ` · ${plural(clientCount, 'client')}` : ''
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
}

/**
 * Topology (design direction 4.6): the map of the network as a layered tree
 * from the root down, filling the page under a 40 px toolbar. Below 720 px the
 * same links as an indented list are the default view and the map is the
 * alternative. Selecting a node or a link opens the property panel; the open
 * subject and the view live in the URL (`/topology?open=device:3`,
 * `?open=link:7`, `?view=table`).
 */
export function Topology({ onReviewCapabilities, userKey, controllerKey, devices = [], onOpenClient }: {
  onReviewCapabilities?: () => void
  userKey?: string
  controllerKey?: string
  /** The shell's device list: each device node's role glyph and role line. */
  devices?: Device[]
  /** Opens a client's own panel on the Clients screen. */
  onOpenClient?: (client: Client) => void
} = {}) {
  const [mode, setMode] = useState<Mode>('current')
  const [historyRange, setHistoryRange] = useState<HistoryRange>({ kind: 'preset', hours: 24 })
  const [rangeChoice, setRangeChoice] = useState<HistoryPreset>('24')
  const [customFrom, setCustomFrom] = useState('')
  const [customTo, setCustomTo] = useState('')
  const [customRangeError, setCustomRangeError] = useState('')
  const [loaded, setLoaded] = useState<{ query: string; data: TopologySnapshot; from: number; to: number; receivedAt: number } | null>(null)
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
  const [focusRequest, setFocusRequest] = useState(0)
  const [tableOrder, setTableOrder] = useState<string[]>([])
  const [{ open, view: viewParam }, setQuery] = useUrlFilters({ open: '', view: '' })
  const narrow = useMedia(NARROW_QUERY)
  const panelMode = usePanelMode()
  const unreachableSince = useRef<UnreachableSince>(new Map()).current
  const view: 'map' | 'table' = viewParam === 'map' || viewParam === 'table' ? viewParam : narrow ? 'table' : 'map'

  const storageKey = topologyLayoutKey(userKey, controllerKey, mode)
  const layoutScope = storageKey ?? `temporary:${mode}`
  const [saved, setSaved] = useState(() => ({ key: layoutScope, positions: readTopologyPositions(storageKey) }))
  const [previewPosition, setPreviewPosition] = useState<{ key: string; id: string; position: Position } | null>(null)
  const nodeDrag = useRef<{
    id: string; pointerID: number; x: number; y: number; start: Position; position: Position; moved: boolean; key: string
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

  useEffect(() => {
    discardLegacyTopologyLayout(userKey, controllerKey, mode)
    setSaved({ key: layoutScope, positions: readTopologyPositions(storageKey) })
    setPreviewPosition(null)
    nodeDrag.current = null
    setArranging(false)
    setLayoutNodeID('')
    setLayoutMessage('')
  }, [layoutScope, storageKey, userKey, controllerKey, mode])

  // Each response is bound to the request that started it: a refresh begun
  // before a mode or range change, or before a newer refresh, is dropped.
  const load = useCallback(async () => {
    if (activeRequest.current) return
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
      if (request !== generation.current) return
      const next = normalizeTopologySnapshot(response)
      const loadedFrom = mode === 'current' ? next.at : from
      setLoaded({ query, data: next, from: loadedFrom, to, receivedAt: Date.now() })
      if (mode === 'history') setHistoryAt(Math.max(loadedFrom, to - 1))
      setFailure(null)
    } catch (e) {
      if (request !== generation.current) return
      setFailure({ query, message: e instanceof Error ? e.message : String(e) })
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
      }, REFRESH_MS)
      : undefined
    return () => {
      window.clearInterval(timer)
      generation.current++
      clientGeneration.current++
      activeRequest.current?.abort()
      activeRequest.current = null
    }
  }, [load, loadClients, mode])

  useEffect(() => {
    const timer = window.setInterval(() => setNow(Date.now()), 15_000)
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

  const nodeByID = useMemo(() => new Map((data?.nodes ?? []).map((node) => [node.id, node])), [data])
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
    const counts = new Map<string, number>()
    for (const edge of intervalEdges) {
      if (nodeByID.get(edge.child_id)?.kind === 'client') counts.set(edge.parent_id, (counts.get(edge.parent_id) ?? 0) + 1)
    }
    return counts
  }, [intervalEdges, nodeByID])
  const subjectOf = useCallback((node: TopologyNode, glyphSize = 16) => describeNode(
    node, node.device_id != null ? deviceByID.get(node.device_id) : undefined, clientCounts.get(node.id) ?? 0, glyphSize,
  ), [clientCounts, deviceByID])
  const noSignalWhy = clientsFailed
    ? 'Signal could not be refreshed: the client list failed to load.'
    : clientsCut
    ? `This site has more than ${decimal(CLIENT_LIMIT)} clients; signal is read for the first ${decimal(CLIENT_LIMIT)} only.`
    : 'No managed access point reports a signal for this client.'
  const signalOf = useCallback((node: TopologyNode | undefined) => {
    if (mode !== 'current' || node?.kind !== 'client' || !node.mac) return undefined
    return clientByMAC.get(node.mac.toLowerCase())?.signal
  }, [clientByMAC, mode])
  const lastKnown = useMemo(() => {
    const latest = new Map<string, TopologyEdge>()
    if (mode !== 'current') return latest
    for (const edge of data?.last_known_edges ?? []) {
      const seen = latest.get(edge.child_id)
      if (!seen || (edge.valid_to ?? edge.last_seen) > (seen.valid_to ?? seen.last_seen)) latest.set(edge.child_id, edge)
    }
    return latest
  }, [data, mode])

  // ---- the arrangement ----

  const positions = useMemo(() => saved.key === layoutScope ? saved.positions : {}, [saved, layoutScope])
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

  const savePositions = (next: SavedPositions) => {
    setSaved({ key: layoutScope, positions: next })
    if (!storageKey) {
      setLayoutMessage('Layout changed for this view. Sign-in identity is required to save it in this browser.')
      return
    }
    try {
      if (Object.keys(next).length) localStorage.setItem(storageKey, JSON.stringify(next))
      else localStorage.removeItem(storageKey)
      setLayoutMessage(Object.keys(next).length ? 'Layout saved in this browser.' : 'Automatic layout restored.')
    } catch {
      setLayoutMessage('This browser could not save the layout. Your changes remain available in this view.')
    }
  }

  const saveNodePosition = (id: string, position: Position) => {
    if (!map.positions.has(id)) return
    // Drop ids this snapshot no longer has, but keep nodes merely hidden now
    // (a collapsed group, clients turned off) so a view change cannot erase them.
    const known = (key: string) => nodeByID.has(key) || (key.startsWith('clients:') && nodeByID.has(key.slice(8)))
    const next = Object.fromEntries(Object.entries(positions).filter(([key]) => known(key)))
    savePositions({ ...next, [id]: constrainTopologyPosition(position) })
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
    nodeDrag.current = { id, pointerID: event.pointerId, x: event.clientX, y: event.clientY, start: position, position, moved: false, key: layoutScope }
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
    if (!cancel && drag.moved && drag.key === layoutScope) saveNodePosition(drag.id, drag.position)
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
    return Math.min(1, (viewport.clientWidth - 16) / layout.width, (viewport.clientHeight - 16 - pad) / layout.height)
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
  const openNode = openLinkID == null && open ? nodeByID.get(open) : undefined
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
  const selectedMapID = openEdge ? map.shownAs.get(openEdge.child_id) : openNode ? map.shownAs.get(openNode.id) : undefined
  const selectedPath = useMemo(() => new Set(selectedMapID && !openEdge ? pathToRoot(map, selectedMapID) : []), [map, selectedMapID, openEdge])

  // Focus goes back to the subject on the map, else its row in the list, else the page heading.
  const focusSubject = useCallback(() => {
    const page = pageRef.current
    if (!page) return false
    const target = shown.current
    const linkID = target.startsWith('link:') ? target.slice(5) : null
    const current = mapRef.current
    const childID = linkID == null ? target : [...current.nodes.values()].find((node) => node.edges.some((edge) => String(edge.id) === linkID))?.id ?? ''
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
    if (!open || !data || loading || held || openEdge || openNode) return
    const hadFocus = document.activeElement === document.body || Boolean(document.activeElement?.closest('.property-panel'))
    setQuery({ open: '' })
    if (hadFocus) requestAnimationFrame(() => { focusSubject() })
  }, [open, data, loading, held, openEdge, openNode, setQuery, focusSubject])

  // ---- what is drawn ----

  const links = useMemo(() => {
    const result: MapLink[] = []
    const lanes = new Map<string, number>()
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
          obstacles: extra ? [...layout.positions].filter(([id]) => id !== parent.id && id !== child.id).map(([, position]) => position) : undefined,
        }),
        port: ports.length > 1 ? `${decimal(ports.length)} ports` : ports[0] ?? '',
        wireless: shownEdges.every((edge) => radio(edge.medium)),
        signal: signal == null ? '' : dbm(signal),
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
  }, [layout, map, nodeByID, signalOf, visible])
  const highlighted = (link: MapLink) => openEdge
    ? link.edges.length === 1 && link.edges[0].id === openEdge.id
    : selectedPath.has(link.child) && selectedPath.has(link.parent)
  const mapLinkOrder = useMemo(() => links.filter((link) => link.edges.length === 1 && link.key.startsWith('link:')).map((link) => String(link.edges[0].id)), [links])
  // Previous and next follow the order on screen: the table's own, or the map's tree order.
  const linkOrder = view === 'table' ? tableOrder : mapLinkOrder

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

  const linkLabelOf = (link: MapLink) => {
    // An open group's clients hang from the group in the drawing, but their link is to the group's parent.
    let parent = map.nodes.get(link.parent)
    if (parent?.kind === 'clients' && parent.parent) parent = map.nodes.get(parent.parent)
    const name = parent?.node ? subjectOf(parent.node).name : ''
    return [`linked to ${name}`, link.port && `on ${link.port}`, confidenceWords[link.confidence].toLowerCase()].filter(Boolean).join(', ')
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
                <li key={node.id}>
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
                          ? `last on ${[parent ? subjectOf(parent).name : '', last.parent_port].filter(Boolean).join(' ')}, ${age(Math.floor((last.valid_to ?? last.last_seen) / 1000), now)}`
                          : mode === 'current' ? 'No current link evidence' : 'No link at the selected time'}
                      </span>
                    </span>
                    <SubjectMark subject={subject} />
                  </button>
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
            <div className="topology-sizer" style={{ width: layout.width * zoom, height: layout.height * zoom }}>
              <div className="topology-plane" style={{ width: layout.width, height: layout.height, transform: `scale(${zoom})` }}>
                <svg className="topology-links" width={layout.width} height={layout.height} aria-hidden="true" focusable="false">
                  {links.map((link) => (
                    <g key={link.key} className="topology-link" data-confidence={link.confidence} data-highlighted={highlighted(link) || undefined}
                      data-edges={link.edges.map((edge) => edge.id).join(' ')}>
                      <path className="topology-link-hit" d={link.route.path} onClick={() => openLink(link)} />
                      <path className="topology-link-line" d={link.route.path} />
                    </g>
                  ))}
                </svg>
                <div className="topology-labels" aria-hidden="true">
                  {links.map((link) => (link.port || link.wireless || link.signal || link.confidence !== 'measured') && (
                    <div key={link.key} className="topology-link-label" data-highlighted={highlighted(link) || undefined}
                      style={{ left: link.route.label.x, top: link.route.label.y }} onClick={() => openLink(link)}>
                      {link.wireless && <DeviceGlyph kind="wireless" size={12} />}
                      {link.port && <span>{link.port}</span>}
                      {link.confidence === 'inferred' && <span className="topology-label-inferred">inferred</span>}
                      {link.confidence === 'ambiguous' && <span className="topology-label-ambiguous">?</span>}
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
                      line: node.edges.every((edge) => radio(edge.medium)) ? 'Wireless'
                        : node.edges.every((edge) => edge.medium === 'wired') ? 'Wired' : 'Wired and wireless',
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
            <span id={layoutHelpID}>Drag a node or use its arrow keys; Shift makes a smaller move. Appearance only: no router or link changes.</span>
          </div>
        )}

        <div className="topology-legend" role="group" aria-label="Link evidence">
          {(['measured', 'inferred', 'ambiguous'] as const).map((confidence) => <Evidence key={confidence} confidence={confidence} />)}
          <span className="topology-evidence"><DeviceGlyph kind="wireless" size={12} />Wireless</span>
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
  const selfNamed = openEdge ? linkName(openEdge) : openNode && openNode.device_id == null ? subjectOf(openNode).name : ''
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
          <span>{[edge.child_id === from ? `To ${nameOf(other)}` : `From ${nameOf(other)}`, edge.parent_port, mediumWords[edge.medium]].filter(Boolean).join(' · ')}</span>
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
          <PanelSection title="Link">
            <PropList>
              <PropRow label="Port">{openEdge.parent_port || <Unknown why="The source did not report the parent's port for this link." />}</PropRow>
              <PropRow label="Medium">
                <span className="topology-inline">{wireless && <DeviceGlyph kind="wireless" size={12} />}{mediumWords[openEdge.medium]}</span>
              </PropRow>
              {child?.kind === 'client' && wireless && mode === 'current' && (
                <PropRow label="Signal">{signal == null ? <Unknown why={noSignalWhy} /> : dbm(signal)}</PropRow>
              )}
              <PropRow label="Evidence"><Evidence confidence={openEdge.confidence} /></PropRow>
              <PropRow label="VLAN">{edgeVLAN(openEdge) === 'unknown' ? <Unknown why="No evidence item for this link carries VLAN metadata." /> : edgeVLAN(openEdge)}</PropRow>
              <PropRow label="First seen">{dateTimeMs(openEdge.valid_from)}</PropRow>
              <PropRow label="Last seen"><Age ms={openEdge.last_seen} now={now} /></PropRow>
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
    if (!openNode) return null
    if (openNode.device_id != null) {
      return (
        <DeviceDetailPanel
          unreachableSince={unreachableSince}
          key={open}
          id={openNode.device_id}
          listed={deviceByID.get(openNode.device_id)}
          onPinned={(value) => { pinned.current = value; setHeld(value) }}
          {...common}
          onChanged={() => void load()}
          onRemoved={() => {
            close()
            void load()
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
              <PropRow label="Connected to">
                {uplink ? [nameOf(uplink.parent_id), uplink.parent_port].filter(Boolean).join(' · ') : 'Not currently placed'}
              </PropRow>
            )}
            {openNode.kind === 'client' && uplink && radio(uplink.medium) && mode === 'current' && (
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

  return (
    <div ref={pageRef} className="topology-screen" data-layout={view}>
      <div className="topology-toolbar" role="group" aria-label="Topology controls">
        <div className="topology-segment" role="group" aria-label="Time">
          <button type="button" aria-pressed={mode === 'current'} disabled={held} title={held ? HELD : undefined} onClick={() => setMode('current')}>Current</button>
          <button type="button" aria-pressed={mode === 'history'} disabled={held} title={held ? HELD : undefined} onClick={() => setMode('history')}>History</button>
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
              <button type="button" className="topology-tool" aria-pressed={arranging} onClick={toggleArranging}>
                {arranging ? 'Done arranging' : 'Arrange layout'}
              </button>
              <button type="button" className="topology-tool" disabled={Object.keys(positions).length === 0} onClick={() => {
                nodeDrag.current = null
                setPreviewPosition(null)
                savePositions({})
              }}>Reset layout</button>
            </>
          )}
          <button type="button" className="topology-tool" onClick={() => {
            setArranging(false)
            setQuery({ view: view === 'map' ? 'table' : 'map' })
          }}>{view === 'map' ? 'View as table' : 'View as map'}</button>
          <button type="button" className="topology-tool" onClick={() => void load()} disabled={loading}>Refresh</button>
        </span>
      </div>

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
      {layoutMessage && <div role="status" className="topology-note">{layoutMessage}</div>}

      {stage()}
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
  mode, nodes, edges, map, visible, showClients, subjectOf, signalOf, complete, openLinkID, docked, onOpen, onFollow, onClose, onOrder,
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
    {
      key: 'medium', header: 'Medium', kind: 'text', width: 112,
      render: (row) => (
        <span className="topology-inline">{radio(row.edge.medium) && <DeviceGlyph kind="wireless" size={12} />}{mediumWords[row.edge.medium]}</span>
      ),
    },
    { key: 'evidence', header: 'Evidence', kind: 'state', width: 120, render: (row) => <Evidence confidence={row.edge.confidence} /> },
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
    { key: 'seen', header: 'Last seen', kind: 'age', render: (row) => <Age ms={row.edge.last_seen} /> },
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
            render: (row) => [nameOf(row.edge.parent_id), row.edge.parent_port, radio(row.edge.medium) ? mediumWords[row.edge.medium] : ''].filter(Boolean).join(' · '),
          }],
        }}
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
