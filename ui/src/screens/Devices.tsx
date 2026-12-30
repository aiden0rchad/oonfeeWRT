import { Fragment, useCallback, useContext, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import { api } from '../lib/api'
import { isDemo } from '../lib/mode'
import type {
  Broadcast,
  CapEffect,
  Degradation,
  Device,
  DeviceDetail,
  OverheadReport,
  ReprobeResult,
  Series,
  DeviceFunction,
  DeviceTrend,
  DeviceTrends,
  ManagementMode,
  LLDPCapabilityResult,
  RadioClientCount,
} from '../lib/api'
import { Status, Unknown, Banner, Button, Notice, DetailsPopover } from '../components/ui'
import { PanelSection, PropertyPanel, PropList, PropRow, usePanelMode } from '../components/PropertyPanel'
import { DataGrid } from '../components/DataGrid'
import { useColumnPrefs, useUrlFilters } from '../components/gridHooks'
import type { Column } from '../components/DataGrid'
import { Trend } from '../components/Trend'
import { WiFiQualityPanel } from '../components/WiFiQuality'
import { TimeChart, alignChartPoints } from '../components/Chart'
import { average, bandName, decimal, duration, loadAverage, percent, rate, rateFromBytes, axisPercent, temperature, volume, withUnit } from '../lib/format'
import { Age, Quantity } from '../components/Quantity'
import { REFRESH_MS } from '../lib/dashboardEvidence'
import { focusSubjectRow, OpenPanelContext } from '../lib/pageHeading'
import { live } from '../lib/live'
import { Unadopt } from './Unadopt'
import { Adopt } from './Adopt'
import { DeviceOverrides } from './DeviceOverrides'
import { SwitchPortsView } from './SwitchPorts'
import { WireGuardPeersView } from './WireGuardPeers'
import type { LiveStats } from '../lib/live'
import { DeviceGlyph } from '../components/DeviceGlyph'
import './Inventory.css'

export function Devices({
  devices,
  devicesLoaded = true,
  devicesError = '',
  onAdopt,
  adoptOpen = false,
  onAdoptClose,
  onChanged,
  openDeviceID = null,
  onOpenDeviceHandled,
  devicesLoadedAt,
  canOrderPorts = false,
  canSetPortAlerts = false,
  canSetPeerThresholds = false,
  onOpenPorts,
}: {
  devices: Device[]
  devicesLoaded?: boolean
  devicesError?: string
  /** Unix seconds of the last successful inventory refresh (the unit DataGrid's `GridStatus.loadedAt` takes). */
  devicesLoadedAt?: number
  onAdopt?: () => void
  /** The adoption sheet is open over the list (the path is /adopt). */
  adoptOpen?: boolean
  onAdoptClose?: () => void
  onChanged?: () => void
  /** A request from outside (the command palette) to open one device's panel. */
  openDeviceID?: number | null
  /** Called once when `openDeviceID` has been taken, so the caller can clear it. */
  onOpenDeviceHandled?: () => void
  /** Admin or owner: may correct a switch's port order (saved on the controller only). */
  canOrderPorts?: boolean
  /** The owner: may set a port's alert settings (saved on the controller only). */
  canSetPortAlerts?: boolean
  /** The owner: may set a WireGuard peer's stale threshold (saved on the controller only). */
  canSetPeerThresholds?: boolean
  /** Opens a device's ports full width (/devices/<id>/ports). */
  onOpenPorts?: (id: number) => void
}) {
  const [colPrefs, setColPrefs] = useColumnPrefs('devices')
  // The open device and its tab live in the URL (`/devices?open=3&tab=insights`),
  // so a panel can be linked and reloaded; like the filters, a change replaces
  // the history entry.
  const [{ status, open, tab }, setQuery] = useUrlFilters({ status: '', open: '', tab: '' })
  const requestedAtMount = useRef(typeof openDeviceID === 'number' ? openDeviceID : null)
  const openID = /^\d+$/.test(open) ? Number(open) : requestedAtMount.current
  const panelTab: DeviceTab = isDeviceTab(tab) ? tab : 'overview'
  const mode = usePanelMode()
  const unreachableSince = useRef<UnreachableSince>(new Map()).current
  const pageRef = useRef<HTMLDivElement>(null)
  const takenRequest = useRef<number | null>(null)
  const handled = useRef(onOpenDeviceHandled)
  handled.current = onOpenDeviceHandled
  // The device shown last, kept after closing: focus goes back to its row.
  const shown = useRef(openID)
  if (openID !== null) shown.current = openID
  const panelOpen = useRef(false)
  panelOpen.current = openID !== null
  // A change moves focus to the panel's heading: a row chosen with Enter or a click.
  const [focusRequest, setFocusRequest] = useState(0)
  // While the removal form is open the panel keeps its subject against the
  // arrow keys and previous/next: its report is the last record of what a
  // removal left on the device.
  const pinned = useRef(false)
  const show = useCallback((id: number | null, nextTab: DeviceTab | '' = '') => {
    requestedAtMount.current = null
    setQuery({ open: id === null ? '' : String(id), tab: id === null || nextTab === 'overview' ? '' : nextTab })
  }, [setQuery])
  // The panel is already present on the first render when the request is set
  // at mount; this takes a request once, including a later change, and reports it.
  useEffect(() => {
    if (typeof openDeviceID !== 'number') { takenRequest.current = null; return }
    if (takenRequest.current === openDeviceID) return
    takenRequest.current = openDeviceID
    show(openDeviceID)
    handled.current?.()
  }, [openDeviceID, show])
  // Focus goes back to the open device's row (see focusSubjectRow for a device with no row).
  const focusRow = useCallback(() => {
    const page = pageRef.current
    if (!page) return false
    const own = page.querySelector(`[data-device="${shown.current}"]`)?.closest<HTMLElement>('tr[data-row]')
    return focusSubjectRow(page, own ?? null, panelOpen.current)
  }, [])
  const [order, setOrder] = useState<number[]>([])
  const onOrder = useCallback((rows: Device[]) => setOrder(rows.map((device) => device.id)), [])
  const at = openID === null ? -1 : order.indexOf(openID)
  const step = (delta: -1 | 1) => {
    const target = order[at + delta]
    return at < 0 || target === undefined ? undefined : () => { if (!pinned.current) show(target, panelTab) }
  }
  const [search, setSearch] = useState('')
  const [trends, setTrends] = useState<DeviceTrends | null>(null)
  const [trendsError, setTrendsError] = useState('')
  // One request for every device, every five minutes (the bucket): a series
  // cannot change faster. A failed refresh keeps what is drawn and says why only
  // while there is nothing to draw.
  useEffect(() => {
    let controller: AbortController | null = null
    const load = async () => {
      controller?.abort()
      const mine = new AbortController()
      controller = mine
      try {
        const next = await api.deviceTrends(mine.signal)
        if (mine.signal.aborted) return
        setTrends(next)
        setTrendsError('')
      } catch (error) {
        if (mine.signal.aborted) return
        setTrendsError(error instanceof Error ? error.message : String(error))
      }
    }
    void load()
    const timer = setInterval(() => void load(), TREND_REFRESH_MS)
    return () => {
      clearInterval(timer)
      controller?.abort()
    }
  }, [])
  const trendOf = useMemo(() => new Map((trends?.devices ?? []).map((trend) => [trend.device_id, trend])), [trends])
  // What each kind of 24 h trend counts, once per kind, for the help under the grid.
  const trendMeanings = useMemo(() => {
    const byKind = new Map<string, string>()
    for (const trend of trends?.devices ?? []) {
      if (trend.kind && trend.meaning && !byKind.has(trend.kind)) byKind.set(trend.kind, trend.meaning)
    }
    return [...byKind].sort(([a], [b]) => a.localeCompare(b))
  }, [trends])
  // The opt-in columns' floors: the widest split and the widest row of sparklines as drawn, plus the cell's
  // padding, so a saved narrower width is clamped up to what the data needs, whatever the counts or the radio keys
  // (and the font) are. Before any is drawn (the column hidden, nothing loaded) the defaults below hold: three
  // bands and "Band unknown" with two-digit counts, and three sparklines. A fleet over the grid's windowing limit
  // draws rows as it scrolls, without re-rendering this screen, so the grid asks for a measurement too
  // (onRowsDrawn); and the widest seen is kept for as long as the data is the same, so scrolling a wide row away
  // does not narrow the column under the rows still on screen.
  const [drawnFloor, setDrawnFloor] = useState({ bands: 0, radioTrends: 0 })
  const measuredFor = useRef<{ devices: Device[]; trends: DeviceTrends | null } | null>(null)
  const measureFloors = useCallback(() => {
    const widest = (selector: string) => Math.max(0, ...Array.from(document.querySelectorAll<HTMLElement>(selector), (content) => {
      const cell = content.closest('td')
      const style = cell ? getComputedStyle(cell) : null
      // Unset (no stylesheet) reads as NaN, which would never compare equal and re-measure forever.
      const padding = style ? (parseFloat(style.paddingLeft) || 0) + (parseFloat(style.paddingRight) || 0) : 0
      // An inline split's box is its content; the sparklines' inline-flex box can be held to the cell and overflow it.
      return Math.ceil(Math.max(content.getBoundingClientRect().width, content.scrollWidth) + padding + 2)
    }))
    const drawn = { bands: widest('.dg-table .band-counts'), radioTrends: widest('.dg-table .radio-trends') }
    const same = measuredFor.current?.devices === devices && measuredFor.current?.trends === trends
    measuredFor.current = { devices, trends }
    setDrawnFloor((current) => {
      const next = same
        ? { bands: Math.max(current.bands, drawn.bands), radioTrends: Math.max(current.radioTrends, drawn.radioTrends) }
        : drawn
      return current.bands === next.bands && current.radioTrends === next.radioTrends ? current : next
    })
  }, [devices, trends])
  useLayoutEffect(measureFloors)
  const bandsWidth = Math.max(352, drawnFloor.bands)
  const radioTrendsWidth = Math.max(448, drawnFloor.radioTrends)

  const term = search.trim().toLocaleLowerCase()
  const filtered = devices.filter((device) => (!status || device.status === status) && (!term || matchesSearch(device, term)))
  // Facet counts describe the devices the search matches, so an option's number
  // is what choosing it would leave on screen.
  const searched = term ? devices.filter((device) => matchesSearch(device, term)) : devices
  const facet = DEVICE_STATES
    .map((value) => ({ value, count: searched.filter((device) => device.status === value).length }))
    .filter((option) => option.count > 0)

  const columns: Column<Device>[] = [
    {
      key: 'name',
      header: 'Name',
      render: (d) => (
        <span className="device-face" data-device={d.id}>
          <span className="ui-status device-face-dot" data-tone={faceTone(d.status)}><span className="ui-status-dot" aria-hidden /></span>
          <span className="device-face-glyph"><DeviceGlyph kind={deviceGlyph(d)} size={16} /></span>
          <strong className="device-face-name">{d.name || d.mac}</strong>
          {/* The dot is decoration: the state is a word, shown while the device is not online and read out always. */}
          {d.status === 'online'
            ? <span className="dg-sr-only device-face-state">online</span>
            : <span className="ui-status device-face-state" data-tone={faceTone(d.status)}><span className="ui-status-word">{d.status}</span></span>}
          {d.management_mode_error
            ? <span className="device-face-flag" title={d.management_mode_error}>Blocked · invalid mode</span>
            : d.management_mode === 'monitor_only' && <span className="device-face-mode" title="Observed only: excluded from configuration">Monitor only</span>}
        </span>
      ),
      sortBy: (d) => (d.name || d.mac).toLocaleLowerCase(),
    },
    {
      key: 'functions',
      header: 'Role',
      width: 224,
      render: (d) => functionNames(deviceFunctions(d)),
      sortBy: (d) => deviceFunctions(d).join(','),
    },
    {
      key: 'clients',
      header: 'Clients',
      kind: 'number',
      render: (d) => {
        const clients = d.vitals?.clients
        if (typeof clients !== 'number') return vitalGap(d, 'the poll could not count associated stations')
        return <Stale device={d}>{decimal(clients)}</Stale>
      },
      sortBy: (d) => d.vitals?.clients ?? -1,
    },
    {
      // Opt-in from Columns: in a dense row the split reads slower than the panel's aligned rows, and Clients already
      // carries the total. As wide as the longest split drawn, on one line; an opt-in column is never hidden by
      // width, and a saved narrower width is clamped up to this, so the grid scrolls to show the whole split
      // instead of cutting it.
      key: 'bands',
      header: 'Clients by band',
      width: bandsWidth,
      minWidth: bandsWidth,
      defaultHidden: true,
      render: (d) => <BandCounts device={d} />,
    },
    {
      // D16 settled by Phase 26: CPU on the face. Where a device has no CPU figure the cell says why and keeps
      // its load average beside it, so nothing the face showed before is lost.
      key: 'cpu',
      header: 'CPU',
      kind: 'number',
      priority: 2,
      width: 168,
      render: (d) => <CPUCell device={d} />,
      sortBy: (d) => d.vitals?.cpu_state === 'measured' && typeof d.vitals.cpu_pct === 'number' ? d.vitals.cpu_pct : -1,
    },
    {
      // Phase 32: the hottest valid thermal zone. No colour: what is hot depends on the chip, so a temperature
      // alert rule (Alerts) carries the owner's own limit rather than the face guessing one. Kept, like CPU, while
      // the table is narrow; the sparkline gives way first.
      key: 'temp',
      header: 'Temp',
      kind: 'number',
      priority: 2,
      width: 104,
      render: (d) => <TempCell device={d} />,
      sortBy: (d) => d.vitals?.temp_state === 'measured' && typeof d.vitals.temp_c === 'number' ? d.vitals.temp_c : -Infinity,
      // No figure sorts after every reading either way: a temperature can be below zero, so no sentinel value works.
      sortLast: (d) => !(d.vitals?.temp_state === 'measured' && typeof d.vitals.temp_c === 'number'),
    },
    {
      key: 'load',
      header: 'Load',
      kind: 'number',
      defaultHidden: true,
      render: (d) => {
        const load = d.vitals?.load1
        if (typeof load !== 'number') return vitalGap(d, 'the device did not report its load average')
        return <Stale device={d}>{loadAverage(load)}</Stale>
      },
      sortBy: (d) => d.vitals?.load1 ?? -1,
    },
    {
      key: 'memory',
      header: 'Memory',
      kind: 'number',
      render: (d) => {
        const used = d.vitals?.mem_pct
        if (typeof used !== 'number') return vitalGap(d, 'the device did not report its memory total')
        return <Stale device={d}>{used >= MEMORY_WARN ? <span className="device-warn">{percent(used)}</span> : percent(used)}</Stale>
      },
      sortBy: (d) => d.vitals?.mem_pct ?? -1,
    },
    {
      key: 'uptime',
      header: 'Uptime',
      kind: 'age',
      width: 112,
      priority: 2,
      render: (d) => {
        if (!d.vitals) return vitalGap(d, '')
        // Everything this row shows is the last successful poll: when the
        // device is not online, say how old that is instead of an uptime.
        if (d.status !== 'online') return <Age seconds={d.vitals.as_of} prefix="polled " />
        if (typeof d.vitals.uptime_s !== 'number') return vitalGap(d, 'the device did not report its uptime')
        return duration(d.vitals.uptime_s)
      },
      sortBy: (d) => d.vitals?.uptime_s ?? -1,
    },
    {
      key: 'trend',
      header: 'Trend, 24 h',
      // The first to give way on a narrow table: the panel's Insights tab draws the same series at full size.
      priority: 3,
      width: 128,
      minWidth: 120,
      render: (d) => <DeviceTrendCell device={d} trend={trendOf.get(d.id)} loaded={trends !== null} error={trendsError} />,
    },
    {
      // Opt-in beside the total's trend: one line per radio under its stable key, never relabelled by band.
      // As wide as the device with the most radios draws them, and never narrower, saved widths included; the
      // panel's Insights tab draws every radio at full size.
      key: 'radioTrends',
      header: 'Clients per radio, 24 h',
      width: radioTrendsWidth,
      minWidth: radioTrendsWidth,
      defaultHidden: true,
      render: (d) => <RadioTrendsCell device={d} trend={trendOf.get(d.id)} loaded={trends !== null} error={trendsError} />,
    },
    {
      key: 'fw',
      header: 'Firmware',
      defaultHidden: true,
      render: (d) => d.firmware || <Unknown why="not read yet" />,
      sortBy: (d) => d.firmware,
    },
    {
      key: 'host',
      header: 'Address',
      kind: 'ip',
      defaultHidden: true,
      render: (d) => d.host || <Unknown why="the device has not reported an address" />,
      sortBy: (d) => d.host,
    },
    {
      key: 'seen',
      header: 'Last seen',
      kind: 'age',
      defaultHidden: true,
      render: (d) =>
        d.last_seen ? <Age seconds={d.last_seen} /> : <Unknown why="this device has never been polled successfully" />,
      sortBy: (d) => d.last_seen ?? 0,
    },
  ]

  const listed = openID === null ? undefined : devices.find((device) => device.id === openID)
  const openKey = listed?.mac ?? null

  return (
    <div ref={pageRef} className="inventory-page">
      <DataGrid
        tableLabel="Managed devices"
        noun="devices"
        count={devicesLoaded ? inventorySummary(filtered, devices.length) : undefined}
        totalRows={devicesLoaded ? filtered.length : undefined}
        rows={filtered}
        columns={columns}
        rowKey={(d) => d.mac}
        onRowClick={(d) => {
          if (pinned.current && d.id !== openID) return
          show(d.id, d.id === openID ? panelTab : '')
          setFocusRequest((n) => n + 1)
        }}
        prefs={colPrefs}
        onPrefsChange={setColPrefs}
        onRowsDrawn={measureFloors}
        search={{ value: search, onChange: setSearch, label: 'Search devices' }}
        // Counts are over the whole inventory, narrowed by the search box only.
        filters={{
          counted: 'all',
          fields: [{ key: 'status', label: 'Status', options: facet, selected: status, onChange: (value) => setQuery({ status: value }) }],
        }}
        status={{
          loading: !devicesLoaded && !devicesError,
          error: devicesError || undefined,
          onRetry: () => onChanged?.(),
          loadedAt: devicesLoaded ? devicesLoadedAt : undefined,
          staleAfter: 2 * REFRESH_MS / 1000,
        }}
        // One Adopt button, always in the toolbar: the same element before the
        // inventory arrives and after, so focus placed on it is not lost.
        action={onAdopt ? <Button onClick={onAdopt}>Adopt a device</Button> : undefined}
        empty="No devices have been adopted."
        list={{
          state: { header: 'State', render: (d) => <Status value={d.status} /> },
          facts: [{ header: 'Clients, CPU and functions', render: phoneFacts, wide: true }],
        }}
        panel={{
          key: adoptOpen ? null : openKey,
          docked: mode === 'docked',
          onFollow: (d) => { if (!pinned.current) show(d.id, panelTab) },
          onClose: () => show(null),
          onOrder,
        }}
      />
      {trendMeanings.length > 0 && !colPrefs.hidden.includes('trend') && (
        <div className="inventory-foot">
          <DetailsPopover triggerLabel="How are the trends counted?" title="How the 24 h trends are counted">
            <dl className="inventory-foot-terms">
              {trendMeanings.map(([kind, meaning]) => (
                <div key={kind}><dt>{kind === 'device_clients' ? 'Access points' : 'Gateways'}</dt><dd>{meaning}</dd></div>
              ))}
            </dl>
            <p>Each point is a five-minute average. A period without a complete count is left empty; it is never drawn as zero.</p>
          </DetailsPopover>
        </div>
      )}
      {adoptOpen && <Adopt onAdopted={() => onChanged?.()} onClose={() => onAdoptClose?.()} />}
      {openID !== null && !adoptOpen && (
        <DeviceDetailPanel
          unreachableSince={unreachableSince}
          key="device-panel"
          id={openID}
          listed={listed}
          tab={panelTab}
          canOrderPorts={canOrderPorts}
          canSetPortAlerts={canSetPortAlerts}
          canSetPeerThresholds={canSetPeerThresholds}
          onOpenPorts={onOpenPorts && (() => onOpenPorts(openID))}
          onTab={(next) => show(openID, next)}
          onPrevious={step(-1)}
          onNext={step(1)}
          onPinned={(value) => { pinned.current = value }}
          focusRow={focusRow}
          focusRequest={focusRequest}
          onClose={() => show(null)}
          onChanged={() => onChanged?.()}
          onRemoved={() => {
            pinned.current = false
            show(null)
            onChanged?.()
          }}
        />
      )}
    </div>
  )
}

export type DeviceTab = 'overview' | 'insights' | 'ports' | 'wireguard' | 'manage'
/** Ports is listed only for a device with a switch the controller can read (`switch_ports`). WireGuard is listed for
 *  every device, since "no WireGuard on this router" is itself a reading. */
const DEVICE_TABS: { id: DeviceTab; label: string }[] = [
  { id: 'overview', label: 'Overview' },
  { id: 'insights', label: 'Insights' },
  { id: 'ports', label: 'Ports' },
  { id: 'wireguard', label: 'WireGuard' },
  { id: 'manage', label: 'Manage' },
]
function isDeviceTab(value: string): value is DeviceTab {
  return DEVICE_TABS.some((tab) => tab.id === value)
}

const DEVICE_STATES: Device['status'][] = ['online', 'offline', 'pending', 'paused', 'unknown']
/** Memory use at or above this share is drawn in the warning colour. */
const MEMORY_WARN = 90
/** CPU use at or above this share is drawn in the warning colour. */
const CPU_WARN = 90

const CPU_WORD = { settling: 'next poll', unavailable: 'unavailable' } as const

/** A CPU share, in the warning colour from CPU_WARN. */
function cpuShare(pct: number) {
  return pct >= CPU_WARN ? <span className="device-warn">{percent(pct)}</span> : percent(pct)
}

/**
 * The CPU state word for a reading with no figure, its reason behind it: "next poll" while the first reading
 * after a start, restart or gap waits for a second, "unavailable" when the router refused or lacks the read.
 * Never 0.
 */
function CPUGap({ state, reason }: { state: 'settling' | 'unavailable'; reason?: string }) {
  const why = reason || (state === 'settling'
    ? 'CPU use is the change between two readings; it follows on the next poll'
    : 'the router could not read /proc/stat')
  return <Unknown label={CPU_WORD[state]} why={why} />
}

/** The face's CPU cell: the share when measured, else why not, with the load average beside it. */
function CPUCell({ device }: { device: Device }) {
  const v = device.vitals
  if (!v) return vitalGap(device, 'the device did not report CPU use')
  if (v.cpu_state === 'measured' && typeof v.cpu_pct === 'number') return <Stale device={device}>{cpuShare(v.cpu_pct)}</Stale>
  const load = typeof v.load1 === 'number'
    ? <span className="device-cpu-load" title="One-minute load average, shown while there is no CPU figure">load {loadAverage(v.load1)}</span>
    : null
  if (v.cpu_state === 'settling' || v.cpu_state === 'unavailable') {
    return <Stale device={device}><span className="device-cpu-gap"><CPUGap state={v.cpu_state} reason={v.cpu_reason} />{load}</span></Stale>
  }
  // Not read by this poll or this controller: the load average alone, as before Phase 26.
  return load ? <Stale device={device}>{load}</Stale> : vitalGap(device, 'the device reported neither CPU use nor its load average')
}

const TEMP_WORD = { waiting: 'next poll', unavailable: 'unavailable' } as const

/** The temperature word for a reading with no figure, its reason behind it. Never 0. */
function TempGap({ state, reason }: { state: 'waiting' | 'unavailable'; reason?: string }) {
  const why = reason || (state === 'waiting'
    ? 'the thermal zones were listed on this poll; the first reading follows on the next'
    : 'the router gave no usable temperature')
  return <Unknown label={TEMP_WORD[state]} why={why} />
}

/** "54 °C", titled with the zone it came from. */
function tempFigure(celsius: number, sensor?: string) {
  return sensor ? <span title={`Hottest thermal zone: ${sensor}`}>{temperature(celsius)}</span> : temperature(celsius)
}

/** The face's temperature cell: the hottest zone when measured, else why not. */
function TempCell({ device }: { device: Device }) {
  const v = device.vitals
  if (!v) return vitalGap(device, 'the device did not report a temperature')
  if (v.temp_state === 'measured' && typeof v.temp_c === 'number') return <Stale device={device}>{tempFigure(v.temp_c, v.temp_sensor)}</Stale>
  if (v.temp_state === 'waiting' || v.temp_state === 'unavailable') return <Stale device={device}><TempGap state={v.temp_state} reason={v.temp_reason} /></Stale>
  return vitalGap(device, 'this controller or poll did not read the temperature')
}
/** The trend series are 5-minute buckets, so asking more often returns the same data. */
const TREND_REFRESH_MS = 5 * 60_000

/**
 * "7 devices · 5 online · 1 offline": the total, then only the states that have
 * devices. While a search or filter narrows the list it says how many match out
 * of the whole ("1 of 4 devices · 1 offline"), and the states are those of the
 * matching rows.
 */
function inventorySummary(shown: Device[], total: number): string {
  const noun = total === 1 ? 'device' : 'devices'
  const parts = [shown.length === total
    ? `${decimal(total)} ${noun}`
    : `${decimal(shown.length)} of ${decimal(total)} ${noun}`]
  for (const state of DEVICE_STATES) {
    const n = shown.filter((device) => device.status === state).length
    if (n > 0) parts.push(`${decimal(n)} ${state}`)
  }
  return parts.join(' · ')
}

function matchesSearch(device: Device, term: string): boolean {
  // The function keys ("ap") are searchable next to their labels ("Access point").
  return [device.name, device.mac, device.host, device.firmware, functionNames(deviceFunctions(device)), deviceFunctions(device).join(' '), managementModeName(device.management_mode)]
    .some((value) => value.toLocaleLowerCase().includes(term))
}

function faceTone(status: Device['status']): 'neutral' | 'warning' | 'critical' | 'paused' | 'unknown' {
  return status === 'online' ? 'neutral' : status === 'offline' ? 'critical' : status === 'pending' ? 'warning' : status === 'paused' ? 'paused' : 'unknown'
}

/** A vital the row cannot show, with the reason that fits the case. Never 0, never a bare dash. */
function vitalGap(device: Device, missing: string) {
  if (device.vitals === undefined) return <Unknown why="this controller version does not report device vitals" />
  if (device.vitals === null) {
    return <Unknown why={device.status === 'paused'
      ? 'polling of this device is paused, so it has not been polled since the controller started'
      : 'this device has not been polled successfully since the controller started'} />
  }
  return <Unknown why={missing || 'the device did not report this'} />
}

/**
 * A value from the last successful poll. While the device is not online it is
 * old, so it is muted, and it says how old: in the tooltip and, for assistive
 * technology, in text that follows the value.
 */
function Stale({ device, children }: { device: Device; children: ReactNode }) {
  if (device.status === 'online') return <>{children}</>
  return (
    <span className="device-stale" title={device.status === 'paused' ? 'From the last successful poll; polling of this device is paused.' : 'From the last successful poll; the device is not online now.'}>
      {children}
      {device.vitals && <span className="dg-sr-only">, <Age seconds={device.vitals.as_of} prefix="last polled " /></span>}
    </span>
  )
}

/**
 * Line two of a phone row, given the whole width: the client count, CPU use, then the functions. CPU is the share
 * when measured; otherwise the CPU state word (the trigger for its reason) with the load average beside it, so a
 * refused read never looks like a device that was never asked; or the load average alone where CPU was not read.
 * The functions come last because they are the fact the line may cut; the panel names them too. While the device
 * is not online the line says how old its figures are instead.
 */
function phoneFacts(device: Device) {
  const sep = <span aria-hidden="true"> · </span>
  const functions = functionNames(deviceFunctions(device))
  if (device.status !== 'online') {
    return <span className="phone-facts">{device.vitals ? <Age seconds={device.vitals.as_of} prefix="polled " /> : vitalGap(device, '')}{sep}<span>{functions}</span></span>
  }
  const v = device.vitals
  const clients = v?.clients
  const count = typeof clients !== 'number'
    ? <span className="unknown-fact">{vitalGap(device, 'the poll could not count associated stations')} clients</span>
    : `${decimal(clients)} ${clients === 1 ? 'client' : 'clients'}`
  const load = v && typeof v.load1 === 'number'
    ? <span title="One-minute load average, shown while there is no CPU figure">load {loadAverage(v.load1)}</span>
    : null
  let cpu: ReactNode = load
  if (v?.cpu_state === 'measured' && typeof v.cpu_pct === 'number') cpu = <span>CPU {cpuShare(v.cpu_pct)}</span>
  else if (v?.cpu_state === 'settling' || v?.cpu_state === 'unavailable') {
    cpu = <><span>CPU <CPUGap state={v.cpu_state} reason={v.cpu_reason} /></span>{load && <>{sep}{load}</>}</>
  }
  const temp = v?.temp_state === 'measured' && typeof v.temp_c === 'number' ? <span>{temperature(v.temp_c)}</span> : null
  return <span className="phone-facts"><span>{count}</span>{cpu && <>{sep}{cpu}</>}{temp && <>{sep}{temp}</>}{sep}<span>{functions}</span></span>
}

const BAND_ORDER = ['2g', '5g', '6g', '']

/** Stations per band, summed over radios that share one, in frequency order; a radio whose band is not established counts under ''. */
function bandTotals(radios: RadioClientCount[]) {
  const totals = new Map<string, { clients: number; keys: string[] }>()
  for (const radio of radios) {
    const band = radio.band ?? ''
    const total = totals.get(band) ?? { clients: 0, keys: [] }
    total.clients += radio.clients
    total.keys.push(radio.radio_key)
    totals.set(band, total)
  }
  return BAND_ORDER.filter((band) => totals.has(band)).map((band) => ({ band, ...totals.get(band)! }))
}

const NO_SPLIT = "The last check couldn't count or assign clients to radios across all Wi‑Fi networks."
const BAND_NOT_ESTABLISHED = "The radio's band couldn't be established from its settings or its reported frequency."

/** The reason a device has no per-band split, or null when it has one. */
function bandGap(device: Device | undefined, inline = false) {
  if (!device) return <Unknown inline={inline} why="No poll of this device has been listed yet." />
  const vitals = device.vitals
  if (!vitals) return inline ? <Unknown inline why="No poll of this device has succeeded since the controller started." /> : vitalGap(device, '')
  if (vitals.radio_clients === undefined) return <Unknown inline={inline} why="This controller version does not report clients per band." />
  if (vitals.radio_clients === null) return inline ? <Unknown inline why={NO_SPLIT} /> : vitalGap(device, NO_SPLIT)
  if (vitals.radio_clients.length === 0) return <Unknown inline={inline} why="No access point interface was broadcasting at the last poll." />
  return null
}

/** The face's per-band counts: "2.4 GHz: 2 · 5 GHz: 3", from the last poll. Access points only. */
function BandCounts({ device }: { device: Device }) {
  if (!deviceFunctions(device).includes('ap')) return null
  const gap = bandGap(device)
  if (gap) return gap
  const totals = bandTotals(device.vitals!.radio_clients!)
  return (
    <Stale device={device}>
      <span className="band-counts">
        {totals.map(({ band, clients }, index) => (
          <span key={band} className="band-count">
            {index > 0 && <span className="band-count-sep"> · </span>}
            <span className="band-count-band">{bandName(band) ?? <Unknown label="Band unknown" why={BAND_NOT_ESTABLISHED} />}:</span>{' '}
            <span className="band-count-n">{decimal(clients)}</span>
          </span>
        ))}
      </span>
    </Stale>
  )
}

/**
 * The panel's per-band counts, one row per band, naming the radios behind each. Headed by the time of the poll
 * they come from: the panel's live client total can be newer, so the two must not read as one reading. Old counts
 * keep full contrast; their age is printed, not implied by muting.
 */
function BandBreakdown({ listed }: { listed?: Device }) {
  const gap = bandGap(listed, true)
  if (gap) return <PropList><PropRow label="Bands">{gap}</PropRow></PropList>
  return (
    <>
      <p className="band-breakdown-age"><Age seconds={listed!.vitals!.as_of} prefix="Last polled " /></p>
      <PropList>
        {bandTotals(listed!.vitals!.radio_clients!).map(({ band, clients, keys }) => (
          <PropRow key={band} label={bandName(band) ?? 'Band unknown'}>
            {decimal(clients)} {clients === 1 ? 'client' : 'clients'}
            <span className="band-count-radios"> · {keys.join(', ')}</span>
            {!band && <div><Unknown inline why={BAND_NOT_ESTABLISHED} /></div>}
          </PropRow>
        ))}
      </PropList>
    </>
  )
}

/** The last band a radio reported, for a note beside its history; null when none was established. */
function lastReportedBand(key: string, radios: RadioClientCount[] | null | undefined) {
  return bandName(radios?.find((radio) => radio.radio_key === key)?.band) ?? null
}

/** Stations per radio over 24 h, one sparkline per stable radio key. Access points only. */
function RadioTrendsCell({ device, trend, loaded, error }: { device: Device; trend: DeviceTrend | undefined; loaded: boolean; error: string }) {
  if (!deviceFunctions(device).includes('ap')) return null
  if (!trend) {
    if (error) return <Unknown why={`the 24 h trends could not be loaded: ${error}`} />
    if (!loaded) return null
    return <Unknown why="the trends response has no entry for this device yet; it refreshes every five minutes" />
  }
  if (!trend.radios?.length) return <Unknown why="no per-radio client counts were stored in the last 24 hours" />
  const name = device.name || device.mac
  return (
    <span className="radio-trends">
      {trend.radios.map((radio) => {
        const band = lastReportedBand(radio.radio_key, device.vitals?.radio_clients)
        return (
          <span key={radio.radio_key} className="radio-trend">
            <span className="radio-trend-key" aria-hidden="true">{radio.radio_key}</span>
            <Trend
              className="radio-trend-line"
              values={radio.values}
              empty={<Unknown why={`no samples for ${radio.radio_key} in the last 24 hours`} />}
              label={({ min, max, count }) => `Average clients on ${radio.radio_key} of ${name}${band ? ` (last reported band ${band})` : ''}, last 24 hours in five-minute averages: between ${average(min)} and ${average(max)} over ${decimal(count)} ${count === 1 ? 'sample' : 'samples'}`}
            />
          </span>
        )
      })}
    </span>
  )
}

function DeviceTrendCell({ device, trend, loaded, error }: { device: Device; trend: DeviceTrend | undefined; loaded: boolean; error: string }) {
  const name = device.name || device.mac
  if (!trend) {
    if (error) return <Unknown why={`the 24 h trends could not be loaded: ${error}`} />
    if (!loaded) return null
    return <Unknown why="the trends response has no entry for this device yet; it refreshes every five minutes" />
  }
  if (trend.kind === null) {
    const reason = trend.reason || 'this device has no trend'
    return <span className="device-trend-none" title={reason}><span className="dg-sr-only">No trend: {reason}</span></span>
  }
  const gateway = trend.kind === 'iface_rx_bps'
  const figure = (value: number) => gateway ? rate(value, trend.unit === 'bytes/s' ? 'B/s' : trend.unit) : average(value)
  return (
    <Trend
      values={trend.values}
      empty={<Unknown why="no samples in the last 24 hours" />}
      label={({ min, max, count }) => `${gateway ? `Download rate on the WAN of ${name}` : `Average clients on ${name}`}, last 24 hours in five-minute averages: between ${figure(min)} and ${figure(max)} over ${decimal(count)} ${count === 1 ? 'sample' : 'samples'}${trend.meaning ? `. ${trend.meaning}` : ''}`}
    />
  )
}

export function deviceGlyph(device: Pick<Device, 'functions' | 'role'>): 'gateway' | 'ap' | 'switch' | 'unknown' {
  const functions = deviceFunctions(device)
  return functions.includes('gateway') ? 'gateway' : functions.includes('ap') ? 'ap' : functions.includes('switch') ? 'switch' : 'unknown'
}

type ChartRange = 1 | 24 | 168
const rangeLabel = (value: ChartRange) => (value === 1 ? '1 hour' : value === 24 ? '1 day' : '1 week')

/** The newest failed poll the live channel reported, per device. The screen that lists the devices holds it, so it
 *  outlives the panel: compared with the list row's own poll time, an old entry stops mattering once the list has a
 *  newer poll. */
export type UnreachableSince = Map<number, number>

/**
 * The device panel (design direction 4.3): Overview, Insights and Manage in a
 * property panel. Docked beside the list from 1280 px, a modal overlay or a
 * full-screen sheet below that.
 *
 * While it is open it holds a FOCUS on the device, re-posted on a timer. That
 * is what raises the poll rate from 60 s to 5-10 s, and it is deliberately a
 * lease rather than an acquire/release pair: a closed laptop lid never runs
 * cleanup, and a focus that had to be explicitly released would pin a router at
 * the fast rate forever.
 *
 * One panel instance follows a changing `id` (previous, next, the arrow keys),
 * so focus and the live region stay with it; everything about the device is
 * reloaded for the new id.
 */
export function DeviceDetailPanel({
  id,
  listed,
  tab: tabProp,
  onTab,
  onPrevious,
  onNext,
  onPinned,
  focusRow,
  focusRequest,
  onClose,
  onChanged,
  onRemoved,
  unreachableSince,
  extra,
  canOrderPorts = false,
  canSetPortAlerts = false,
  canSetPeerThresholds = false,
  onOpenPorts,
  watch = true,
}: {
  id: number
  /** The device's row in the list, if there is one: its name heads the panel while the detail loads. */
  listed?: Device
  /** The open tab. Without it the panel keeps its own (Topology). */
  tab?: DeviceTab
  onTab?: (tab: DeviceTab) => void
  /** Previous and next device in the list; missing at either end, or where there is no list. */
  onPrevious?: () => void
  onNext?: () => void
  /** True while the removal form is open: the panel must keep its subject. */
  onPinned?: (pinned: boolean) => void
  focusRow?: () => boolean
  focusRequest?: number
  onClose: () => void
  onChanged: () => void
  onRemoved: () => void
  /** Failed polls seen while any panel of this list was open: see `UnreachableSince`. */
  unreachableSince: UnreachableSince
  /** A screen's own section for this device, at the foot of Overview (Topology: where it connects). */
  extra?: ReactNode
  /** Admin or owner: the Ports tab offers to correct the port order. */
  canOrderPorts?: boolean
  /** The owner: the Ports tab offers a port's alert settings. */
  canSetPortAlerts?: boolean
  /** The owner: the WireGuard tab offers a peer's stale threshold. */
  canSetPeerThresholds?: boolean
  /** Opens this device's ports full width; without it the Ports tab has no such link (Topology). */
  onOpenPorts?: () => void
  /** False: read the stored detail only, never subscribe, so opening the panel cannot raise the device's poll rate (the rack). */
  watch?: boolean
}) {
  const [ownTab, setOwnTab] = useState<DeviceTab>('overview')
  const requestedTab = tabProp ?? ownTab
  const selectTab = (next: string) => {
    if (!isDeviceTab(next)) return
    if (onTab) onTab(next)
    else setOwnTab(next)
  }
  const [range, setRange] = useState<ChartRange>(1)
  const [removing, setRemoving] = useState(false)
  const [detail, setDetail] = useState<DeviceDetail | null>(null)
  const [series, setSeries] = useState<Record<string, string[]>>({})
  const [overhead, setOverhead] = useState<OverheadReport | null>(null)
  const [stats, setStats] = useState<LiveStats | null>(null)
  // Unix seconds of the newest failed poll the live channel reported, so the
  // list's counts from before it are not shown as current (see `polled`).
  // Kept per device beyond the panel (`unreachableSince`): closing and
  // reopening before the list refreshes must not bring the counts back.
  const [unreachableAt, setUnreachableAt] = useState<number | null>(() => unreachableSince.get(id) ?? null)
  const [err, setErr] = useState('')
  const [seriesErr, setSeriesErr] = useState('')
  const loadGeneration = useRef(0)
  const activeDeviceID = useRef(id)
  activeDeviceID.current = id
  // The top bar names the open device ("Devices / <name>") and links back, which closes this.
  const reportOpen = useContext(OpenPanelContext)
  const closePanel = useRef(onClose)
  closePanel.current = onClose
  useEffect(() => {
    reportOpen({ device: id, close: () => closePanel.current() })
    return () => reportOpen(null)
  }, [id, reportOpen])

  // A removal belongs to one device: a new subject (a palette request) drops it.
  useEffect(() => setRemoving(false), [id])
  // A running router action pins the subject too: moving to another device
  // would unmount the action and lose its receipt or error.
  const [running, setRunning] = useState(0)
  const onBusy = useCallback((busy: boolean) => setRunning((n) => Math.max(0, n + (busy ? 1 : -1))), [])
  const pin = useRef(onPinned)
  pin.current = onPinned
  useEffect(() => {
    pin.current?.(removing || running > 0)
  }, [removing, running])
  // Closed mid-removal (or mid-action) must not leave the list pinned to nothing.
  useEffect(() => () => pin.current?.(false), [])

  // Provenance per INTERFACE, not per SSID.
  //
  // Keyed on the interface because two BSSes can carry the same SSID and have
  // different owners — which is exactly the case an SSID-keyed lookup got
  // wrong. Joining the live AP list to the detail response on the SSID string
  // was the same mistake in the other direction.
  const originOf = new Map((detail?.broadcasting ?? []).map((b) => [b.iface, b] as const))

  // Hoisted out of the effect so a re-probe can refresh the pane: a probe
  // rewrites the capability record, and leaving the panel showing the previous
  // one is how "I pressed re-probe and nothing happened" happens.
  const load = useCallback(async () => {
    // A re-probe, rename or ACL step that finishes after the subject changed
    // calls the old device's load: it must neither show that device nor
    // discard the new device's load.
    if (activeDeviceID.current !== id) return
    const generation = ++loadGeneration.current
    const [detailResult, seriesResult] = await Promise.allSettled([api.device(id), api.deviceSeries(id)])
    if (generation !== loadGeneration.current) return
    if (detailResult.status === 'fulfilled') {
      setErr('')
      setDetail(detailResult.value)
      // Not fatal: a device in the inventory but not yet polled has no
      // overhead to report, which is a real state rather than zero cost.
      api
        .overhead(id)
        .then((report) => {
          if (generation === loadGeneration.current) setOverhead(report)
        })
        // A device with no poller (paused, or not polled yet) has no overhead:
        // the section goes rather than showing the cost of a poller that is gone.
        .catch(() => {
          if (generation === loadGeneration.current) setOverhead(null)
        })
    } else {
      setErr(detailResult.reason instanceof Error ? detailResult.reason.message : String(detailResult.reason))
    }
    if (seriesResult.status === 'fulfilled') {
      setSeries(seriesResult.value.series)
      setSeriesErr('')
    } else {
      setSeriesErr(seriesResult.reason instanceof Error ? seriesResult.reason.message : String(seriesResult.reason))
    }
  }, [id])

  const refresh = useCallback(async () => {
    await load()
    onChanged()
  }, [load, onChanged])

  useEffect(() => {
    let alive = true
    loadGeneration.current++
    setDetail(null)
    setSeries({})
    setOverhead(null)
    setStats(null)
    setUnreachableAt(unreachableSince.get(id) ?? null)
    setErr('')
    setSeriesErr('')
    load()

    // Watching the device IS the focus. The server reference-counts it on the
    // subscription, so closing this panel — or closing the tab, or losing the
    // network — releases it exactly. The renewal timer this replaced could only
    // ever approximate that.
    // The rack view passes watch={false}: its panel reads stored state only and never focuses the device.
    const unwatch = watch ? live.watch(id) : () => {}
    const off = live.on((msg) => {
      if (!alive) return
      if (msg.type === 'stats' && (msg as LiveStats).device_id === id) {
        setStats(msg as LiveStats)
      }
      // A failed poll ends the last frame's claims at once, rather than at
      // the end of its 30 s window.
      if (msg.type === 'device.unreachable' && msg.device_id === id && typeof msg.ts === 'number') {
        const ts = msg.ts
        setStats((current) => (current && current.ts > ts ? current : null))
        unreachableSince.set(id, Math.max(unreachableSince.get(id) ?? 0, ts))
        setUnreachableAt(unreachableSince.get(id)!)
      }
    })
    // The slower things — the series index and the overhead totals — still come
    // from REST, because they change on the scale of minutes and pushing them
    // would be noise.
    const refresh = setInterval(load, 30_000)
    return () => {
      alive = false
      off()
      unwatch()
      clearInterval(refresh)
      loadGeneration.current++
    }
  }, [id, load, watch])

  // A WebSocket frame is a timestamped observation, not a permanent lease on
  // the word "live". If the socket or controller disappears, fall back to the
  // durable device state rather than showing old stations as associated now.
  useEffect(() => {
    if (!stats) return
    const now = Date.now()
    const delay = (stats.ts + 30) * 1000 - now
    if (delay <= 0 || stats.ts * 1000 > now + 30_000) {
      setStats(null)
      return
    }
    const timer = window.setTimeout(() => {
      setStats((current) => (current === stats ? null : current))
    }, delay)
    return () => window.clearTimeout(timer)
  }, [stats])

  // The row's name heads the panel while the detail loads, so the subject is
  // never "Device" when the list already knows what it is.
  const row = listed?.id === id ? listed : undefined
  // The list's client total, band split and CPU figure, unless a failed poll
  // reported since is newer than the poll they come from: the server has
  // withdrawn them, and the list on screen may not have been refreshed yet.
  const withdrawn = row?.vitals && unreachableAt !== null && row.vitals.as_of <= unreachableAt
  const polled = withdrawn && row?.vitals
    ? { ...row, vitals: { ...row.vitals, clients: null, radio_clients: null,
        ...(row.vitals.cpu_state === 'measured' ? { cpu_pct: null, cpu_state: 'settling' as const,
          cpu_reason: 'the router did not answer the last poll, so there is no current CPU reading; the figure follows two answered polls later' } : {}),
        ...(row.vitals.temp_state === 'measured' ? { temp_c: null, temp_state: 'unavailable' as const,
          temp_reason: 'the router did not answer the last poll, so there is no current temperature' } : {}) } }
    : row
  const face = detail ?? row
  const name = face ? face.name || face.mac : 'Device'
  // A paused device has no poller, so a live frame that is still in its 30 s
  // window describes the time before the pause, not now.
  const status = detail ? (detail.status === 'paused' ? 'paused' : stats ? 'online' : detail.status) : face?.status
  const meta = face && <>
    {status && <Status value={status} />}
    <span>{functionNames(deviceFunctions(face))}</span>
  </>
  // Removing, or a router action still running: the subject stays put.
  const held = removing || running > 0
  const panelProps = {
    name,
    glyph: face ? <DeviceGlyph kind={deviceGlyph(face)} size={20} /> : undefined,
    meta,
    stepper: { noun: 'device', onPrevious: held ? undefined : onPrevious, onNext: held ? undefined : onNext },
    onClose,
    focusRow,
    focusRequest,
  }
  // A device with no readable switch has no Ports tab; a link to it lands on Overview.
  const hasPorts = Boolean(face?.switch_ports)
  const tab: DeviceTab = requestedTab === 'ports' && !hasPorts ? 'overview' : requestedTab
  const tabs = DEVICE_TABS.filter((t) => t.id !== 'ports' || hasPorts)
    .map((t) => ({ ...t, href: `/devices?open=${id}${t.id === 'overview' ? '' : `&tab=${t.id}`}` }))

  // Only when there is nothing to show. A panel that has loaded keeps its
  // content and carries the error above it — the rule App, Logs and Clients all
  // state: keep the last good data on screen, because blanking it on one
  // dropped request is its own kind of lie.
  if (err && !detail) {
    return (
      <PropertyPanel {...panelProps}>
        <div role="alert">
          <Banner tone="critical">{err}</Banner>
        </div>
      </PropertyPanel>
    )
  }
  if (!detail) {
    return (
      <PropertyPanel {...panelProps}>
        <div role="status" className="panel-vitals-note">Loading…</div>
      </PropertyPanel>
    )
  }

  if (removing) {
    return (
      // Titled "Remove <name>" as the removal dialog was before the panel.
      <PropertyPanel {...panelProps} name={`Remove ${detail.name || detail.mac}`}>
        <Unadopt
          deviceID={id}
          deviceName={detail.name || detail.mac}
          onDone={onRemoved}
          onCancel={() => setRemoving(false)}
        />
      </PropertyPanel>
    )
  }

  const quirks = detail.capabilities?.Quirks ?? []
  const degradations = detail.degraded ?? []
  const standingDegradations = degradations.filter(
    (g) => g.permanent && ['permission', 'unsupported', 'device'].includes(g.cause),
  )
  const currentPollFailures = degradations.filter((g) => !standingDegradations.includes(g))
  const degradationRow = (g: Degradation) => (
    <div
      key={g.call}
      style={{
        fontSize: 11,
        color: 'var(--text-secondary)',
        borderLeft: `2px solid ${standingDegradations.includes(g) ? 'var(--warning)' : 'var(--critical)'}`,
        paddingLeft: 8,
      }}
    >
      <code style={{ color: 'var(--text-primary)' }}>{g.call}</code> — {g.error}
      <div style={{ color: 'var(--text-muted)' }}>
        Cause: {g.cause || 'unknown'}
        {g.status && ` · ubus ${g.status.name} (${g.status.code})`}
      </div>
      {g.costs && <div>{g.costs}</div>}
    </div>
  )
  const wanKey =
    detail.wan_interface === undefined
      ? detail.interfaces.find((i) => i === 'wan') ??
        detail.interfaces.find((i) => i.startsWith('eth')) ??
        detail.interfaces[0]
      : detail.wan_interface ?? undefined
  const foreign = stats ? stats.aps.filter((ap) => originOf.get(ap.iface)?.origin === 'foreign') : []
  // Nothing is recorded while a device is paused, so the shared "telemetry is
  // written every five minutes" would tell the operator to wait for nothing.
  const pausedEmpty = detail.status === 'paused'
    ? 'Nothing in this window — polling of this device is paused, so nothing is recorded until it is resumed'
    : undefined

  const overview = <>
    <PanelSection><PanelVitals stats={detail.status === 'paused' ? null : stats} listed={polled} /></PanelSection>
    {deviceFunctions(detail).includes('ap') && (
      <PanelSection title="Clients by band">
        <BandBreakdown listed={polled} />
      </PanelSection>
    )}
    {deviceFunctions(detail).includes('ap') && (
      <PanelSection title="Wi-Fi quality">
        <WiFiQualityPanel deviceID={id} />
      </PanelSection>
    )}
    <PanelSection title="Properties">
      <PropList>
        <PropRow label="Address" copy={!!detail.host}>{detail.host}</PropRow>
        <PropRow label="MAC" copy>{detail.mac}</PropRow>
        <PropRow label="Model">{detail.capabilities?.Board?.Model || <Unknown why="the board has not reported a model" />}</PropRow>
        <PropRow label="Firmware">{detail.firmware || <Unknown why="not read yet" />}</PropRow>
        <PropRow label="Class">
          <DeviceClass cls={detail.class} target={detail.capabilities?.Board?.Target} />
        </PropRow>
        <PropRow label="Functions">
          {functionNames(deviceFunctions(detail))}
          {!detail.functions && <span title="derived from this older row's legacy role"> · legacy</span>}
        </PropRow>
        <PropRow label="Management mode">
          {detail.management_mode_error ? 'Invalid — writes blocked' : managementModeName(detail.management_mode)}
        </PropRow>
        <PropRow label="Poll rate">
          {/* The live frame wins: `detail` comes from a REST refresh every 30 s
              and would show the tier this panel had before it subscribed. */}
          {detail.status === 'paused'
            ? 'not polled (paused)'
            : detail.quiesced ? 'suspended during an apply' : (stats?.tier ?? detail.tier ?? detail.poll_state)}
        </PropRow>
        <PropRow label="Last seen">
          {stats && detail.status !== 'paused'
            ? 'just now (live)'
            : detail.last_seen
              ? <><Age seconds={detail.last_seen} />{detail.status === 'unknown' && ' · waiting for its first poll'}</>
              : <Unknown why="never polled" />}
        </PropRow>
        {stats && detail.status !== 'paused' && <PropRow label="Poll time">{stats.poll_ms} ms</PropRow>}
      </PropList>
      {detail.status === 'paused' ? (
        <div className="panel-vitals-note">
          Polling is paused, so opening this panel does not poll the device. The values above are from the last poll
          before the pause. Resume polling on the Manage tab.
        </div>
      ) : !stats && (
        <div className="panel-vitals-note">
          {isDemo
            ? 'In the demo these are fixed sample values: no device is polled, so nothing here changes.'
            : watch
              ? 'Opening this panel subscribes to this device, which raises its poll rate. Live values appear on the next poll — a few seconds.'
              : 'Opened from the rack, this panel shows the last stored poll and does not subscribe, so the device is polled at its usual rate. Open it from the map or Devices for live values.'}
        </div>
      )}
    </PanelSection>

    {detail.management_mode === 'monitor_only' && (
      <Notice
        tone="accent"
        component="Monitor-only device"
        summary="This device contributes health, inventory and topology evidence but is excluded from desired-state Preview and Apply."
        details="Monitoring requires the controller to reach this management address directly. Multi-site and NAT traversal are not provided, and direct configuration attempts fail closed."
      />
    )}

    {wanKey && (
      <PanelSection>
        <ChartBlock
          title={`Throughput — ${wanKey}`}
          deviceID={id}
          kind="iface_rx_bps"
          seriesKey={wanKey}
          format={rateFromBytes}
          floor="zero"
          colour="var(--series-1)"
          range={24}
          height={96}
          emptyNote={pausedEmpty}
        />
      </PanelSection>
    )}

    {stats && stats.aps.length > 0 && (
      <PanelSection title="Reported enabled BSSs">
        {/* One row per BSS, not per radio.

            This said "Radios" and listed `stats.aps`, which is one entry per
            broadcasting interface. On a two-radio AP carrying two SSIDs that
            rendered four "radios"; two of them had the same SSID on different
            bands and were told apart only by a channel number; and the
            airtime figure appeared twice per radio, which reads as two
            measurements of one quantity rather than one channel's occupancy
            reported by each BSS sitting on it. */}
        <div className="panel-vitals-note">Current hostapd/interface state—not an independent on-air scan.</div>
        <div style={{ display: 'grid', gap: 6 }}>
          {stats.aps.map((ap) => (
            <div key={ap.iface} style={{ fontSize: 12 }}>
              <div style={{ display: 'flex', justifyContent: 'space-between', gap: 12 }}>
                <span>
                  {ap.ssid || ap.iface}{' '}
                  <span style={{ color: 'var(--text-muted)' }}>
                    {ap.iface} · ch {ap.channel}
                  </span>
                  {originOf.get(ap.iface)?.origin === 'foreign' && (
                    <span style={{ color: 'var(--warning)', marginLeft: 6 }}>unmanaged</span>
                  )}
                  {/* No entry is the SAME answer as origin "unknown": the
                      controller has not been told who owns this BSS. It used
                      to fall through to nothing, which renders identically to
                      "ours" — and that is reachable without any device quirk.
                      This list is painted from the live frame while
                      provenance comes from the REST detail refreshed every
                      30s, so on a freshly adopted device, or for 30s after a
                      restart, every foreign SSID read as one we manage. */}
                  {(originOf.get(ap.iface)?.origin ?? 'unknown') === 'unknown' && (
                    <Unknown why="the controller has not been told which config section created this interface, so who owns it is not established. That is not the same as it being managed here." />
                  )}
                </span>
                <span className="num">
                  {ap.clients === null ? (
                    <Unknown why="this interface did not report a client count" />
                  ) : (
                    `${ap.clients} client${ap.clients === 1 ? '' : 's'}`
                  )}
                </span>
              </div>
              {ap.airtime_pct !== undefined && (
                <div style={{ color: 'var(--text-secondary)', fontSize: 11 }}>
                  channel {ap.channel} is {percent(ap.airtime_pct)} busy
                </div>
              )}
            </div>
          ))}
        </div>
      </PanelSection>
    )}

    {stats && stats.stations.length > 0 && (
      <PanelSection title="Associated now">
        <div style={{ display: 'grid', gap: 4 }}>
          {stats.stations.map((st) => (
            <div key={st.mac} style={{ display: 'flex', justifyContent: 'space-between', gap: 12, fontSize: 11 }}>
              <span className="prop-mono" style={{ color: 'var(--text-secondary)' }}>{st.mac}</span>
              <span className="num">
                {st.signal === null ? <Unknown why="this station did not report signal" /> : `${st.signal} dBm`}
              </span>
            </div>
          ))}
        </div>
      </PanelSection>
    )}

    {degradations.length > 0 && (
      <PanelSection title="What the controller cannot read here">
        {standingDegradations.length > 0 && (
          <div style={{ display: 'grid', gap: 6 }}>
            <div style={{ fontSize: 11, fontWeight: 600 }}>Permission or device limits</div>
            {standingDegradations.map(degradationRow)}
            <div style={{ fontSize: 11, color: 'var(--text-muted)' }}>
              These are standing limits: retrying the same call will not fix an ACL refusal or an operation the
              firmware or driver does not provide. Each line says what remains unavailable.
            </div>
          </div>
        )}
        {currentPollFailures.length > 0 && (
          <div style={{ display: 'grid', gap: 6, marginTop: standingDegradations.length ? 10 : 0 }}>
            <div style={{ fontSize: 11, fontWeight: 600 }}>Current poll failures</div>
            {currentPollFailures.map(degradationRow)}
            <div role="note" style={{ fontSize: 11, color: 'var(--text-muted)' }}>
              These failures describe the latest poll, not a confirmed hardware or permission limit. The controller
              will try again; do not treat the missing values as proof that the device lacks the feature.
            </div>
          </div>
        )}
      </PanelSection>
    )}

    {quirks.length > 0 && (
      <PanelSection title="Driver quirks">
        <div style={{ display: 'grid', gap: 6 }}>
          {quirks.map((q, i) => (
            <div
              key={i}
              style={{
                fontSize: 11,
                color: 'var(--text-secondary)',
                borderLeft: '2px solid var(--warning)',
                paddingLeft: 8,
              }}
            >
              <code style={{ color: 'var(--text-primary)' }}>
                {q.Source}.{q.Field}
              </code>
              <br />
              {q.Reason}
            </div>
          ))}
        </div>
        <div style={{ fontSize: 11, color: 'var(--text-muted)' }}>
          Metrics derived from these fields are not rendered anywhere. A field that is present and wrong is worse than
          one that is missing.
        </div>
      </PanelSection>
    )}
    {extra}
  </>

  const insights = <>
    {seriesErr && (
      <Banner tone="warning">
        Metric catalog refresh failed ({seriesErr}). Core device facts remain available; charts use the last catalog
        that loaded successfully.
      </Banner>
    )}
    {/* One range for every chart on the tab (4.3). */}
    <div className="panel-range">
      <span className="panel-range-label" id={`device-${id}-range`}>Time range</span>
      <span role="group" aria-labelledby={`device-${id}-range`} className="panel-options">
        {([1, 24, 168] as const).map((h) => (
          <button key={h} type="button" aria-pressed={range === h} onClick={() => setRange(h)}>
            {h === 1 ? '1h' : h === 24 ? '1D' : '1W'}
          </button>
        ))}
      </span>
    </div>
    {wanKey && (
      <PanelSection>
        <ChartBlock
          title={`Throughput — ${wanKey}`}
          deviceID={id}
          kind="iface_rx_bps"
          seriesKey={wanKey}
          format={rateFromBytes}
          floor="zero"
          colour="var(--series-1)"
          range={range}
          emptyNote={pausedEmpty}
        />
      </PanelSection>
    )}
    {/* Two utilization charts per radio, from two sources, because they are
        two measurements and only one of them has history.

        BSS load comes from hostapd.get_status, which runs on EVERY poll, so
        it is the one with a continuous line — and it is the figure hostapd
        advertises in its beacons, so it is what clients actually act on when
        deciding whether to roam. It was recorded on every poll and charted
        nowhere: 189 buckets sitting unused while the panel showed a live
        percentage from the same field in the card above.

        The survey figure is the driver's own channel occupancy and is finer,
        but iwinfo.survey is focused-tier only, so it is recorded while this
        panel is open and not otherwise. Measured on the reference device: 31
        buckets against 189, and the newest an hour old with the panel shut.
        Its empty message has to say that — the shared one ("telemetry is
        written every five minutes") told the operator to wait, and waiting
        means closing the panel, which is the one thing that guarantees it
        stays empty. Confirmed by opening the panel and watching a bucket
        appear.

        They agree closely but are NOT interchangeable — measured over paired
        buckets on both devices, the means are within 1.6 points while single
        buckets diverge by up to 16 on a busy 2.4 GHz radio. Neither is
        therefore a substitute for the other, which is why both are drawn.

        One chart per RADIO, not per BSS. Both quantities are properties of
        the radio, and both sources report them per interface, so a device
        with two SSIDs on a radio produced two identical series and the panel
        drew the same chart twice — four charts on the Archer C6, two of them
        duplicates to the decimal. */}
    {oneKeyPerRadio(series['ap_airtime_pct']).map((iface) => (
      <PanelSection key={`bss-${iface}`}>
        <ChartBlock
          title={`Channel utilization — ${radioOf(iface)}`}
          deviceID={id}
          kind="ap_airtime_pct"
          seriesKey={iface}
          format={axisPercent}
          floor="zero"
          ceiling={100}
          colour="var(--series-3)"
          minSpan={1}
          note="BSS load, as hostapd advertises it to clients"
          range={range}
          emptyNote={pausedEmpty}
        />
      </PanelSection>
    ))}
    {/* Stations per radio, one chart each, under the stable radio key the
        controller stores them by: a renamed interface does not split the line. */}
    {(series['radio_clients'] ?? []).map((key) => {
      const band = lastReportedBand(key, row?.vitals?.radio_clients)
      return (
        <PanelSection key={`clients-${key}`}>
          {/* Titled by the radio, not its band: the line is stored by radio key, and a radio retuned to another band
              keeps one line whose earlier samples were on the old band. */}
          <ChartBlock
            title={`Clients on ${key}`}
            deviceID={id}
            kind="radio_clients"
            seriesKey={key}
            format={average}
            floor="zero"
            colour="var(--accent)"
            minSpan={1}
            note={`${band ? `Last reported band · ${band}. ` : 'No band established at the last poll. '}The line is the mean number of associated stations in each interval`}
            range={range}
            emptyNote={pausedEmpty}
          />
        </PanelSection>
      )
    })}
    {oneKeyPerRadio(series['chan_busy_pct']).map((iface) => (
      <PanelSection key={`survey-${iface}`}>
        <ChartBlock
          title={`Channel occupancy (survey) — ${radioOf(iface)}`}
          deviceID={id}
          kind="chan_busy_pct"
          seriesKey={iface}
          format={axisPercent}
          floor="zero"
          ceiling={100}
          colour="var(--series-5)"
          minSpan={1}
          note="the driver's own busy/active ratio, read only while this panel is open"
          emptyNote={pausedEmpty ??
            'Nothing in this window. The survey this comes from is too ' +
            'expensive for the idle budget, so it is recorded only while this ' +
            'panel is open. Leave it open — waiting with it closed will not ' +
            'fill this in. The chart above is recorded continuously.'
          }
          range={range}
        />
      </PanelSection>
    ))}
    <PanelSection>
      <ChartBlock
        title="CPU in use"
        deviceID={id}
        kind="sys_cpu_pct"
        seriesKey=""
        format={axisPercent}
        floor="zero"
        ceiling={100}
        minSpan={1}
        colour="var(--accent)"
        note="busy over total across all cores, between two /proc/stat readings"
        emptyNote={pausedEmpty ?? (listed?.vitals?.cpu_state === 'unavailable'
          ? `Nothing recorded: ${listed.vitals.cpu_reason || 'the router could not read /proc/stat'}. Current load is on Overview.`
          : 'Nothing in this window. A point needs two readings in a row, so the first poll after a start, a restart or a gap adds none.')}
        range={range}
      />
    </PanelSection>
    <PanelSection>
      <ChartBlock
        title="Temperature"
        deviceID={id}
        kind="sys_temp_c"
        seriesKey=""
        format={(value) => temperature(value)}
        floor="break"
        minSpan={2}
        colour="var(--accent)"
        note="the hottest valid thermal zone of each poll, averaged per bucket"
        emptyNote={pausedEmpty ?? (listed?.vitals?.temp_state === 'unavailable'
          ? `Nothing recorded. The latest poll says: ${listed.vitals.temp_reason || 'the router gave no usable temperature'}.`
          : listed?.vitals?.temp_state === 'waiting'
            ? 'Nothing recorded yet: the thermal zones were just listed, and the first reading follows on the next poll.'
            : 'Nothing in this window. A poll with no usable temperature adds no point.')}
        range={range}
      />
    </PanelSection>
    <PanelSection>
      <ChartBlock
        title="Load average"
        deviceID={id}
        kind="sys_load1"
        seriesKey=""
        format={loadAverage}
        colour="var(--series-4)"
        range={range}
        emptyNote={pausedEmpty}
      />
    </PanelSection>
  </>

  const manage = <>
    <PanelSection title="Name">
      <DeviceName detail={detail} onRenamed={refresh} />
    </PanelSection>

    {detail.adopted && (
      <PausePolling
        key={id}
        deviceID={id}
        pausedAt={detail.paused_at ?? null}
        onChanged={async () => {
          setStats(null)
          await refresh()
        }}
      />
    )}

    {overhead && detail.status !== 'paused' && (
      <ManagementOverhead
        report={overhead}
        deviceID={id}
        onChanged={() => {
          if (activeDeviceID.current !== id) return
          const generation = loadGeneration.current
          api
            .overhead(id)
            .then((report) => {
              if (generation === loadGeneration.current) setOverhead(report)
            })
            .catch(() => {})
        }}
      />
    )}

    <Reprobe deviceID={id} onProbed={refresh} onBusy={onBusy} />
    <ACLRefresh
      deviceID={id}
      managementMode={detail.management_mode}
      managementModeError={detail.management_mode_error}
      onUpdated={refresh}
      onBusy={onBusy}
    />
    <LLDPCapability
      deviceID={id}
      managementMode={detail.management_mode}
      managementModeError={detail.management_mode_error}
      onUpdated={refresh}
      onBusy={onBusy}
    />

    <DeviceOverrides
      deviceID={id}
      managed={(detail.management_mode ?? 'managed') === 'managed'}
      active={tab === 'manage'}
    />

    {/* Spelled out rather than hidden in a hover title. A tooltip is
        unreachable on a touch device and invisible to anyone not already
        suspicious, and this is the sentence that explains why a button to
        change it does not exist. Shown for the same BSSs as before: those in
        the live frame whose interface the controller records as foreign. */}
    {foreign.length > 0 && (
      <PanelSection title="Takeover briefs">
        {foreign.map((ap) => (
          <div key={ap.iface} style={{ display: 'grid', gap: 4, fontSize: 12 }}>
            <span>
              {ap.ssid || ap.iface}{' '}
              <span style={{ color: 'var(--text-muted)' }}>{ap.iface} · ch {ap.channel}</span>
            </span>
            <TakeoverBriefBlock deviceID={id} b={originOf.get(ap.iface)!} onNoted={load} />
          </div>
        ))}
      </PanelSection>
    )}

    <PanelSection title="Remove" className="panel-section-apart">
      <div>
        <Button onClick={() => setRemoving(true)} disabled={running > 0}>Remove from controller</Button>
      </div>
      <div style={{ fontSize: 11, color: 'var(--text-muted)' }}>
        Hands the device's configuration back and deletes the controller's login and ACL file.
        {running > 0 && ' Available once the action running above finishes.'}
      </div>
    </PanelSection>
  </>

  return (
    <PropertyPanel {...panelProps} tabs={tabs} tab={tab} onTab={selectTab} tabsLabel="Device sections">
      {detail.management_mode_error && (
        <div role="alert">
          <Banner tone="critical">
            Management mode is invalid: {detail.management_mode_error}. The controller fails closed and
            excludes this device from desired-state Preview, Apply and direct configuration until the stored
            mode is repaired.
          </Banner>
        </div>
      )}
      {/* Above the content, not instead of it. What is on screen is the last
          reading that succeeded; this says the newest attempt did not. */}
      {err && (
        <Banner tone="warning">
          The last refresh failed ({err}). The readings below are from the last one that worked.
        </Banner>
      )}
      {/* Keyed on the device: an acknowledgement ticked for one device never shows, even for a frame, on the next. */}
      <Fragment key={id}>
        {tab === 'overview' ? overview : tab === 'insights' ? insights
          : tab === 'ports' ? <SwitchPortsView deviceID={id} canOrder={canOrderPorts && !isDemo} canSetAlerts={canSetPortAlerts && !isDemo} onOpenFull={onOpenPorts} />
          : tab === 'wireguard' ? <WireGuardPeersView deviceID={id} canSet={canSetPeerThresholds && !isDemo} /> : null}
        {/* Mounted while hidden: an ACL refresh, LLDP step or re-probe keeps its receipt across tab switches. */}
        <div hidden={tab !== 'manage'}>
          {isDemo && <p className="panel-vitals-note">Sample controls: the demo cannot rename, pause, refresh, inspect or remove a device, so every control here is off.</p>}
          {/* A disabled fieldset switches off every input and button inside it while keeping the layout to judge. */}
          <fieldset disabled={isDemo} style={{ border: 0, padding: 0, margin: 0, minWidth: 0 }}>{manage}</fieldset>
        </div>
      </Fragment>
    </PropertyPanel>
  )
}

/** Reports a router action's running state once per run, and its end on unmount. */
function useBusyReport(busy: boolean, onBusy?: (busy: boolean) => void) {
  const report = useRef(onBusy)
  report.current = onBusy
  useEffect(() => {
    if (!busy) return
    const tell = report.current
    tell?.(true)
    return () => tell?.(false)
  }, [busy])
}

/**
 * The four vitals of 4.5 as a strip under the tabs. The live frame wins; until
 * it arrives the list's last poll stands in, muted and dated while the device
 * is not online. Unknown is a dash with its reason, never 0.
 */
function PanelVitals({ stats, listed }: { stats: LiveStats | null; listed?: Device }) {
  const cell = (
    live: number | null | undefined,
    polled: number | null | undefined,
    why: string,
    show: (value: number) => ReactNode,
  ) => {
    if (stats) return typeof live === 'number' ? show(live) : <Unknown why={why} />
    if (!listed) return <Unknown why="no live reading yet; it appears on the next poll" />
    if (typeof polled !== 'number') return vitalGap(listed, why)
    return <Stale device={listed}>{show(polled)}</Stale>
  }
  const memory = (used: number) => (used >= MEMORY_WARN ? <span className="device-warn">{percent(used)}</span> : percent(used))
  return (
    <dl className="panel-vitals">
      <div>
        <dt>Clients</dt>
        <dd>{cell(stats?.clients, listed?.vitals?.clients, stats ? 'an access point could not report its client count' : 'the poll could not count associated stations', decimal)}</dd>
      </div>
      <div>
        <dt>CPU</dt>
        <dd><PanelCPU stats={stats} listed={listed} /></dd>
      </div>
      <div>
        <dt>Temperature</dt>
        <dd><PanelTemp stats={stats} listed={listed} /></dd>
      </div>
      <div>
        <dt>Load</dt>
        <dd>{cell(stats?.load1, listed?.vitals?.load1, 'the device did not report its load average', loadAverage)}</dd>
      </div>
      <div>
        <dt>Memory</dt>
        <dd>{cell(stats?.mem_pct, listed?.vitals?.mem_pct, 'the device did not report its memory total', memory)}</dd>
      </div>
      <div>
        <dt>Uptime</dt>
        {/* An uptime from an old poll is not today's uptime: it stands in only while the device is online. */}
        <dd>{cell(stats?.uptime, listed?.status === 'online' ? listed.vitals?.uptime_s : null, listed?.status === 'online' ? 'the device did not report its uptime' : listed?.status === 'paused' ? 'polling is paused, so its last uptime is not current' : 'the device is not online, so its last uptime is not current', duration)}</dd>
      </div>
      <PanelCores stats={stats} />
    </dl>
  )
}

/** Per-core CPU, a full-width row under the vitals so the overall share keeps its cell's weight. Live frames only. */
function PanelCores({ stats }: { stats: LiveStats | null }) {
  const cores = stats?.cpu_state === 'measured' && typeof stats.cpu_pct === 'number' ? stats.cpu_cores ?? [] : []
  if (cores.length < 2) return null
  return (
    <div className="panel-vitals-wide">
      <dt>Per-core CPU</dt>
      <dd className="panel-vitals-cores">
        {cores.map((core) => <span key={core.name}>{core.name.replace(/^cpu/, 'core ')} {core.pct == null
          ? <Unknown why="this core was not in the previous reading, so it has no share yet" />
          : percent(core.pct)}</span>)}
      </dd>
    </div>
  )
}

/** The panel's CPU vital: the live frame first, then the list's last poll. */
function PanelCPU({ stats, listed }: { stats: LiveStats | null; listed?: Device }) {
  if (stats && stats.cpu_state !== undefined) {
    if (stats.cpu_state === 'measured' && typeof stats.cpu_pct === 'number') return cpuShare(stats.cpu_pct)
    if (stats.cpu_state === 'settling' || stats.cpu_state === 'unavailable') return <CPUGap state={stats.cpu_state} reason={stats.cpu_reason} />
    return <Unknown why="this poll did not read CPU use; see the load average" />
  }
  if (!listed) return <Unknown why="no live reading yet; it appears on the next poll" />
  const v = listed.vitals
  if (!v) return vitalGap(listed, 'the device did not report CPU use')
  if (v.cpu_state === 'measured' && typeof v.cpu_pct === 'number') return <Stale device={listed}>{cpuShare(v.cpu_pct)}</Stale>
  if (v.cpu_state === 'settling' || v.cpu_state === 'unavailable') return <CPUGap state={v.cpu_state} reason={v.cpu_reason} />
  return <Unknown why="CPU use is not read on this device; see the load average" />
}

/** The panel's temperature vital: the live frame first, then the list's last poll. */
function PanelTemp({ stats, listed }: { stats: LiveStats | null; listed?: Device }) {
  if (stats && stats.temp_state !== undefined) {
    if (stats.temp_state === 'measured' && typeof stats.temp_c === 'number') return tempFigure(stats.temp_c, stats.temp_sensor)
    if (stats.temp_state === 'waiting' || stats.temp_state === 'unavailable') return <TempGap state={stats.temp_state} reason={stats.temp_reason} />
    return <Unknown why="this poll did not read the temperature" />
  }
  if (!listed) return <Unknown why="no live reading yet; it appears on the next poll" />
  const v = listed.vitals
  if (!v) return vitalGap(listed, 'the device did not report a temperature')
  if (v.temp_state === 'measured' && typeof v.temp_c === 'number') return <Stale device={listed}>{tempFigure(v.temp_c, v.temp_sensor)}</Stale>
  if (v.temp_state === 'waiting' || v.temp_state === 'unavailable') return <TempGap state={v.temp_state} reason={v.temp_reason} />
  return <Unknown why="this controller did not read the temperature on its last poll" />
}

/** Older inventory rows carry one role. Preserve their historical behavior
 * while presenting the same additive model as newly adopted devices. */
export function deviceFunctions(device: Pick<Device, 'functions' | 'role'>): DeviceFunction[] {
  if (device.functions !== undefined) return device.functions
  if (device.role === 'gateway') return ['gateway', 'ap', 'switch']
  if (device.role === 'ap') return ['ap', 'switch']
  if (device.role === 'switch') return ['switch']
  return []
}

export function functionNames(functions: DeviceFunction[]): string {
  if (functions.length === 0) return 'None — invalid record'
  const labels: Record<DeviceFunction, string> = {
    gateway: 'Gateway',
    ap: 'Access point',
    switch: 'Switch',
  }
  return functions.map((item) => labels[item]).join(' · ')
}

function managementModeName(mode?: ManagementMode): string {
  return mode === 'monitor_only' ? 'Monitor only' : 'Managed'
}

/**
 * What the controller costs this device.
 *
 * DEVICE-BUDGET §7 asks for this explicitly: "UniFi never shows you this, and
 * the reason it can afford not to is that it owns the hardware. We don't.
 * Surfacing our own cost is both the honest thing to do and a real feature —
 * it turns 'is this thing slowing down my router?' from an anxiety into a
 * number the user can read and act on."
 */
/**
 * What the controller costs this device (DEVICE-BUDGET §7).
 *
 * The CPU figure is derived, not sampled, and says so. A baseline poll costs
 * about 5 ms of device CPU once a minute — roughly fifty times below the
 * device's own idle CPU — so a live sample would be reporting noise with a
 * decimal point on it. The number comes from a control experiment instead, and
 * the tooltip carries the whole basis rather than a reassuring word.
 */
function ManagementOverhead({
  report,
  deviceID,
  onChanged,
}: {
  report: OverheadReport
  deviceID: number
  onChanged: () => void
}) {
  const o = report.overhead
  const budget = o.tier === 'focused' ? 6 : 1
  const overBudget = o.polls_per_minute > budget * 1.05
  const [saving, setSaving] = useState(false)
  const [saveErr, setSaveErr] = useState('')

  async function setInterval(seconds: number) {
    setSaving(true)
    setSaveErr('')
    try {
      await api.setPollInterval(deviceID, seconds)
      onChanged()
    } catch (e) {
      setSaveErr(e instanceof Error ? e.message : String(e))
    } finally {
      setSaving(false)
    }
  }

  return (
    <PanelSection title="Management overhead">
      <PropList>
        <PropRow label="Poll interval">
          {o.quiesced ? 'suspended during an apply' : <><Quantity text={withUnit(o.interval_seconds, 's')} /> ({o.tier})</>}
        </PropRow>
        <PropRow label="Scheduled poll rate">
          <span style={{ color: overBudget ? 'var(--warning)' : undefined }}>{decimal(o.polls_per_minute, 2)}/min</span>
        </PropRow>
        <PropRow label="HTTP request rate">{decimal(o.requests_per_minute, 2)}/min</PropRow>
        <PropRow label="Device CPU used">
          {o.cpu_percent_of_core != null ? (
            <span title={o.cpu_basis}>
              {o.cpu_percent_of_core < 0.01 ? '<0.01%' : percent(o.cpu_percent_of_core, 2)} of one core
              <span style={{ color: 'var(--text-muted)' }}> ({withUnit(o.cpu_ms_per_poll, 'ms', 1)}/poll, derived)</span>
            </span>
          ) : (
            <Unknown why={o.cpu_basis} />
          )}
        </PropRow>
        {/* Not "packages installed" — this is what the CONTROLLER installed,
            which is always nothing, and is reported so that claim can be
            checked rather than believed. Under the old label the value read as
            a statement about the device, which for any real router is plainly
            false and made the field look broken. */}
        <PropRow label="Packages we installed">
          {report.packages.length === 0 ? <span title={report.packages_note}>none</span> : report.packages.join(', ')}
        </PropRow>
        <PropRow label="Data sent"><Quantity text={volume(o.bytes_out)} /></PropRow>
        <PropRow label="Polls">
          {decimal(o.polls)}
          {o.failed_polls > 0 && <span style={{ color: 'var(--warning)' }}> ({decimal(o.failed_polls)} failed)</span>}
        </PropRow>
      </PropList>

      {/* The control DEVICE-BUDGET §7 asks for. It only loosens: every option
          is at or above the default, because a knob that could raise the rate
          would turn the budget into a suggestion no test measures. */}
      <div style={{ display: 'grid', gap: 4 }}>
        <div
          style={{
            fontSize: 11,
            color: 'var(--text-secondary)',
            marginBottom: 4,
          }}
        >
          Poll this device less often
        </div>
        <div role="group" aria-label="Poll this device less often" className="panel-options">
          {[
            { label: 'Default (60s)', s: 0 },
            { label: '2 min', s: 120 },
            { label: '5 min', s: 300 },
            { label: '15 min', s: 900 },
          ].map((opt) => (
            <button
              key={opt.s}
              type="button"
              disabled={saving}
              aria-pressed={report.poll_interval_s === opt.s}
              onClick={() => setInterval(opt.s)}
            >
              {opt.label}
            </button>
          ))}
        </div>
        {saveErr && (
          <div role="alert" style={{ marginTop: 6 }}>
            <Banner tone="critical">Poll interval was not changed: {saveErr}</Banner>
          </div>
        )}
        <div style={{ fontSize: 11, color: 'var(--text-muted)', marginTop: 4 }}>
          {report.poll_interval_note} Charts get coarser as the interval grows; the online/offline window scales with
          the effective interval.
        </div>
      </div>

      <div style={{ fontSize: 11, color: 'var(--text-muted)' }}>
        Budget is one request per minute idle, one per 10 seconds while this panel is open. Opening it raises the rate;
        closing it lowers it within 30 seconds.
        {o.non_poll_requests > 5 && (
          <>
            {' '}
            <strong style={{ color: 'var(--warning)' }}>{o.non_poll_requests} requests were not polls</strong> — this
            includes session setup and explicit actions such as discovery, capability probes, and RF scans, and the
            usteer reads on a router that runs usteer; it is not
            evidence of unexpected logins by itself.
          </>
        )}
      </div>
    </PanelSection>
  )
}

/**
 * Pause and resume, beside the poll interval they suspend. A pause writes
 * nothing to the router: the controller stops asking the device and keeps its
 * record, configuration and history. Persisted, so a restart does not resume it.
 */
function PausePolling({ deviceID, pausedAt, onChanged }: {
  deviceID: number
  pausedAt: number | null
  onChanged: () => Promise<void>
}) {
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  const paused = pausedAt !== null

  async function change(next: boolean) {
    if (busy) return
    setBusy(true)
    setErr('')
    try {
      await api.setDevicePaused(deviceID, next)
      await onChanged()
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy(false)
    }
  }

  return (
    <PanelSection title="Polling">
      <PropList>
        <PropRow label="State">
          {paused
            ? <span className="panel-state"><Status value="paused" /><Age seconds={pausedAt} /></span>
            : 'Polled by the controller'}
        </PropRow>
      </PropList>
      <div>
        {/* aria-disabled, not disabled: a disabled button drops keyboard focus to the page, and the person who
            pressed it would have to find their place again once the change lands. */}
        <Button onClick={() => void change(!paused)} aria-disabled={busy}>
          {busy ? (paused ? 'Resuming…' : 'Pausing…') : paused ? 'Resume polling' : 'Pause polling'}
        </Button>
      </div>
      {err && (
        <div role="alert">
          <Banner tone="critical">Polling was not {paused ? 'resumed' : 'paused'}: {err}</Banner>
        </div>
      )}
      <p className="panel-note">
        {paused
          ? 'Nothing asks this device while it is paused. It is shown as paused, not offline, and it can neither raise nor clear an offline alert. Its record and history are kept. Explicit actions below still contact it.'
          : 'Stops the controller asking this device, without removing it. Nothing is sent to the router; its record, configuration and history are kept, and the pause survives a controller restart.'}
      </p>
    </PanelSection>
  )
}

/** The radio an AP interface belongs to: "phy0-ap1" → "phy0". */
function radioOf(iface: string): string {
  const cut = iface.indexOf('-')
  return cut > 0 ? iface.slice(0, cut) : iface
}

/**
 * One series key per radio, in the order given.
 *
 * Channel utilization and BSS load are properties of the RADIO, and both
 * hostapd and iwinfo report them per interface — so a radio carrying two SSIDs
 * yields two series holding the same numbers. Measured on the Archer C6:
 * phy0-ap0 and phy0-ap1 agreed to the decimal across every paired bucket. The
 * panel drew both, so a two-SSID device showed each chart twice.
 *
 * Keeping the FIRST key rather than merging them: they are not two readings to
 * reconcile, they are one reading reported twice, and picking one is honest
 * about that in a way averaging would not be.
 */
function oneKeyPerRadio(keys: string[] | undefined): string[] {
  const seen = new Set<string>()
  return (keys ?? []).filter((k) => {
    const radio = radioOf(k)
    if (seen.has(radio)) return false
    seen.add(radio)
    return true
  })
}

function ChartBlock({
  title,
  deviceID,
  kind,
  seriesKey,
  format,
  colour,
  note,
  emptyNote,
  minSpan,
  floor,
  ceiling,
  range,
  height = 120,
}: {
  title: string
  deviceID: number
  kind: string
  seriesKey: string
  format: (v: number, step?: number) => string
  colour: string
  /** What this series actually measures, when the title alone would let two
   *  charts of the same quantity be mistaken for each other. */
  note?: string
  emptyNote?: string
  minSpan?: number
  /** 'zero' for rates and shares, as on Statistics. */
  floor?: 'zero' | 'break'
  ceiling?: number
  /** Hours shown; the Insights tab sets one range for all its charts. */
  range: ChartRange
  height?: number
}) {
  const [loaded, setLoaded] = useState<{
    data: Series
    range: ChartRange
    window: [number, number]
  } | null>(null)
  const [loadErr, setLoadErr] = useState('')
  const [loading, setLoading] = useState(false)
  const loadGeneration = useRef(0)

  const load = useCallback(async () => {
    const generation = ++loadGeneration.current
    const requestedRange = range
    const now = Math.floor(Date.now() / 1000)
    const from = now - requestedRange * 3600
    setLoading(true)
    try {
      const data = await api.stats(kind, deviceID, seriesKey, from, now)
      if (generation !== loadGeneration.current) return
      setLoaded({ data, range: requestedRange, window: [from, now] })
      setLoadErr('')
    } catch (e) {
      if (generation !== loadGeneration.current) return
      setLoadErr(e instanceof Error ? e.message : String(e))
    } finally {
      if (generation === loadGeneration.current) setLoading(false)
    }
  }, [kind, deviceID, seriesKey, range])

  useEffect(() => {
    load()
    const t = setInterval(load, 30_000)
    return () => {
      clearInterval(t)
      loadGeneration.current++
    }
  }, [load])

  // On the bucket grid, so an interval with no stored sample (a withheld per-radio split, a missed poll) is a gap.
  const points = loaded ? alignChartPoints(loaded.data.points, loaded.window, loaded.data.resolution) : []
  return (
    <div>
      <div style={{ marginBottom: 6, fontSize: 12, fontWeight: 600 }}>{title}</div>
      {(loading || loadErr) && (
        <div
          role={loadErr ? 'alert' : 'status'}
          style={{
            fontSize: 'var(--text-xs)',
            color: loadErr ? 'var(--warning)' : 'var(--text-muted)',
            marginBottom: 5,
          }}
        >
          {loadErr
            ? `Could not refresh ${rangeLabel(range)} data: ${loadErr}.${loaded ? ` Showing the last successful ${rangeLabel(loaded.range)} response.` : ''}`
            : `Loading ${rangeLabel(range)} data…${loaded && loaded.range !== range ? ` Showing ${rangeLabel(loaded.range)} until it arrives.` : ''}`}
        </div>
      )}
      <TimeChart
        points={points}
        label={title}
        format={format}
        colour={colour}
        height={height}
        resolution={loaded?.data.resolution}
        window={loaded?.window}
        note={note}
        emptyNote={emptyNote}
        minSpan={minSpan}
        floor={floor}
        ceiling={ceiling}
      />
    </div>
  )
}

export { Button }

function ACLRefresh({ deviceID, managementMode, managementModeError, onUpdated, onBusy }: {
  deviceID: number
  managementMode?: ManagementMode
  managementModeError?: string
  onUpdated: () => void
  onBusy?: (busy: boolean) => void
}) {
  const [open, setOpen] = useState(false)
  const [username, setUsername] = useState('root')
  const [password, setPassword] = useState('')
  const [privateKey, setPrivateKey] = useState('')
  const [acknowledged, setAcknowledged] = useState(false)
  const [busy, setBusy] = useState(false)
  useBusyReport(busy, onBusy)
  const [message, setMessage] = useState('')
  const [error, setError] = useState('')
  const monitorOnly = managementMode === 'monitor_only'

  const run = async () => {
    if (!acknowledged || managementModeError) return
    setBusy(true)
    setError('')
    setMessage('')
    try {
      const result = await api.refreshACL(deviceID, {
        username,
        password,
        private_key: privateKey || undefined,
        acknowledge_router_changes: true,
      })
      setMessage(monitorOnly
        ? `Read-only oonfeewrt-monitor observation ACL restored and verified. ${result.features.length} capabilities are observable; no UCI write access was granted.`
        : `oonfeeWRT controller access payload installed or refreshed and verified. ${result.features.length} capabilities are observable.`)
      onUpdated()
    } catch (reason) {
      setError(reason instanceof Error ? reason.message : String(reason))
    } finally {
      setPassword('')
      setPrivateKey('')
      setAcknowledged(false)
      setBusy(false)
    }
  }

  return (
    <PanelSection title="Controller access"><div>
      <Button
        disabled={!!managementModeError}
        onClick={() => {
          if (open) {
            setPassword('')
            setPrivateKey('')
          }
          setOpen(!open)
          setAcknowledged(false)
        }}
      >
        {managementModeError
          ? 'Controller access payload changes blocked'
          : open
            ? 'Cancel payload review'
            : monitorOnly
              ? 'Review or refresh read-only observation ACL'
              : 'Review or refresh controller access payload'}
      </Button>
      {managementModeError ? (
        <div role="alert" style={{ marginTop: 8 }}>
          <Banner tone="critical">
            ACL refresh is disabled because the stored management mode is invalid: {managementModeError}.
            The controller will not choose a permission payload until that boundary is repaired.
          </Banner>
        </div>
      ) : (
        <div style={{ fontSize: 12, color: 'var(--text-muted)', marginTop: 6 }}>
          {monitorOnly ? (
            <>
              This default-off action restores the read-only <code>oonfeewrt-monitor</code> observation ACL in{' '}
              <code>/usr/share/rpcd/acl.d/oonfeewrt.json</code>. It can replace that one rpcd ACL file and verify
              supported observations, but grants no UCI writes, Apply access, package changes, client steering,
              or controller configuration ownership. It includes the read-only temperature and WireGuard reads listed below.
            </>
          ) : (
            <>
              This default-off action installs the payload if missing or replaces its one rpcd ACL JSON file on the router:{' '}
              <code>/usr/share/rpcd/acl.d/oonfeewrt.json</code>. It grants reads of supported observations (including
              usteer&rsquo;s two node lists, never its settings, and the temperature and WireGuard reads below) and permits
              later acknowledged Apply operations for controller-owned network, wireless, firewall and DHCP sections and
              802.11k neighbour lists. It cannot disconnect or steer clients and installs no package, binary, daemon,
              service, or firmware. Leave it off or cancel to keep the router unchanged; blocked observations remain
              explicit gaps.
            </>
          )}
          <div style={{ marginTop: 8, overflowWrap: 'anywhere' }}>
            <strong style={{ color: 'var(--text-primary)' }}>Temperature reads</strong>
            <ul style={{ margin: '4px 0 0', paddingLeft: 18 }}>
              <li>list <code>/sys/devices/virtual/thermal</code></li>
              <li>read <code>temp</code> and <code>type</code> in <code>/sys/devices/virtual/thermal/thermal_zoneN/</code>, for zones 0 to 99</li>
            </ul>
            Read only, and nothing else under <code>/sys</code> is added.
            <strong style={{ color: 'var(--text-primary)', display: 'block', marginTop: 8 }}>WireGuard reads</strong>
            <ul style={{ margin: '4px 0 0', paddingLeft: 18 }}>
              <li><code>/usr/bin/wg show interfaces</code></li>
              <li><code>/usr/bin/wg show all latest-handshakes</code></li>
              <li><code>/usr/bin/wg show all transfer</code></li>
              <li><code>/usr/bin/wg show all endpoints</code></li>
              <li><code>/usr/bin/wg show all allowed-ips</code></li>
            </ul>
            Exactly these five command lines, and no other <code>wg</code> command: they print interface names,
            peer public keys, handshake times, byte counts, each peer&rsquo;s endpoint address and the address ranges
            it routes, never a private or preshared key. Nothing is installed: a router without
            the <code>wireguard-tools</code> package reports WireGuard as unavailable.
          </div>
          <p>
            This action also registers the ACL in <code>/etc/sysupgrade.conf</code> so firmware upgrades
            that keep settings preserve controller access. It can restore access lost after an upgrade
            when the router&apos;s saved SSH identity still matches.
          </p>
        </div>
      )}
      {open && !managementModeError && (
        <div style={{ display: 'grid', gap: 8, marginTop: 10 }}>
          <label style={{ display: 'grid', gap: 3, fontSize: 11 }}>
            Device administrator username
            <input value={username} autoComplete="off" onChange={(event) => setUsername(event.target.value)} />
          </label>
          <label style={{ display: 'grid', gap: 3, fontSize: 11 }}>
            Device administrator password
            <input
              type="password"
              value={password}
              autoComplete="off"
              disabled={isDemo}
              onChange={(event) => setPassword(event.target.value)}
            />
          </label>
          <label style={{ display: 'grid', gap: 3, fontSize: 11 }}>
            SSH private key (optional)
            <textarea
              value={privateKey}
              disabled={isDemo}
              autoComplete="off"
              spellCheck={false}
              rows={4}
              onChange={(event) => setPrivateKey(event.target.value)}
            />
          </label>
          <div style={{ fontSize: 11, color: 'var(--text-muted)' }}>
            Credentials are used for this one SSH request only. The password and private key are never stored.
          </div>
          <label
            style={{
              display: 'flex',
              gap: 8,
              alignItems: 'start',
              fontSize: 11,
            }}
          >
            <input
              type="checkbox"
              checked={acknowledged}
              disabled={busy}
              onChange={(event) => setAcknowledged(event.target.checked)}
            />
            {monitorOnly
              ? <>I understand that accepting replaces the controller&apos;s single rpcd ACL JSON file with the read-only <code>oonfeewrt-monitor</code> observation scope. It does not grant UCI write access.</>
              : <>I understand that accepting installs the payload if missing or replaces the controller&apos;s single rpcd ACL JSON file and grants the read and write access described above.</>}
            {' '}It also updates the router&apos;s firmware backup list.
          </label>
          <Button disabled={busy || username.trim() === '' || !acknowledged} onClick={() => void run()}>
            {busy
              ? 'Installing or refreshing payload…'
              : monitorOnly
                ? 'Restore read-only observation ACL and verify'
                : 'Install or refresh controller access payload and verify'}
          </Button>
        </div>
      )}
      {error && (
        <div role="alert" style={{ marginTop: 8 }}>
          <Banner tone="critical">{error}</Banner>
        </div>
      )}
      {message && (
        <div style={{ marginTop: 8 }}>
          <Banner tone="accent">{message}</Banner>
        </div>
      )}
    </div></PanelSection>
  )
}

function LLDPCapability({ deviceID, managementMode, managementModeError, onUpdated, onBusy }: {
  deviceID: number
  managementMode?: ManagementMode
  managementModeError?: string
  onUpdated: () => void
  onBusy?: (busy: boolean) => void
}) {
  const [status, setStatus] = useState<LLDPCapabilityResult | null>(null)
  const [open, setOpen] = useState(false)
  const [username, setUsername] = useState('root')
  const [password, setPassword] = useState('')
  const [privateKey, setPrivateKey] = useState('')
  const [indexAck, setIndexAck] = useState(false)
  const [changeAck, setChangeAck] = useState(false)
  const [diagnosticAck, setDiagnosticAck] = useState(false)
  const [configReadAck, setConfigReadAck] = useState(false)
  const [configChangeAck, setConfigChangeAck] = useState(false)
  const [configPlan, setConfigPlan] = useState<LLDPCapabilityResult | null>(null)
  const [plan, setPlan] = useState<LLDPCapabilityResult | null>(null)
  const [busy, setBusy] = useState(false)
  useBusyReport(busy, onBusy)
  const [error, setError] = useState('')

  const load = useCallback(() => {
    api
      .lldpCapability(deviceID)
      .then(setStatus)
      .catch((reason) => {
        setError(reason instanceof Error ? reason.message : String(reason))
      })
  }, [deviceID])

  useEffect(load, [load])
  const installed = status != null && status.state !== 'not_installed'
  const planningRemoval = installed
  const readOnly = managementMode === 'monitor_only'
  const capabilityNeedsAttention = Boolean(managementModeError || error || status?.state === 'error')
  const capabilityChanging = status?.state === 'installing' || status?.state === 'removing'

  const credentials = () => ({
    username,
    password,
    private_key: privateKey || undefined,
  })

  const resolvePlan = async () => {
    if (managementModeError || (!planningRemoval && (readOnly || !indexAck))) return
    setBusy(true)
    setError('')
    setPlan(null)
    setChangeAck(false)
    try {
      setPlan(
        await api.changeLLDPCapability(deviceID, {
          action: planningRemoval ? 'plan_remove' : 'plan_install',
          ...credentials(),
          acknowledge_package_index_refresh: planningRemoval ? undefined : true,
        }),
      )
    } catch (reason) {
      setError(reason instanceof Error ? reason.message : String(reason))
      setPassword('')
      setPrivateKey('')
    } finally {
      setBusy(false)
    }
  }

  const applyPlan = async () => {
    if (readOnly || managementModeError || !plan?.plan_hash || !changeAck) return
    setBusy(true)
    setError('')
    try {
      const next = await api.changeLLDPCapability(deviceID, {
        action: planningRemoval ? 'remove' : 'install',
        ...credentials(),
        plan_hash: plan.plan_hash,
        acknowledge_router_changes: true,
        acknowledge_package_index_refresh: planningRemoval ? undefined : true,
      })
      setStatus(next)
      setPlan(null)
      setOpen(false)
      onUpdated()
    } catch (reason) {
      setError(reason instanceof Error ? reason.message : String(reason))
      load()
    } finally {
      setPassword('')
      setPrivateKey('')
      setIndexAck(false)
      setChangeAck(false)
      setBusy(false)
    }
  }

  const diagnose = async () => {
    if (managementModeError || !diagnosticAck) return
    setBusy(true)
    setError('')
    try {
      const next = await api.changeLLDPCapability(deviceID, {
        action: 'diagnose',
        ...credentials(),
        acknowledge_read_only_diagnostics: true,
      })
      setStatus(next)
    } catch (reason) {
      setError(reason instanceof Error ? reason.message : String(reason))
    } finally {
      setPassword('')
      setPrivateKey('')
      setDiagnosticAck(false)
      setBusy(false)
    }
  }

  const resolveConfigPlan = async () => {
    if (managementModeError || !configReadAck) return
    setBusy(true)
    setError('')
    setConfigPlan(null)
    setConfigChangeAck(false)
    try {
      setConfigPlan(
        await api.changeLLDPCapability(deviceID, {
          action: 'plan_configure',
          ...credentials(),
          acknowledge_read_only_diagnostics: true,
        }),
      )
    } catch (reason) {
      setError(reason instanceof Error ? reason.message : String(reason))
      setPassword('')
      setPrivateKey('')
    } finally {
      setBusy(false)
    }
  }

  const applyConfigPlan = async () => {
    if (readOnly || managementModeError || !configPlan?.plan_hash || !configChangeAck) return
    setBusy(true)
    setError('')
    try {
      const next = await api.changeLLDPCapability(deviceID, {
        action: 'configure',
        ...credentials(),
        plan_hash: configPlan.plan_hash,
        acknowledge_router_changes: true,
      })
      setStatus(next)
      setConfigPlan(null)
      onUpdated()
    } catch (reason) {
      setError(reason instanceof Error ? reason.message : String(reason))
      load()
    } finally {
      setPassword('')
      setPrivateKey('')
      setConfigReadAck(false)
      setConfigChangeAck(false)
      setBusy(false)
    }
  }

  return (
    <PanelSection title="LLDP"><div>
      {managementModeError && (
        <div role="alert" style={{ marginBottom: 8 }}>
          <Banner tone="critical">
            LLDP package, service and configuration actions are disabled because the stored management mode is
            invalid: {managementModeError}. The controller fails closed until that boundary is repaired.
          </Banner>
        </div>
      )}
      <Notice
        tone={capabilityNeedsAttention || capabilityChanging || (open && !readOnly) ? 'warning' : 'accent'}
        compact={status?.state === 'not_installed' && !open && !capabilityNeedsAttention}
        component="Optional LLDP topology capability"
        summary={managementModeError
          ? 'LLDP state remains visible, but actions are blocked because the controller cannot prove this device management boundary.'
          : error || status?.state === 'error'
            ? 'LLDP capability needs attention. Review the error below before changing this device.'
          : status == null
            ? 'Checking optional wired-neighbour discovery.'
          : capabilityChanging
            ? 'An LLDP capability change is in progress. Review its recorded state before another action.'
          : readOnly
            ? installed
              ? 'LLDP wired-neighbour observation is available. Monitor-only mode permits diagnostics and read-only plans, never package, service or UCI changes.'
              : 'LLDP is not installed. Monitor-only mode observes existing capabilities and never offers an installation.'
            : installed
              ? 'LLDP wired-neighbour discovery is available. Review its controller-recorded package and service baseline before changing or removing it.'
              : 'Optional wired-neighbour discovery is not installed.'}
        defaultOpen={open}
        closedLabel="What this installs and rolls back"
        openLabel="Hide capability details"
        details={(
          <>
            {managementModeError ? (
              <p style={{ margin: 0 }}>
                The stored management boundary is invalid. Existing LLDP state remains visible, but diagnostics,
                plans and every package, service or configuration action are blocked until it is repaired.
              </p>
            ) : readOnly ? (
              <p style={{ margin: 0 }}>
                This device is observation-only. The controller may inspect an existing <code>lldpd</code> runtime and,
                when useful, read the exact UCI configuration or rollback plan. It never offers plan_install, install,
                configure or remove, and cannot apply either read-only plan.
              </p>
            ) : (
              <p style={{ margin: 0 }}>
                Installing adds the official OpenWrt <code>lldpd</code> package and dependencies shown in the exact
                package-manager plan, then enables and starts <code>lldpd</code>. It installs no controller binary or firmware.
                Removal uses the durable baseline, removes the exact controller-added package set, keeps every pre-existing
                package, and restores the prior <code>lldpd</code> service state.
              </p>
            )}
            {installed && (
              <p style={{ margin: '8px 0 0' }}>
                Controller record: {status?.state}. Controller-added packages:{' '}
                {(status?.added_packages ?? []).join(', ') || 'none recorded'}.
              </p>
            )}
            {!installed && !readOnly && (
              <p style={{ margin: '8px 0 0' }}>
                LLDP can add direct wired-neighbour evidence when nearby devices advertise it.
                It is optional; leave it uninstalled if you do not need that evidence. Review
                the exact installation plan first. No package or service change occurs until
                you separately authorize it.
              </p>
            )}
          </>
        )}
        actions={<Button
          aria-pressed={open}
          disabled={!!managementModeError || (readOnly && !installed)}
          onClick={() => {
            setOpen(!open)
            setPlan(null)
            setError('')
            setIndexAck(false)
            setChangeAck(false)
            setConfigReadAck(false)
            setConfigChangeAck(false)
            setConfigPlan(null)
            if (open) {
              setPassword('')
              setPrivateKey('')
            }
          }}
        >
          {managementModeError
            ? 'LLDP actions blocked'
            : readOnly
              ? installed
                ? open ? 'Cancel LLDP observation review' : 'Review read-only LLDP observations'
                : 'LLDP installation disabled for monitor-only'
              : open
                ? 'Cancel LLDP capability review'
                : installed
                  ? 'Review LLDP rollback'
                  : 'Review LLDP installation'}
        </Button>}
      />
      {open && !managementModeError && (
        <div style={{ display: 'grid', gap: 8, marginTop: 10 }}>
          <label style={{ display: 'grid', gap: 3, fontSize: 11 }}>
            Device administrator username
            <input value={username} autoComplete="off" onChange={(event) => setUsername(event.target.value)} />
          </label>
          <label style={{ display: 'grid', gap: 3, fontSize: 11 }}>
            Device administrator password
            <input
              type="password"
              value={password}
              autoComplete="off"
              disabled={isDemo}
              onChange={(event) => setPassword(event.target.value)}
            />
          </label>
          <label style={{ display: 'grid', gap: 3, fontSize: 11 }}>
            SSH private key (optional)
            <textarea
              value={privateKey}
              disabled={isDemo}
              autoComplete="off"
              spellCheck={false}
              rows={4}
              onChange={(event) => setPrivateKey(event.target.value)}
            />
          </label>
          <div style={{ fontSize: 11, color: 'var(--text-muted)' }}>
            {readOnly
              ? 'Credentials remain only in this open review and authorize read-only diagnostics or plans. They are never stored.'
              : 'Credentials remain only in this open review and may be reused for its plan/apply pair. They are never stored and are cleared when the review closes or after a router change.'}
          </div>
          {installed && (
            <>
              <div style={{ fontSize: 11, color: 'var(--text-muted)' }}>
                Interface configuration:{' '}
                {status?.configuration_state === 'configured'
                  ? `controller-managed (${status.configured_interfaces?.join(', ')})`
                  : status?.configuration_state === 'incomplete'
                    ? 'an earlier configuration action did not complete; rollback baseline retained'
                    : 'OpenWrt package default (physical neighbor discovery is not yet verified)'}
                .
              </div>
              {status?.configuration_state !== 'configured' && (
                <>
                  <label
                    style={{
                      display: 'flex',
                      gap: 8,
                      alignItems: 'start',
                      fontSize: 11,
                    }}
                  >
                    <input
                      type="checkbox"
                      checked={configReadAck}
                      disabled={busy}
                      onChange={(event) => setConfigReadAck(event.target.checked)}
                    />
                    <span style={{ minWidth: 0, lineHeight: 1.45 }}>
                      I authorize reading the current <code>lldpd</code> UCI export and wired bridge members to produce
                      an exact configuration plan. This read changes nothing.
                    </span>
                  </label>
                  <Button
                    disabled={busy || username.trim() === '' || !configReadAck}
                    onClick={() => void resolveConfigPlan()}
                  >
                    {busy ? 'Resolving interface plan…' : 'Show exact LLDP interface plan'}
                  </Button>
                </>
              )}
              <label
                style={{
                  display: 'flex',
                  gap: 8,
                  alignItems: 'start',
                  fontSize: 11,
                }}
              >
                <input
                  type="checkbox"
                  checked={diagnosticAck}
                  disabled={busy}
                  onChange={(event) => setDiagnosticAck(event.target.checked)}
                />
                <span style={{ minWidth: 0, lineHeight: 1.45 }}>
                  I authorize a read-only inspection of the router&apos;s <code>lldpd</code> configuration, runtime
                  interfaces, and reported neighbors. It changes no router setting, package, or service; the controller
                  records only that this diagnostic ran.
                </span>
              </label>
              <Button disabled={busy || username.trim() === '' || !diagnosticAck} onClick={() => void diagnose()}>
                {busy ? 'Inspecting LLDP runtime…' : 'Inspect LLDP runtime (read only)'}
              </Button>
              {configPlan?.plan && (
                <>
                  <div style={{ fontSize: 11, fontWeight: 600 }}>Exact LLDP interface configuration plan</div>
                  <pre
                    style={{
                      whiteSpace: 'pre-wrap',
                      maxHeight: 220,
                      overflow: 'auto',
                      padding: 8,
                      border: '1px solid var(--border)',
                      borderRadius: 4,
                    }}
                  >
                    {configPlan.plan}
                  </pre>
                  {readOnly ? (
                    <div style={{ fontSize: 11, color: 'var(--text-muted)' }}>
                      Read-only plan only. Monitor-only mode cannot write <code>/etc/config/lldpd</code> or restart the service.
                    </div>
                  ) : (
                    <>
                      <label
                        style={{
                          display: 'flex',
                          gap: 8,
                          alignItems: 'start',
                          fontSize: 11,
                        }}
                      >
                        <input
                          type="checkbox"
                          checked={configChangeAck}
                          disabled={busy}
                          onChange={(event) => setConfigChangeAck(event.target.checked)}
                        />
                        <span style={{ minWidth: 0, lineHeight: 1.45 }}>
                          I reviewed this exact plan and authorize replacing only <code>lldpd.config.interface</code>,
                          committing only <code>/etc/config/lldpd</code>, and restarting only <code>lldpd</code>. The exact
                          current UCI export is retained for drift-checked rollback.
                        </span>
                      </label>
                      <Button disabled={busy || !configChangeAck} onClick={() => void applyConfigPlan()}>
                        {busy ? 'Applying LLDP interface plan…' : 'Apply LLDP interface configuration'}
                      </Button>
                    </>
                  )}
                </>
              )}
            </>
          )}
          {!planningRemoval && !readOnly && (
            <label
              style={{
                display: 'flex',
                gap: 8,
                alignItems: 'start',
                fontSize: 11,
              }}
            >
              <input
                type="checkbox"
                checked={indexAck}
                disabled={busy}
                onChange={(event) => setIndexAck(event.target.checked)}
              />
              <span style={{ minWidth: 0, lineHeight: 1.45 }}>
                I authorize refreshing the router&apos;s package index cache to resolve the exact <code>lldpd</code>{' '}
                installation plan. This installs no package or service.
              </span>
            </label>
          )}
          {(planningRemoval || !readOnly) && (
            <Button
              disabled={busy || username.trim() === '' || (!planningRemoval && !indexAck)}
              onClick={() => void resolvePlan()}
            >
              {busy
                ? 'Resolving package plan…'
                : planningRemoval
                  ? readOnly ? 'Show exact rollback plan (read only)' : 'Show exact rollback plan'
                  : 'Refresh index and show exact install plan'}
            </Button>
          )}
          {plan?.plan && (
            <>
              <div style={{ fontSize: 11, fontWeight: 600 }}>
                Exact {planningRemoval ? 'rollback' : 'installation'} plan from {plan.package_manager}
              </div>
              <pre
                style={{
                  whiteSpace: 'pre-wrap',
                  maxHeight: 220,
                  overflow: 'auto',
                  padding: 8,
                  border: '1px solid var(--border)',
                  borderRadius: 4,
                }}
              >
                {plan.plan}
              </pre>
              {readOnly ? (
                <div style={{ fontSize: 11, color: 'var(--text-muted)' }}>
                  Read-only rollback plan only. Monitor-only mode cannot remove packages, change service state,
                  or apply this plan.
                </div>
              ) : (
                <>
                  <label
                    style={{
                      display: 'flex',
                      gap: 8,
                      alignItems: 'start',
                      fontSize: 11,
                    }}
                  >
                    <input
                      type="checkbox"
                      checked={changeAck}
                      disabled={busy}
                      onChange={(event) => setChangeAck(event.target.checked)}
                    />
                    <span style={{ minWidth: 0, lineHeight: 1.45 }}>
                      I reviewed this exact plan and authorize{' '}
                      {planningRemoval
                        ? 'removing only the controller-owned LLDP capability and restoring the recorded service baseline.'
                        : 'installing these packages, refreshing the router package index once more immediately beforehand to revalidate this plan, and enabling and starting the lldpd service.'}
                    </span>
                  </label>
                  <Button disabled={busy || !changeAck} onClick={() => void applyPlan()}>
                    {busy ? 'Applying…' : planningRemoval ? 'Remove LLDP capability' : 'Install LLDP capability'}
                  </Button>
                </>
              )}
            </>
          )}
        </div>
      )}
      {status?.detail && (
        <div role="alert" style={{ marginTop: 8 }}>
          <Banner tone="critical">{status.detail}</Banner>
        </div>
      )}
      {status?.diagnostics && (
        <details style={{ marginTop: 8 }}>
          <summary>LLDP runtime diagnostic</summary>
          <pre
            style={{
              whiteSpace: 'pre-wrap',
              maxHeight: 260,
              overflow: 'auto',
              padding: 8,
              border: '1px solid var(--border)',
              borderRadius: 4,
            }}
          >
            {status.diagnostics}
          </pre>
        </details>
      )}
      {error && (
        <div role="alert" style={{ marginTop: 8 }}>
          <Banner tone="critical">{error}</Banner>
        </div>
      )}
    </div></PanelSection>
  )
}

/**
 * Re-probe this device's capabilities.
 *
 * The controller probes at adoption and again whenever the firmware changes.
 * This is the manual path, for the cases the automatic trigger cannot see: a
 * package installed, an ACL widened, a radio added.
 *
 * The interesting part of the result is not the list of changes but their
 * classification. "802.11r can no longer be checked" and "802.11r is gone" look
 * identical in the raw states and mean completely different things — the first
 * is almost always a narrowed ACL on a device that is fine. Rendering them the
 * same colour would recreate, in the UI, exactly the bug the three-state
 * capability model exists to prevent.
 */
function Reprobe({ deviceID, onProbed, onBusy }: { deviceID: number; onProbed: () => void; onBusy?: (busy: boolean) => void }) {
  const [busy, setBusy] = useState(false)
  useBusyReport(busy, onBusy)
  const [res, setRes] = useState<ReprobeResult | null>(null)
  const [err, setErr] = useState('')

  const run = async () => {
    setBusy(true)
    setErr('')
    try {
      const r = await api.reprobe(deviceID)
      setRes(r)
      onProbed()
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy(false)
    }
  }

  const changes = res?.changes ?? []

  return (
    <PanelSection title="Capabilities"><div>
      <Button onClick={run} disabled={busy}>
        {busy ? 'Probing…' : 'Re-probe capabilities'}
      </Button>
      <div style={{ fontSize: 11, color: 'var(--text-muted)', marginTop: 6 }}>
        Re-reads what this device can do. Runs automatically after a firmware change; do it by hand after installing a
        package or widening the ACL. It is a burst of reads, so routine polling is suspended while it runs.
      </div>

      {err && (
        <div role="alert" style={{ marginTop: 8 }}>
          <Banner tone="critical">{err}</Banner>
        </div>
      )}

      {res?.role_fit && res.role_fit.length > 0 && (
        <div style={{ marginTop: 8, display: 'grid', gap: 6 }}>
          {res.role_fit.map((r) => (
            <Banner key={r} tone="warning">
              {r}
            </Banner>
          ))}
        </div>
      )}

      {res?.unchanged && (
        <div style={{ fontSize: 12, color: 'var(--text-secondary)', marginTop: 8 }}>
          Probed — nothing changed. {res.summary}
        </div>
      )}

      {changes.length > 0 && (
        <div style={{ marginTop: 10, display: 'grid', gap: 6 }}>
          {changes.map((c, i) => (
            <div
              key={i}
              style={{
                fontSize: 11,
                borderLeft: `2px solid ${effectTone(c.effect)}`,
                paddingLeft: 8,
              }}
            >
              <div style={{ display: 'flex', gap: 8, alignItems: 'baseline' }}>
                <code style={{ color: 'var(--text-primary)' }}>{c.name}</code>
                <span style={{ color: effectTone(c.effect) }}>{effectLabel(c.effect)}</span>
              </div>
              <div style={{ color: 'var(--text-secondary)' }}>{c.detail}</div>
            </div>
          ))}
          {res && res.actionable === 0 && (
            <div style={{ fontSize: 11, color: 'var(--text-muted)' }}>
              None of these change what this device can be sent — they are changes in what the controller can see.
            </div>
          )}
        </div>
      )}
    </div></PanelSection>
  )
}

/** Colour by what the change licenses you to conclude, not by whether it reads
 *  as good news. A visibility change is muted because the device did not
 *  change; showing it in the "lost" colour sends someone hunting a fault. */
function effectTone(e: CapEffect): string {
  switch (e) {
    case 'gained':
      return 'var(--good)'
    case 'lost':
      return 'var(--critical)'
    case 'changed':
      return 'var(--warning)'
    default:
      return 'var(--text-muted)'
  }
}

function effectLabel(e: CapEffect): string {
  switch (e) {
    case 'now-observable':
      return 'visible now (may have been there all along)'
    case 'no-longer-observable':
      return 'can no longer be checked — not a loss'
    case 'first-observation':
      return 'first reading'
    default:
      return e
  }
}

/**
 * The DEVICE-BUDGET hardware class, and what "?" actually means.
 *
 * `?` is not "the probe failed" and not "unclassifiable hardware". It means the
 * SoC family has never been measured by this project — `classify()` covers
 * mvebu, filogic/MT7981 and MT7621, and everything else is most old routers:
 * ath79, ramips/MT7620, ipq40xx, bcm53xx, lantiq. Rendering a bare `?` invites
 * an operator to go looking for a fault; naming the target tells them what the
 * controller is actually looking at, which is the only thing that would let
 * them (or anyone) close the gap.
 *
 * Deliberately NOT solved by adding targets to the map. A class carries a CPU
 * and RAM budget, and assigning one from a family nobody has measured would be
 * a guess wearing a measurement's clothes. The consequence of `?` is mild and
 * correct: the conservative poll default, and no CPU figure claimed.
 */
export function DeviceClass({ cls, target }: { cls?: string | null; target?: string }) {
  if (!cls) {
    return <Unknown why="the capability probe has not classified this device" />
  }
  if (cls !== '?') {
    return <>{cls}</>
  }
  return (
    <span>
      ?{' '}
      <span style={{ color: 'var(--text-muted)', fontSize: 11 }}>
        {target ? `— ${target} ` : ''}has not been measured, so this device is polled at the conservative default and no
        CPU cost is claimed for it
      </span>
    </span>
  )
}

/**
 * What it would take to bring a foreign SSID under management — and the reason
 * oonfeeWRT will not do it for you.
 *
 * The controller only manages sections it wrote, because that is what makes
 * un-adopt a promise rather than a hope: it can put back exactly what it added.
 * Automating a takeover means deleting a section it did not write, which is the
 * one thing that rule exists to forbid. Two automated designs were written and
 * reviewed before this one, and both would have confirmed their own
 * irreversible step with a health check that could not see it.
 *
 * So this prints the recipe and the cost, and the operator runs it on their own
 * device. The other half is the note: most foreign SSIDs should simply be left
 * alone, and someone who has decided that deserves to stop being asked.
 */
function TakeoverBriefBlock({ deviceID, b, onNoted }: { deviceID: number; b: Broadcast; onNoted: () => void }) {
  const [open, setOpen] = useState(false)
  const [note, setNote] = useState(b.brief?.note ?? '')
  const [saving, setSaving] = useState(false)
  const [noteErr, setNoteErr] = useState('')
  const brief = b.brief

  return (
    <div style={{ fontSize: 11, color: 'var(--text-secondary)', marginTop: 2 }}>
      <div>
        oonfeeWRT did not create this network — it is section <code>{b.section || 'unknown'}</code> on the device, from
        before adoption or made by hand. The controller leaves config it did not write alone.
      </div>
      {brief?.note && (
        <div style={{ color: 'var(--text-muted)', marginTop: 2 }}>
          Left alone deliberately: {brief.note}
          {brief.decided_by ? ` — ${brief.decided_by}` : ''}
        </div>
      )}
      <button
        onClick={() => setOpen((v) => !v)}
        style={{
          background: 'none',
          border: 'none',
          padding: 0,
          marginTop: 2,
          color: 'var(--accent-text)',
          cursor: 'pointer',
          font: 'inherit',
        }}
      >
        {open ? 'Hide' : 'What would it take to manage this?'}
      </button>

      {open && brief && (
        <div
          style={{
            borderLeft: '2px solid var(--border-strong)',
            paddingLeft: 8,
            marginTop: 6,
            display: 'grid',
            gap: 6,
          }}
        >
          {!brief.safe_to_disable ? (
            <div style={{ color: 'var(--warning)' }}>{brief.refusal}</div>
          ) : (
            <>
              <div>
                Run this on the device. oonfeeWRT will not do it for you: it would mean deleting config it did not
                write, and then it could not put it back.
              </div>
              <pre
                style={{
                  margin: 0,
                  padding: 8,
                  overflowX: 'auto',
                  background: 'var(--surface-2)',
                  color: 'var(--text-primary)',
                }}
              >
                {brief.recipe?.join('\n')}
              </pre>
              <div>Then recreate it as a wireless network here. What it costs:</div>
              <ul style={{ margin: 0, paddingLeft: 18 }}>
                {brief.cost?.map((c: string) => (
                  <li key={c}>{c}</li>
                ))}
              </ul>
            </>
          )}

          <div>
            Or leave it alone and say why — it stops being an open question and the reason survives for whoever looks
            next.
          </div>
          <div style={{ display: 'flex', gap: 6 }}>
            <input
              aria-label={`Reason for leaving ${b.ssid || b.section || 'this network'} unmanaged`}
              value={note}
              onChange={(e) => setNote(e.target.value)}
              placeholder="e.g. guest network a flatmate maintains by hand"
              style={{ flex: 1, font: 'inherit', padding: 4 }}
            />
            <Button
              disabled={saving}
              onClick={async () => {
                setSaving(true)
                setNoteErr('')
                try {
                  await api.noteForeign(deviceID, b.section ?? '', b.ssid, note)
                  onNoted()
                } catch (e) {
                  // Reported, not swallowed. request() throws on any non-2xx,
                  // and a try/finally with no catch left a rejected write
                  // looking exactly like a successful one — the operator
                  // believes a decision is recorded that is not.
                  setNoteErr(e instanceof Error ? e.message : String(e))
                } finally {
                  setSaving(false)
                }
              }}
            >
              {note.trim() ? 'Record' : 'Clear'}
            </Button>
          </div>
          {noteErr && (
            <div role="alert" style={{ color: 'var(--critical, #d05a5a)' }}>
              The note was not saved: {noteErr}
            </div>
          )}
        </div>
      )}
    </div>
  )
}

/**
 * The device name, editable in place.
 *
 * The default is the device's own board model — "TP-Link Archer C6 v2" rather
 * than "ap-192-168-1-2" — which is what someone recognises when looking at a
 * shelf of routers. That default only breaks down when a site has two of the
 * same model, so the name has to be editable, and until now it was not: there
 * was no rename anywhere, in the store, the API or here.
 *
 * Clearing the field restores the model rather than being refused. That is the
 * useful reading of an empty box, and it is adoption's own fallback chain, so
 * "undo my rename" needs no separate control.
 */
function DeviceName({ detail, onRenamed }: { detail: DeviceDetail; onRenamed: () => void }) {
  const [editing, setEditing] = useState(false)
  const [draft, setDraft] = useState(detail.name)
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')

  async function save() {
    setBusy(true)
    setErr('')
    try {
      await api.renameDevice(detail.id, draft)
      setEditing(false)
      onRenamed()
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy(false)
    }
  }

  if (!editing) {
    return (
      <span style={{ display: 'inline-flex', gap: 8, alignItems: 'center' }}>
        {detail.name || detail.mac}
        <Button
          aria-label={`Rename ${detail.name || detail.mac}`}
          onClick={() => {
            setDraft(detail.name)
            setErr('')
            setEditing(true)
          }}
        >
          Rename
        </Button>
      </span>
    )
  }
  return (
    <span style={{ display: 'grid', gap: 4 }}>
      <span style={{ display: 'inline-flex', gap: 6, alignItems: 'center' }}>
        <input
          aria-label={`New name for ${detail.name || detail.mac}`}
          value={draft}
          autoFocus
          onChange={(e) => setDraft(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === 'Enter') save()
            if (e.key === 'Escape') setEditing(false)
          }}
          style={{
            background: 'var(--surface-2)',
            color: 'var(--text-primary)',
            border: '1px solid var(--border)',
            borderRadius: 4,
            padding: '4px 6px',
            fontSize: 12,
            minWidth: 220,
          }}
        />
        <Button kind="primary" disabled={busy} onClick={save}>
          {busy ? 'Saving…' : 'Save'}
        </Button>
        <Button disabled={busy} onClick={() => setEditing(false)}>
          Cancel
        </Button>
      </span>
      <span style={{ fontSize: 11, color: 'var(--text-muted)' }}>
        Leave it empty to go back to the name the device reports for itself.
      </span>
      {err && (
        <span role="alert" style={{ fontSize: 11, color: 'var(--critical)' }}>
          {err}
        </span>
      )}
    </span>
  )
}
