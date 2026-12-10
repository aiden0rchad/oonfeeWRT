import { Fragment, useCallback, useEffect, useId, useLayoutEffect, useRef, useState, useSyncExternalStore } from 'react'
import type { MouseEvent, ReactNode, RefObject } from 'react'
import { ApiError, api } from '../lib/api'
import type {
  AccountRole,
  Dashboard as DashboardData,
  DashboardAccessPoint,
  DashboardMetric,
  DashboardWAN,
  Device,
  EventRow,
  SpeedTestCollection,
  SpeedTestJob,
  WiFiQuality,
} from '../lib/api'
import type { AlertResponse } from '../lib/alerts'
import { ipv6RACondition } from '../lib/eventCondition'
import { Button, DetailsPopover, Status, Unknown, closeOutOfSight, useAnchoredPanel, useHoverDismiss } from '../components/ui'
import { average, dateTimeMs, decimal, duration, latency, lowerBound, percent, rate, timeOfDay, volume } from '../lib/format'
import { Age, Quantity } from '../components/Quantity'
import { Trend } from '../components/Trend'
import { WiFiQualityMethod, WiFiQualityRadios, WiFiQualitySummary } from '../components/WiFiQuality'
import { coverageText, qualityScore } from '../lib/wifiQuality'
import { attentionGroups, deviceName, weightOf } from '../lib/dashboardAttention'
import type { Attention, AttentionItem } from '../lib/dashboardAttention'
import { headline } from '../lib/dashboardHeadline'
import type { Headline } from '../lib/dashboardHeadline'
import {
  deviceStateMismatch,
  eventText,
  lanExclusions,
  monitorOnlyUplinks,
  reachability,
  validCount,
  validWANValue,
} from '../lib/dashboardFacts'
import { axisCeiling, reachCells, seriesPaths, slotTimes, slotValues } from '../lib/dashboardSeries'
import { evidenceStale, REFRESH_MS } from '../lib/dashboardEvidence'
import './Dashboard.css'
import {
  comparesWithPlan, contractedFor, jobTime, measuredFor, notComparedReason, planComparison, planRate, SPEED_CAVEAT,
  SPEED_HISTORY_ANCHOR, sourceLabel, sourceOf, sourcesOf, vantageOf,
} from '../lib/speedtest'
import { SpeedTestProvider } from './SpeedTestProvider'
import { SpeedSourcePicker } from '../components/SpeedSourcePicker'

/** The screens the dashboard can send the reader to. */
export type DashboardTarget = 'devices' | 'clients' | 'topology' | 'alerts' | 'logs' | 'statistics'

/** Something that is still loading shows nothing for this long, so a fast load does not flash (design direction 4.10). */
const REVEAL_MS = 150
/** After this long a request that is still running says so (design direction 4.10). */
const SLOW_MS = 10_000
const MAX_ROWS = 5
/** Rows per group below 720 px, so the list never pushes the Internet chart off the first screen. */
const NARROW_ROWS = 3

const plural = (n: number, singular: string, many = `${singular}s`) => `${decimal(n)} ${n === 1 ? singular : many}`

function errorText(error: unknown) {
  return error instanceof Error ? error.message : String(error)
}

/** True once `active` has lasted `ms`, false again as soon as it ends. */
function useElapsed(active: boolean, ms: number) {
  const [elapsed, setElapsed] = useState(false)
  useEffect(() => {
    setElapsed(false)
    if (!active) return
    const timer = window.setTimeout(() => setElapsed(true), ms)
    return () => window.clearTimeout(timer)
  }, [active, ms])
  return elapsed
}

/** True once `pending` has lasted ten seconds. */
const useStillLoading = (pending: boolean) => useElapsed(pending, SLOW_MS)

/** Dashboard.css lays the sections out in two columns from this width (design direction 4.11). */
const TWO_COLUMNS_QUERY = '(min-width: 1024px)'

const twoColumnsNow = () => typeof window.matchMedia === 'function' && window.matchMedia(TWO_COLUMNS_QUERY).matches

/** The scrolling box that clips `element`, or null when only the viewport does. */
function scrollParent(element: HTMLElement) {
  for (let parent = element.parentElement; parent && parent !== document.body; parent = parent.parentElement) {
    const { overflowX, overflowY } = getComputedStyle(parent)
    const scrolls = /auto|scroll|overlay/
    if ((scrolls.test(overflowY) && parent.scrollHeight > parent.clientHeight) ||
        (scrolls.test(overflowX) && parent.scrollWidth > parent.clientWidth)) return parent
  }
  return null
}

/** True when `element` lies fully inside the viewport and inside the box that scrolls it. */
function fullyVisible(element: HTMLElement) {
  const rect = element.getBoundingClientRect()
  const inside = (top: number, left: number, bottom: number, right: number) =>
    rect.top >= top && rect.left >= left && rect.bottom <= bottom && rect.right <= right
  if (!inside(0, 0, window.innerHeight, window.innerWidth)) return false
  const box = scrollParent(element)
  if (!box) return true
  const area = box.getBoundingClientRect()
  return inside(area.top, area.left, area.bottom, area.right)
}

/**
 * Whether the sections stand in two columns. Each column is its own stack, and
 * the sections that change column with the width (Needs attention, Recent
 * activity) are rendered in the one that keeps the document order equal to
 * the reading order, so the keyboard never jumps between columns.
 *
 * Changing column recreates those sections. Given the dashboard's `root`, the
 * `data-focus-key` of the focused control is read in the render that first
 * sees the new width, whichever render that is. When the new columns are in
 * place and focus has fallen out of the dashboard, the control carrying that
 * key is focused again, and scrolled into view only if it is not already fully
 * visible. Nothing is remembered between column changes, so a control that lost
 * focus earlier (a data update removed it) is never focused again.
 */
function useTwoColumns(root?: RefObject<HTMLElement | null>) {
  const held = useRef<string | null>(null)
  const subscribe = useCallback((onChange: () => void) => {
    if (typeof window.matchMedia !== 'function') return () => {}
    const query = window.matchMedia(TWO_COLUMNS_QUERY)
    query.addEventListener('change', onChange)
    return () => query.removeEventListener('change', onChange)
  }, [])
  const twoColumns = useSyncExternalStore(subscribe, twoColumnsNow)
  const committed = useRef(twoColumns)

  if (twoColumns !== committed.current) {
    // Reading the DOM during render is safe here: the old columns are still the
    // committed tree and still hold focus, useSyncExternalStore renders this
    // update synchronously, and a repeated render (StrictMode) writes the same key.
    const active = document.activeElement
    held.current = active instanceof HTMLElement && root?.current?.contains(active)
      ? active.dataset.focusKey ?? null
      : null
  }

  useLayoutEffect(() => {
    committed.current = twoColumns
    const key = held.current
    held.current = null
    const box = root?.current
    if (!box || key == null) return
    const active = document.activeElement
    if (active && active !== document.body) return
    for (const control of box.querySelectorAll<HTMLElement>('[data-focus-key]')) {
      if (control.dataset.focusKey !== key) continue
      control.focus({ preventScroll: true })
      if (!fullyVisible(control)) control.scrollIntoView({ block: 'nearest', inline: 'nearest' })
      return
    }
  }, [twoColumns, root])

  return twoColumns
}

/** A real link to another screen (and a section of it); a plain click navigates inside the app. */
function ScreenLink({ to, hash, onNavigate, className = 'dash-link', focusKey, children }: {
  to: DashboardTarget
  /** The id of the section the link lands on. */
  hash?: string
  onNavigate: (target: DashboardTarget) => void
  className?: string
  /** Names the link for `useTwoColumns` when its section changes column. */
  focusKey?: string
  children: ReactNode
}) {
  const href = `/${to}${hash ? `#${hash}` : ''}`
  return (
    <a
      className={className}
      href={href}
      data-focus-key={focusKey}
      onClick={(event: MouseEvent<HTMLAnchorElement>) => {
        if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
        event.preventDefault()
        onNavigate(to)
        // Navigation pushed the bare path; the section is named on the same entry.
        if (hash) window.history.replaceState(window.history.state, '', href)
      }}
    >
      {children}
    </a>
  )
}

/** State as a dot and a word, in the colours of `Status`, for words `Status` does not know. */
function StateWord({ tone, children }: { tone: 'critical' | 'warning' | 'accent' | 'paused' | 'unknown'; children: ReactNode }) {
  return (
    <span className="ui-status" data-tone={tone}>
      <span className="ui-status-dot" aria-hidden />
      <span className="ui-status-word">{children}</span>
    </span>
  )
}

function Section({ title, aside, className, children }: {
  title: string
  aside?: ReactNode
  className: string
  children: ReactNode
}) {
  const id = useId()
  return (
    <section className={`dash-section ${className}`} aria-labelledby={id}>
      <div className="dash-section-head">
        <h2 id={id}>{title}</h2>
        {aside}
      </div>
      {children}
    </section>
  )
}

function usable(metric: DashboardMetric | undefined): metric is DashboardMetric & { value: number } {
  // A metric flagged unavailable is unknown even if it still carries a number.
  return !!metric && metric.status !== 'unavailable' && validWANValue(metric.kind, metric.value)
}

/** Airtime as an integer percent; a positive share below half a percent is "< 1", never a zero. */
const airtime = (value: number) => (value > 0 && value < 0.5 ? '< 1' : decimal(value))

/**
 * A metric's latest value: the figure, "—" with the reason, or the figure and
 * when it was last observed: a clock time, or how long ago when `now` is given.
 */
function MetricValue({ metric, format, percentUnit, missing, now }: {
  metric: DashboardMetric | undefined
  format: (value: number, unit: string) => string
  /** The figure is a percentage standing beside figures with units: its sign is set as one. */
  percentUnit?: boolean
  /** The reason shown when the payload carries none. */
  missing: string
  now?: number
}) {
  if (!usable(metric)) return <Unknown why={metric?.meaning || missing} />
  return (
    <>
      <Quantity text={format(metric.value, metric.unit)} percent={percentUnit} />
      {metric.status === 'last_observed' && (
        <span className="dash-observed">
          {' '}
          {metric.as_of == null
            ? 'last observed at an unknown time'
            : now == null
              ? `last observed ${timeOfDay(metric.as_of / 1000)}`
              : <Age ms={metric.as_of} now={now} prefix="last observed " />}
        </span>
      )}
    </>
  )
}

// ---- headline ----

function HeadlineBlock({ line, pendingSlow, attentionID, onNavigate }: {
  line: Headline
  pendingSlow: boolean
  attentionID: string
  onNavigate: (target: DashboardTarget) => void
}) {
  // One polite live region for a changed headline. The first sentence is not
  // announced here: focus lands on the heading when the page opens.
  const [announcement, setAnnouncement] = useState('')
  const spoken = useRef<string | null>(null)
  useEffect(() => {
    if (spoken.current !== null && spoken.current !== line.sentence) setAnnouncement(line.sentence)
    spoken.current = line.sentence
  }, [line.sentence])

  // The pending sentence ("Checking alert rules…") is not shown for the first 150 ms.
  const revealed = useElapsed(line.rule == null, REVEAL_MS)
  const sentence = line.rule == null && !revealed ? '' : line.sentence
  const more = line.more && line.note ? `${line.more[0].toUpperCase()}${line.more.slice(1)}` : line.more
  return (
    <header className="dash-head">
      <h1 className="dash-headline" tabIndex={-1}>
        {line.tone && <span className="dash-headline-dot" data-tone={line.tone} aria-hidden />}
        {sentence}
      </h1>
      <p className="dash-subline">
        {line.rule == null && pendingSlow && 'Still loading…'}
        {line.note}
        {line.note && more && ' '}
        {more && (
          <>
            <a
              className="dash-link"
              href={`#${attentionID}`}
              onClick={(event) => {
                event.preventDefault()
                const target = document.getElementById(attentionID)
                target?.scrollIntoView({ block: 'start' })
                target?.focus()
              }}
            >
              {more}
            </a>
            {line.gates.length > 0 && '. '}
          </>
        )}
        {!more && line.note && line.gates.length > 0 && ' '}
        {line.gates.join(' ')}
        {line.facts?.map((fact, index) => (
          <span key={fact.key}>
            {index > 0 && <span className="dash-separator" aria-hidden> · </span>}
            <ScreenLink to={fact.target} onNavigate={onNavigate}>{fact.text}</ScreenLink>
          </span>
        ))}
      </p>
      <p className="dash-sr" aria-live="polite">{announcement}</p>
    </header>
  )
}

// ---- fleet summary ----

function FleetGlyph({ kind }: { kind: 'internet' | 'gateway' | 'devices' | 'clients' }) {
  return (
    <svg className="dash-fleet-glyph" width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor"
      strokeWidth="1.25" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true" focusable="false">
      {kind === 'internet' ? <>
        <circle cx="8" cy="8" r="6.25" />
        <ellipse cx="8" cy="8" rx="2.75" ry="6.25" />
        <path d="M1.75 8h12.5" />
      </> : kind === 'gateway' ? <>
        <rect x="1.75" y="8.5" width="12.5" height="5" rx="1.25" />
        <path d="M4.75 8.5V4M11.25 8.5V4M4.5 11h.01M7 11h.01M9.5 11h2" />
      </> : kind === 'devices' ? <>
        <rect x="1.75" y="5" width="12.5" height="6" rx="1.25" />
        <path d="M4.5 8h1M7.5 8h1M10.5 8h1" />
      </> : <>
        <rect x="3" y="3.5" width="10" height="7" rx="1" />
        <path d="M1.75 12.75h12.5" />
      </>}
    </svg>
  )
}

/**
 * Fleet totals as one strip. These are totals, not a path: the payload has no
 * per-gateway hierarchy, so nothing here is drawn as connected or parented.
 */
function FleetSummary({ data, devices, devicesLoaded, onNavigate, onOpenDevice }: {
  data: DashboardData
  devices: Device[]
  devicesLoaded: boolean
  onNavigate: (target: DashboardTarget) => void
  onOpenDevice: (deviceID: number) => void
}) {
  const id = useId()
  const reachable = data.wan?.metrics?.reachable
  const reach = reachability(reachable)
  const gateways = data.gateway_uplinks ?? []
  const gatewayIDs = new Set(gateways.map((gateway) => gateway.device_id))
  const others = devices.filter((device) => !gatewayIDs.has(device.id))
  const functionsOf = (device: Device) => device.functions ?? [device.role]
  const accessPoints = others.filter((device) => functionsOf(device).includes('ap')).length
  const switches = others.filter((device) => !functionsOf(device).includes('ap') && functionsOf(device).includes('switch')).length
  const rest = others.length - accessPoints - switches
  const kinds = [
    switches > 0 ? plural(switches, 'switch', 'switches') : '',
    accessPoints > 0 ? plural(accessPoints, 'access point') : '',
    rest > 0 ? plural(rest, 'other device') : '',
  ].filter(Boolean)
  const count = (status: Device['status']) => others.filter((device) => device.status === status).length
  const elsewhere = lanExclusions(data)

  return (
    <section className="dash-fleet-section" aria-labelledby={id}>
      <h2 className="dash-sr" id={id}>Fleet summary</h2>
      <ul className="dash-fleet">
        <li>
          <ScreenLink to="statistics" onNavigate={onNavigate} className="dash-fleet-entry">
            <FleetGlyph kind="internet" />Internet
          </ScreenLink>
          {reach === 'no-reply' && data.wan?.metrics?.reachable?.status === 'fresh' && <StateWord tone="critical">no reply</StateWord>}
          {(reach === 'unknown' || data.wan?.metrics?.reachable?.status !== 'fresh') && <StateWord tone="unknown">unknown</StateWord>}
        </li>
        {gateways.map((gateway) => {
          const record = devices.find((device) => device.id === gateway.device_id)
          const invalid = !!gateway.management_mode_error || !!gateway.function_error
          const monitor = gateway.management_mode === 'monitor_only'
          return (
            <li key={gateway.device_id}>
              <button type="button" className="dash-fleet-entry" onClick={() => onOpenDevice(gateway.device_id)}>
                <FleetGlyph kind="gateway" />{gateway.name}
              </button>
              {invalid
                ? <StateWord tone="critical">invalid configuration</StateWord>
                : record?.status === 'paused'
                  ? <StateWord tone="paused">paused</StateWord>
                  : record?.status === 'offline'
                    ? <StateWord tone="critical">offline</StateWord>
                    : gateway.state === 'missing' && !monitor
                      ? <StateWord tone="critical">no route</StateWord>
                      : null}
              {!invalid && monitor && <span className="dash-fleet-note">monitor only</span>}
            </li>
          )
        })}
        {devicesLoaded ? kinds.length > 0 && (
          <li>
            <ScreenLink to="devices" onNavigate={onNavigate} className="dash-fleet-entry">
              <FleetGlyph kind="devices" />{kinds.join(', ')}
            </ScreenLink>
            {count('offline') > 0 && <StateWord tone="critical">{decimal(count('offline'))} offline</StateWord>}
            {count('pending') > 0 && <StateWord tone="warning">{decimal(count('pending'))} not adopted</StateWord>}
            {count('paused') > 0 && <StateWord tone="paused">{decimal(count('paused'))} paused</StateWord>}
            {count('unknown') > 0 && <StateWord tone="unknown">{decimal(count('unknown'))} not polled yet</StateWord>}
          </li>
        ) : (
          <li>
            <ScreenLink to="devices" onNavigate={onNavigate} className="dash-fleet-entry">
              <FleetGlyph kind="devices" />
              {deviceStateMismatch(data.devices) ? 'Devices' : plural(data.devices.total, 'device')}
            </ScreenLink>
            {deviceStateMismatch(data.devices) &&
              <Unknown why="the reported state counts do not match the inventory total" />}
          </li>
        )}
        <li>
          <ScreenLink to="clients" onNavigate={onNavigate} className="dash-fleet-entry">
            <FleetGlyph kind="clients" />
            {!validCount(data.active_devices)
              ? 'Clients'
              : data.active_devices === 0 ? 'No clients connected' : plural(data.active_devices, 'client')}
          </ScreenLink>
          {!validCount(data.active_devices) && <Unknown why="the controller did not report a client count" />}
          {validCount(data.active_devices) && !data.wireless_clients_complete && (
            <span className="dash-fleet-note">
              Wi-Fi count{' '}
              <Unknown why={`${(data.wireless_clients_unknown_on ?? []).join(', ') || 'one or more devices'} did not report their current station set`} />
              {validCount(data.wireless_clients) && data.wireless_clients > 0 && `, at least ${decimal(data.wireless_clients)} identified`}
            </span>
          )}
          {elsewhere.length > 0 && <span className="dash-fleet-note">{elsewhere.join(', ')} not counted</span>}
        </li>
      </ul>
    </section>
  )
}

// ---- needs attention ----

const groupScreen = { alerts: 'Alerts', devices: 'Devices', logs: 'Logs' } as const

function AttentionRow({ item, extra, onNavigate, onOpenDevice }: {
  item: AttentionItem
  /** Beyond the narrow-width cap: hidden below 720 px and counted in "and N more" there. */
  extra: boolean
  onNavigate: (target: DashboardTarget) => void
  onOpenDevice: (deviceID: number) => void
}) {
  const deviceID = item.deviceID
  return (
    <li data-extra={extra || undefined}>
      <button
        type="button"
        className="dash-row dash-row-button"
        data-focus-key={`attention:${item.group}:${item.key}`}
        onClick={() => (deviceID != null ? onOpenDevice(deviceID) : onNavigate(item.group))}
      >
        <StateWord tone={item.tone}>{item.status}</StateWord>
        <span className="dash-row-text">{item.text}</span>
        {(item.device || item.occurrences != null || item.at != null) && (
          <span className="dash-row-meta">
            {item.device && <span>{item.device}</span>}
            {item.occurrences != null && <span>{plural(item.occurrences, 'occurrence')}</span>}
            {item.at != null && <Age seconds={item.at} />}
          </span>
        )}
        <span className="dash-sr">, opens {deviceID != null ? 'the device' : groupScreen[item.group]}</span>
      </button>
    </li>
  )
}

function NeedsAttention({ list, id, onNavigate, onOpenDevice }: {
  list: Attention
  id: string
  onNavigate: (target: DashboardTarget) => void
  onOpenDevice: (deviceID: number) => void
}) {
  return (
    <section className="dash-section dash-attention" aria-labelledby={id}>
      <div className="dash-section-head">
        <h2 id={id} tabIndex={-1} data-focus-key="attention:heading">Needs attention</h2>
        <span className="dash-count num">{list.incomplete ? lowerBound(list.count) : decimal(list.count)}</span>
      </div>
      {list.evaluation === 'never' && (
        <p className="dash-hint" role="status">Waiting for the first rule evaluation. Stored rule state is not a new check.</p>
      )}
      {list.evaluation === 'stale' && (
        <p className="dash-hint" role="status">
          Rule evaluation is not recent. These are retained states, not current health confirmation.
        </p>
      )}
      {list.incomplete && (
        <p className="dash-hint" role="status">
          Incomplete: {list.unavailable.join(', ')} could not be checked, so this list may be missing items.
        </p>
      )}
      {attentionGroups.map(({ group, label }) => {
        const rows = list.items.filter((item) => item.group === group)
        if (rows.length === 0) return null
        return (
          <div className="dash-group" data-group={group} key={group}>
            <h3>{label} ({decimal(weightOf(rows))})</h3>
            <ul className="dash-rows">
              {rows.slice(0, MAX_ROWS).map((item, index) => (
                <AttentionRow key={item.key} item={item} extra={index >= NARROW_ROWS}
                  onNavigate={onNavigate} onOpenDevice={onOpenDevice} />
              ))}
              {rows.length > MAX_ROWS && (
                <li className="dash-more" data-width="wide">and {decimal(rows.length - MAX_ROWS)} more</li>
              )}
              {rows.length > NARROW_ROWS && (
                <li className="dash-more" data-width="narrow">and {decimal(rows.length - NARROW_ROWS)} more</li>
              )}
            </ul>
          </div>
        )
      })}
    </section>
  )
}

// ---- internet ----

const CHART = { width: 720, height: 200, top: 6, base: 199 }

/**
 * How old a section's evidence is, beside its heading: nothing while it is
 * current, a plain age after one refresh interval, and a warning dot with the
 * age once `evidenceStale` says so. The figures stay in place either way.
 */
function AgeNote({ asOf, bucketMs, now, prefix, stale = false }: {
  asOf: number
  bucketMs: number | undefined
  now: number
  prefix: string
  /** True when the payload itself says the evidence is not current. */
  stale?: boolean
}) {
  const old = stale || evidenceStale(asOf, bucketMs, now)
  if (!old && now - asOf <= REFRESH_MS) return null
  return (
    <span className="dash-age" data-stale={old || undefined}>
      {old && <span className="dash-dot" data-tone="warning" aria-hidden />}
      <Age ms={asOf} now={now} prefix={prefix} />
    </span>
  )
}

function EvidenceAge({ wan, now }: { wan: DashboardWAN | null | undefined; now: number }) {
  if (!wan?.as_of || wan.freshness === 'unavailable') return <span className="dash-age">evidence time unavailable</span>
  const current = wan.freshness === 'fresh'
  return <AgeNote asOf={wan.as_of} bucketMs={wan.bucket_ms} now={now} stale={!current} prefix={current ? 'updated ' : 'last observed '} />
}

function ReachabilityTimeline({ values, target, span }: { values: Array<number | null>; target: string; span: string }) {
  const cells = reachCells(values)
  const count = (state: (typeof cells)[number]) => cells.filter((cell) => cell === state).length
  const summary = cells.length === 0
    ? `Reachability of ${target}: no measurements in this window`
    : `Reachability of ${target}${span}: ${plural(count('reply'), 'five-minute interval')} with a reply, ` +
      `${decimal(count('no-reply'))} without a reply, ${decimal(count('none'))} not measured`
  return (
    <div className="dash-reach">
      <div className="dash-reach-head">
        <span>Ping to {target}</span>
        <span className="dash-legend" aria-hidden>
          <span><i data-state="reply" />reply</span>
          <span><i data-state="no-reply" />no reply</span>
          <span><i data-state="none" />not measured</span>
        </span>
      </div>
      {cells.length === 0 ? (
        <p className="dash-empty" role="img" aria-label={summary}>No reachability measurements in this window.</p>
      ) : (
        <svg className="dash-reach-strip" viewBox={`0 0 ${cells.length} 12`} preserveAspectRatio="none" role="img" aria-label={summary}>
          {cells.map((cell, index) => (
            <rect key={index} data-state={cell} x={index + 0.1} y={cell === 'none' ? 0.5 : 0} width={0.8}
              height={cell === 'none' ? 11 : 12} />
          ))}
        </svg>
      )}
    </div>
  )
}

/** One zero-based chart: download as the accent line over a faint area, upload as a muted line. */
function TrafficChart({ times, bucket, download, upload, span, now }: {
  times: number[]
  bucket: number
  download: DashboardMetric | undefined
  upload: DashboardMetric | undefined
  span: string
  now: number
}) {
  // The WAN series are bytes per second; the chart, like every rate, is in bits per second.
  const bits = (metric: DashboardMetric | undefined) => {
    const factor = metric?.unit === 'B/s' ? 8 : 1
    return slotValues(times, metric, bucket).map((value) => (value == null ? null : value * factor))
  }
  const down = bits(download)
  const up = bits(upload)
  const observed = (values: Array<number | null>) => values.filter((value): value is number => value != null)
  const all = [...observed(down), ...observed(up)]
  const ceiling = axisCeiling(Math.max(0, ...all))
  const downPaths = seriesPaths(down, ceiling, CHART)
  const upPaths = seriesPaths(up, ceiling, CHART)
  const describe = (label: string, values: Array<number | null>) => {
    const seen = observed(values)
    return seen.length === 0
      ? `${label}: no samples`
      : `${label}: ${decimal(seen.length)} of ${plural(values.length, 'interval')} observed, ` +
        `latest ${rate(seen[seen.length - 1])}, peak ${rate(Math.max(...seen))}`
  }
  const summary = `Internet traffic${span} in five-minute averages, zero-based scale to ${rate(ceiling)}. ` +
    `${describe('Download', down)}. ${describe('Upload', up)}.`
  const end = times.length > 0 ? times[times.length - 1] + bucket : 0
  const ticks = times.length === 0
    ? []
    : bucket > 0
      ? [0, 1, 2, 3].map((step) => times[0] + (step * (end - times[0])) / 3)
      : [times[0], times[times.length - 1]]
  const labels = ticks.map((tick) => timeOfDay(tick / 1000, now))
  // A label that carries its date is several times as wide as a clock time.
  const dated = labels.some((label) => label.includes(' '))
  const mid = (CHART.top + CHART.base) / 2

  return (
    <figure className="dash-chart">
      <div className="dash-chart-frame">
        <div className="dash-chart-scale" aria-hidden>
          <span style={{ top: `${(CHART.top / CHART.height) * 100}%` }}><Quantity text={rate(ceiling)} /></span>
          <span style={{ top: `${(mid / CHART.height) * 100}%` }}><Quantity text={rate(ceiling / 2)} /></span>
          <span style={{ top: '100%' }} data-edge="base">0</span>
        </div>
        <div className="dash-chart-plot">
          <svg viewBox={`0 0 ${CHART.width} ${CHART.height}`} preserveAspectRatio="none" role="img" aria-label={summary}>
            <line className="dash-chart-grid" x1="0" x2={CHART.width} y1={CHART.top} y2={CHART.top} />
            <line className="dash-chart-grid" x1="0" x2={CHART.width} y1={mid} y2={mid} />
            <line className="dash-chart-base" x1="0" x2={CHART.width} y1={CHART.base} y2={CHART.base} />
            {downPaths.areas.map((path) => <path key={path} className="dash-chart-area" d={path} />)}
            {upPaths.lines.map((path) => <path key={path} className="dash-chart-line" data-series="upload" d={path} />)}
            {downPaths.lines.map((path) => <path key={path} className="dash-chart-line" data-series="download" d={path} />)}
          </svg>
          {all.length === 0 && <p className="dash-chart-empty">No traffic samples{span || ' in this window'}.</p>}
        </div>
      </div>
      {ticks.length > 0 && (
        <div className="dash-chart-times" data-dated={dated ? '' : undefined} aria-hidden>
          {ticks.map((tick, index) => <span key={tick}>{labels[index]}</span>)}
        </div>
      )}
      <figcaption className="dash-legend">
        <span><i data-series="download" />Download</span>
        <span><i data-series="upload" />Upload</span>
        <span>5-minute averages</span>
      </figcaption>
    </figure>
  )
}

/**
 * The same samples as text: one row per interval, where "Unavailable" is never
 * a zero. The day is printed once, in the caption; a row prints the clock
 * alone unless its day differs from the row before it. Below 720 px
 * Dashboard.css lays each row out as two lines instead of scrolling sideways,
 * so the roles are spelled out: a table that is not displayed as one would
 * otherwise lose them.
 */
function InternetTable({ wan, times }: { wan: DashboardWAN; times: number[] }) {
  const metrics = wan.metrics
  const columns = [metrics.reachable, metrics.latency_ms, metrics.loss_pct, metrics.download_bps, metrics.upload_bps]
    .map((metric) => slotValues(times, metric, wan.bucket_ms))
  const cell = (value: number | null, text: (value: number) => string) =>
    <Quantity text={value == null ? 'Unavailable' : text(value)} />
  return (
    <div className="dash-table-scroll dash-history" role="region" aria-label="Internet history table" tabIndex={0}>
      <table className="dash-table" role="table">
        <caption>{dateTimeMs(times[0]).split(',')[0]}</caption>
        <thead role="rowgroup">
          <tr role="row">
            <th role="columnheader" scope="col">Time</th>
            <th role="columnheader" scope="col">Reply</th>
            <th role="columnheader" scope="col" className="num">Latency</th>
            <th role="columnheader" scope="col" className="num">Loss</th>
            <th role="columnheader" scope="col" className="num">Download</th>
            <th role="columnheader" scope="col" className="num">Upload</th>
          </tr>
        </thead>
        <tbody role="rowgroup">
          {times.map((time, index) => (
            <tr role="row" key={time}>
              <td role="cell">
                <time dateTime={new Date(time).toISOString()}>{timeOfDay(time / 1000, times[index - 1] ?? time)}</time>
              </td>
              <td role="cell">{columns[0][index] == null ? 'Not measured' : columns[0][index]! > 0 ? 'Reply' : 'No reply'}</td>
              <td role="cell" className="num">{cell(columns[1][index], latency)}</td>
              <td role="cell" className="num">{cell(columns[2][index], (value) => percent(value, 1))}</td>
              <td role="cell" className="num">{cell(columns[3][index], (value) => rate(value, metrics.download_bps?.unit))}</td>
              <td role="cell" className="num">{cell(columns[4][index], (value) => rate(value, metrics.upload_bps?.unit))}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  )
}

function Internet({ data, now }: { data: DashboardData; now: number }) {
  const wan = data.wan
  const metrics = wan?.metrics
  const bucket = wan?.bucket_ms && wan.bucket_ms > 0 && wan.to > wan.from ? wan.bucket_ms : 0
  const times = slotTimes(wan, [
    metrics?.reachable, metrics?.latency_ms, metrics?.loss_pct, metrics?.download_bps, metrics?.upload_bps,
  ])
  const span = bucket > 0 && times.length > 0 ? ` over the past ${duration((times.length * bucket) / 1000)}` : ''
  const target = wan?.target || 'the probe target'
  const monitorOnly = monitorOnlyUplinks(data.gateway_uplinks)
  const noTelemetry = 'the controller has no matching WAN telemetry'

  return (
    <Section title="Internet" className="dash-internet" aside={(
      <div className="dash-figures">
        <ul aria-label="Latest internet figures">
          <li><MetricValue metric={metrics?.latency_ms} format={(value) => latency(value)} missing="no current latency measurement" /> latency</li>
          <li><MetricValue metric={metrics?.loss_pct} format={(value) => percent(value, 1)} percentUnit missing="no current loss measurement" /> loss</li>
          <li><MetricValue metric={metrics?.download_bps} format={rate} missing={noTelemetry} /> down</li>
          <li><MetricValue metric={metrics?.upload_bps} format={rate} missing={noTelemetry} /> up</li>
        </ul>
        <EvidenceAge wan={wan} now={now} />
      </div>
    )}>
      <ReachabilityTimeline values={slotValues(times, metrics?.reachable, bucket)} target={target} span={span} />
      <TrafficChart times={times} bucket={bucket} download={metrics?.download_bps} upload={metrics?.upload_bps}
        span={span} now={now} />
      <div className="dash-internet-foot">
        <DetailsPopover triggerLabel="How is this measured?" title="How the internet figures are measured">
          <dl className="dash-measure">
            <div><dt>Probe</dt><dd>ICMP ping to {target}, sent from the gateway</dd></div>
            <div><dt>Gateway</dt><dd>{wan?.gateway?.name ?? 'Unavailable'}</dd></div>
            <div><dt>Route interface</dt><dd>{wan?.gateway?.route_interface ?? 'Unavailable'}</dd></div>
            <div><dt>Interval</dt><dd>Five-minute averages{span}</dd></div>
          </dl>
          <p>
            Traffic is counted on the active default-route interface and shown in bits per second. The ping measures
            whether the target answers from the gateway, not gateway or ISP uptime. An interval with no measurement
            is left empty; it is never drawn as zero.
          </p>
          {monitorOnly.length > 0 && (
            <div role="group" aria-label="Monitor-only router route observations">
              <p>Monitor-only routers contribute evidence only. They never become the site gateway measured here.</p>
              <ul>
                {monitorOnly.map((gateway) => (
                  <li key={gateway.device_id}>
                    {gateway.name}: {gateway.state === 'up' ? 'route observed' : gateway.state === 'missing' ? 'no route observed' : 'route unknown'}
                  </li>
                ))}
              </ul>
            </div>
          )}
        </DetailsPopover>
        {wan?.metrics && times.length > 0 && (
          <details className="dash-disclosure">
            <summary>Show the figures as a table</summary>
            <InternetTable wan={wan} times={times} />
          </details>
        )}
      </div>
    </Section>
  )
}

// ---- access points ----

/** The figure columns: the table's headers, and each cell's `data-label`, printed beside the figure where a row is laid out as a block. */
const AP_COLUMNS = { clients: 'Avg clients', airtime: 'Airtime, %', quality: 'Wi-Fi quality, /100', trend: 'Client trend' }

/**
 * The reading out of 100, or the dash, and how many clients it rests on. Where there are radios to show, the figure
 * is a disclosure that opens them, with their components, in a row directly beneath the access point.
 */
function QualityValue({ quality, name, now, open, detailID, onToggle }: {
  quality: WiFiQuality | undefined
  name: string
  now: number
  open: boolean
  detailID: string
  onToggle: () => void
}) {
  if (!quality) return <Unknown why="this controller does not report Wi-Fi quality" />
  const score = quality.score == null ? null : qualityScore(quality.score)
  const covered = quality.as_of == null ? null : coverageText(quality.clients_covered, quality.clients_associated)
  const observed = quality.freshness === 'last_observed' && quality.as_of != null && (
    <span className="dash-observed"><Age ms={quality.as_of} now={now} prefix="last observed " /></span>
  )
  if (quality.radios.length === 0) {
    return score == null ? <Unknown why={quality.reason || 'no reading'} /> : <><Quantity text={score} />{covered && <small>{covered}</small>}{observed}</>
  }
  return (
    <>
      <button type="button" className="dash-quality-toggle" aria-expanded={open} aria-controls={open ? detailID : undefined}
        aria-label={`Wi-Fi quality on ${name}: ${score == null ? 'not computed' : `${score} out of 100`}${covered ? `, ${covered}` : ''}. Radios and components`}
        onClick={onToggle}>
        <span className={score == null ? 'dash-quality-dash' : undefined}>{score ?? '—'}</span>
      </button>
      {covered && <small>{covered}</small>}
      {observed}
    </>
  )
}

/** Client counts are 5-minute averages, so they can be fractional; the text alternative says so. */
function ClientTrend({ metric, name }: { metric: DashboardMetric; name: string }) {
  const values = slotValues(slotTimes(null, [metric]), metric)
  return (
    <Trend className="dash-trend" values={values} empty={<Unknown why={`no client samples for ${name} in this window`} />}
      label={({ min, max, count }) => `Average clients on ${name}, in five-minute averages: between ${average(min)} and ${average(max)} over ${plural(count, 'sample')}`} />
  )
}

function AccessPoints({ points, bucketMs, now, onNavigate, onOpenDevice }: {
  /** Absent on a controller that does not send the section. */
  points: DashboardAccessPoint[] | null | undefined
  /** The bucket length of the rollups the figures come from (the WAN window's). */
  bucketMs: number | undefined
  now: number
  onNavigate: (target: DashboardTarget) => void
  onOpenDevice: (deviceID: number) => void
}) {
  const [openQuality, setOpenQuality] = useState<number | null>(null)
  const detailBase = useId()
  // The newest evidence over every access point: the section is as current as its freshest figure.
  const newest = (points ?? []).flatMap((point) => [point.clients?.as_of, point.airtime_pct?.as_of])
    .filter((value): value is number => typeof value === 'number' && Number.isFinite(value))
  const asOf = newest.length > 0 ? Math.max(...newest) : null
  return (
    <Section title="Access points" className="dash-aps"
      aside={asOf != null && <AgeNote asOf={asOf} bucketMs={bucketMs} now={now} prefix="updated " />}>
      {points == null ? (
        <p className="dash-empty">Access point figures are unavailable: this controller did not report them.</p>
      ) : points.length === 0 ? (
        <p className="dash-empty">No access points are adopted.</p>
      ) : (
        <>
          <table className="dash-table dash-ap-table">
            <thead>
              <tr>
                <th scope="col">Name</th>
                <th scope="col" className="num">{AP_COLUMNS.clients}</th>
                <th scope="col" className="num">{AP_COLUMNS.airtime}</th>
                <th scope="col" className="num">{AP_COLUMNS.quality}</th>
                <th scope="col">{AP_COLUMNS.trend}</th>
              </tr>
            </thead>
            <tbody>
              {points.slice(0, MAX_ROWS).map((point) => {
                const open = openQuality === point.device_id && point.wifi_quality != null
                const detailID = `${detailBase}-quality-${point.device_id}`
                return (
                  <Fragment key={point.device_id}>
                    <tr onClick={(event) => {
                      // The name button opens it itself; other controls in the row do their own thing; a drag that
                      // selected text is not a click on the row.
                      if ((event.target as Element).closest('button, a, summary, input, select')) return
                      if (window.getSelection()?.toString()) return
                      onOpenDevice(point.device_id)
                    }}>
                      <th scope="row">
                        <button type="button" className="dash-row-open" onClick={() => onOpenDevice(point.device_id)}>
                          {point.name}<span className="dash-sr">, opens the device</span>
                        </button>
                        {point.status !== 'online' && <Status value={point.status} />}
                      </th>
                      <td className="num" data-label={AP_COLUMNS.clients}>
                        <MetricValue metric={point.clients} format={average} now={now} missing="no current client count" />
                      </td>
                      <td className="num" data-label={AP_COLUMNS.airtime}>
                        <MetricValue metric={point.airtime_pct} format={airtime} now={now} missing="no current airtime measurement" />
                      </td>
                      <td className="num" data-label={AP_COLUMNS.quality}>
                        <QualityValue quality={point.wifi_quality} name={point.name} now={now} open={open} detailID={detailID}
                          onToggle={() => setOpenQuality(open ? null : point.device_id)} />
                      </td>
                      <td data-label={AP_COLUMNS.trend}><ClientTrend metric={point.clients} name={point.name} /></td>
                    </tr>
                    {open && point.wifi_quality && (
                      <tr className="dash-quality-detail" id={detailID}>
                        <td colSpan={5}>
                          <section className="dash-quality-body" aria-label={`Wi-Fi quality on ${point.name}`}>
                            <WiFiQualitySummary quality={point.wifi_quality} now={now} />
                            <WiFiQualityRadios quality={point.wifi_quality} />
                          </section>
                        </td>
                      </tr>
                    )}
                  </Fragment>
                )
              })}
            </tbody>
          </table>
          {points.length > MAX_ROWS && (
            <p className="dash-after">
              <ScreenLink to="devices" onNavigate={onNavigate}>All {decimal(points.length)} access points</ScreenLink>
            </p>
          )}
          <div className="dash-internet-foot">
            <DetailsPopover triggerLabel="How are these counted?" title="How the access point figures are counted">
              <dl className="dash-measure">
                <div><dt>{AP_COLUMNS.clients}</dt><dd>{points[0].clients?.meaning || 'Unavailable'}</dd></div>
                <div><dt>{AP_COLUMNS.airtime}</dt><dd>{points[0].airtime_pct?.meaning || 'Unavailable'}</dd></div>
                <div className="dash-measure-wide"><dt>{AP_COLUMNS.quality}</dt><dd><WiFiQualityMethod /></dd></div>
              </dl>
              <p>
                Client counts and airtime are five-minute averages. A period without a complete count is left empty in
                the trend; it is never drawn as zero, and the figure shows the last complete one with its age.
              </p>
            </DetailsPopover>
          </div>
        </>
      )}
    </Section>
  )
}

// ---- recent activity ----

function RecentActivity({ events, devices, onNavigate }: {
  events: EventRow[] | null | undefined
  devices: Device[]
  onNavigate: (target: DashboardTarget) => void
}) {
  return (
    <Section title="Recent activity" className="dash-activity"
      aside={<ScreenLink to="logs" onNavigate={onNavigate} focusKey="activity:all-events">All events</ScreenLink>}>
      {events == null ? (
        <p className="dash-empty">The event feed is unavailable. Logs holds the complete record.</p>
      ) : events.length === 0 ? (
        <p className="dash-empty">No events recorded yet.</p>
      ) : (
        <ul className="dash-rows">
          {events.slice(0, MAX_ROWS).map((event) => {
            const owner = devices.find((device) => device.id === event.DeviceID)
            const condition = ipv6RACondition(event)
            const flagged = event.Severity === 'warning' || event.Severity === 'error'
            return (
              <li className="dash-row dash-event" key={event.ID}>
                <Age seconds={event.TS} className="dash-event-time" />
                <span className="dash-row-text">
                  {owner && <span className="dash-event-device">{deviceName(owner)} </span>}
                  {flagged && <><StateWord tone={event.Severity === 'error' ? 'critical' : 'warning'}>{event.Severity}</StateWord>{' '}</>}
                  {eventText(event)}
                  {condition && ` · ${plural(condition.occurrences, 'occurrence')}`}
                </span>
              </li>
            )
          })}
        </ul>
      )}
    </Section>
  )
}

// ---- speed test ----

function validTestValue(value: number | null | undefined): value is number {
  return typeof value === 'number' && Number.isFinite(value) && value >= 0
}

function formatTestRate(value: number | null | undefined) {
  return validTestValue(value) ? rate(value * 1_000_000) : '—'
}

function formatMilliseconds(value: number | null | undefined) {
  return validTestValue(value) ? latency(value) : '—'
}

export function speedTestScale(jobs: SpeedTestJob[]) {
  const values = jobs.flatMap((job) => [job.download_mbps, job.upload_mbps])
    .filter(validTestValue)
  return values.length === 0 ? 1 : axisCeiling(Math.max(...values))
}

function speedTestProvenance(value: string | null | undefined) {
  return value === 'controller-host'
    ? 'Controller host/container (controller-host)'
    : value || 'Controller host/container'
}

function mergeSpeedTest(current: SpeedTestCollection | null, job: SpeedTestJob) {
  if (!current) return null
  const jobs = [job, ...current.jobs.filter((item) => item.id !== job.id)]
  return { ...current, jobs, active: job.state === 'completed' || job.state === 'failed' ? null : job }
}

function SpeedTestRateBar({
  job,
  label,
  series,
  value,
  scale,
}: {
  job: SpeedTestJob
  label: 'Download' | 'Upload'
  series: 'download' | 'upload'
  value: number | null | undefined
  scale: number
}) {
  const available = validTestValue(value)
  const tooltipID = `speedtest-${job.id}-${series}`
  const time = dateTimeMs(jobTime(job), { seconds: true })
  return (
    <div className="speedtest-bar-row">
      <span className="speedtest-bar-label">{label}</span>
      <span className="speedtest-bar-wrap">
        {available ? (
          <span
            className="speedtest-bar-track"
            role="meter"
            tabIndex={0}
            aria-label={`${label} throughput`}
            aria-valuemin={0}
            aria-valuemax={scale}
            aria-valuenow={value}
            aria-valuetext={rate(value * 1_000_000)}
            aria-describedby={tooltipID}
          >
            <span
              className="speedtest-bar-fill"
              data-series={series}
              style={{ width: `${(value / scale) * 100}%` }}
            />
          </span>
        ) : (
          <span className="speedtest-bar-track" data-unavailable="true" aria-label={`${label} throughput unavailable`} />
        )}
        {available && (
          <span className="speedtest-bar-tooltip" id={tooltipID} role="tooltip">
            {label} <Quantity text={rate(value * 1_000_000)} /> · {time} · {sourceLabel(sourceOf(job))} · {vantageOf(job.provenance)}
          </span>
        )}
      </span>
      <span className="speedtest-bar-value num"><Quantity text={formatTestRate(value)} /></span>
    </div>
  )
}

function SpeedTestResponsiveness({ job }: { job: SpeedTestJob }) {
  const idleAvailable = validTestValue(job.idle_latency_ms) || validTestValue(job.idle_jitter_ms)
  const loadedAvailable = validTestValue(job.loaded_latency_ms) || validTestValue(job.loaded_jitter_ms)
  return (
    <div className="speedtest-responsiveness">
      <span>
        Idle {idleAvailable
          ? <><Quantity text={formatMilliseconds(job.idle_latency_ms)} /> latency · <Quantity text={formatMilliseconds(job.idle_jitter_ms)} /> jitter</>
          : 'unavailable'}
      </span>
      <span>
        Loaded {loadedAvailable
          ? <><Quantity text={formatMilliseconds(job.loaded_latency_ms)} /> latency · <Quantity text={formatMilliseconds(job.loaded_jitter_ms)} /> jitter</>
          : 'unavailable'}
      </span>
    </div>
  )
}

/**
 * The three newest past attempts, as bars on one shared zero-based scale or as
 * a table of exact results. The controller keeps 500 (D21); the full history,
 * read against the plan, is in Statistics. The bars show one provider and
 * server at a time (the newest completed test's unless the reader picks
 * another), and the scale is of those bars only, so a result against another
 * server never sits on the same scale; the table lists every attempt.
 */
export function SpeedTestHistory({ jobs }: { jobs: SpeedTestJob[] }) {
  const [view, setView] = useState<'chart' | 'table'>('chart')
  const [chosenSource, setChosenSource] = useState<string | null>(null)
  const completed = jobs.filter((job) => job.state === 'completed' && (
    validTestValue(job.download_mbps) || validTestValue(job.upload_mbps)
  ))
  const sources = sourcesOf(completed)
  const source = sources.find((item) => item.key === chosenSource) ?? sources[0]
  const charted = source ? completed.filter((job) => sourceOf(job).key === source.key) : []
  const uncharted = jobs.filter((job) => !completed.includes(job))
  const scale = speedTestScale(charted)
  const mixed = sources.length > 1

  return (
    <div className="speedtest-history">
      <div className="speedtest-history-toolbar">
        <div>
          <div className="speedtest-history-heading">Recent performance</div>
          <div className="dash-note">The three newest attempts</div>
          {mixed && view === 'chart' && (
            <div className="dash-note">
              These ran against {sources.length} providers or servers. The chart shows one at a time and never puts
              them on one scale; Table lists every attempt.
            </div>
          )}
        </div>
        <div className="speedtest-view-toggle" role="group" aria-label="Speed test history view">
          <Button aria-pressed={view === 'chart'} kind={view === 'chart' ? 'primary' : 'default'} onClick={() => setView('chart')}>
            Chart
          </Button>
          <Button aria-pressed={view === 'table'} kind={view === 'table' ? 'primary' : 'default'} onClick={() => setView('table')}>
            Table
          </Button>
        </div>
      </div>

      {view === 'chart' && mixed && source && (
        <SpeedSourcePicker sources={sources} completed={completed} value={source.key} onChange={setChosenSource} />
      )}
      {view === 'chart' ? (
        charted.length === 0 ? (
          <div className="dash-empty" role="img" aria-label="No completed speed tests have chartable throughput results">
            No completed throughput results to chart.
          </div>
        ) : (
          <figure
            className="speedtest-chart"
            aria-label={`Throughput history for ${charted.length} completed test${charted.length === 1 ? '' : 's'}${source ? ` against ${sourceLabel(source)}` : ''}, shared scale zero to ${rate(scale * 1_000_000)}`}
          >
            <div className="speedtest-chart-legend" aria-label="Throughput series legend">
              <span><i data-series="download" aria-hidden />Download</span>
              <span><i data-series="upload" aria-hidden />Upload</span>
            </div>
            <div className="speedtest-chart-scale" aria-hidden>
              <span>0</span>
              <span><Quantity text={rate(scale * 1_000_000)} /></span>
            </div>
            <div className="speedtest-chart-runs">
              {charted.map((job) => (
                <section className="speedtest-chart-run" key={job.id} aria-label={`Completed test from ${dateTimeMs(jobTime(job), { seconds: true })}`}>
                  {/* The exact time is printed, not left to the bar tooltip, which needs hover or focus on a 12 px track. */}
                  <header>
                    <strong><time dateTime={new Date(jobTime(job)).toISOString()}>{dateTimeMs(jobTime(job), { seconds: true })}</time></strong>
                    <span>{sourceLabel(sourceOf(job))} · {job.method}</span>
                  </header>
                  <div className="dash-note">{vantageOf(job.provenance)}</div>
                  <SpeedTestRateBar job={job} label="Download" series="download" value={job.download_mbps} scale={scale} />
                  <SpeedTestRateBar job={job} label="Upload" series="upload" value={job.upload_mbps} scale={scale} />
                  <SpeedTestResponsiveness job={job} />
                </section>
              ))}
            </div>
          </figure>
        )
      ) : (
        // Below 720 px each test is a stacked block (time and source, then the
        // labelled values), so a value never scrolls away from its test. The
        // explicit roles keep table semantics where display is changed.
        <div className="dash-table-scroll speedtest-table-scroll" role="region" aria-label="Speed test result table" tabIndex={0}>
          <table className="dash-table speedtest-table" role="table">
            <thead role="rowgroup">
              <tr role="row">
                <th scope="col" role="columnheader">Test</th>
                <th scope="col" role="columnheader">Status</th>
                <th scope="col" role="columnheader" className="num">Download</th>
                <th scope="col" role="columnheader" className="num">Upload</th>
                <th scope="col" role="columnheader" className="num">Idle latency</th>
                <th scope="col" role="columnheader" className="num">Idle jitter</th>
                <th scope="col" role="columnheader" className="num">Loaded latency</th>
                <th scope="col" role="columnheader" className="num">Loaded jitter</th>
              </tr>
            </thead>
            <tbody role="rowgroup">
              {jobs.map((job) => (
                <tr key={job.id} role="row">
                  <th scope="row" role="rowheader" className="speedtest-table-test">
                    <time dateTime={new Date(jobTime(job)).toISOString()}>
                      {dateTimeMs(jobTime(job), { seconds: true })}
                    </time>
                    <small>{vantageOf(job.provenance)}</small>
                    <small>{sourceLabel(sourceOf(job))} · {job.method}</small>
                  </th>
                  <td role="cell" className="speedtest-table-state">{job.state}{job.error ? <small>{job.error}</small> : null}</td>
                  <td role="cell" className="num" data-label="Download"><Quantity text={formatTestRate(job.download_mbps)} /></td>
                  <td role="cell" className="num" data-label="Upload"><Quantity text={formatTestRate(job.upload_mbps)} /></td>
                  <td role="cell" className="num" data-label="Idle latency"><Quantity text={formatMilliseconds(job.idle_latency_ms)} /></td>
                  <td role="cell" className="num" data-label="Idle jitter"><Quantity text={formatMilliseconds(job.idle_jitter_ms)} /></td>
                  <td role="cell" className="num" data-label="Loaded latency"><Quantity text={formatMilliseconds(job.loaded_latency_ms)} /></td>
                  <td role="cell" className="num" data-label="Loaded jitter"><Quantity text={formatMilliseconds(job.loaded_jitter_ms)} /></td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}

      {view === 'chart' && uncharted.map((job) => (
        <div className="speedtest-uncharted" key={job.id}>
          <Status value={job.state} />
          <span>
            {job.error || 'Throughput result unavailable'} · <Age ms={jobTime(job)} /> · {vantageOf(job.provenance)}, against {sourceLabel(sourceOf(job))}
          </span>
        </div>
      ))}
    </div>
  )
}

function SpeedTestImpact({
  plan,
  disclosure,
}: {
  plan: SpeedTestCollection['test'] | undefined
  disclosure: SpeedTestCollection['disclosure'] | undefined
}) {
  const [open, setOpen] = useState(false)
  const regionRef = useRef<HTMLDivElement>(null)
  const triggerRef = useRef<HTMLButtonElement>(null)
  const panelRef = useRef<HTMLDivElement>(null)
  const closeRef = useRef<HTMLButtonElement>(null)
  const openMode = useRef<'mouse' | 'persistent' | null>(null)
  const pointerType = useRef('')
  const previousPlanID = useRef(plan?.plan_id)
  const panelID = useId()
  const titleID = useId()
  const supportsPopover = typeof HTMLElement !== 'undefined' &&
    typeof HTMLElement.prototype.showPopover === 'function'

  const close = useCallback((restoreFocus = false) => {
    setOpen(false)
    openMode.current = null
    if (restoreFocus) window.requestAnimationFrame(() => triggerRef.current?.focus())
  }, [])

  useLayoutEffect(() => {
    try {
      if (open) panelRef.current?.showPopover?.()
      else panelRef.current?.hidePopover?.()
    } catch {
      // The panel is still rendered as a fixed-position fallback.
    }
    if (open && openMode.current === 'persistent' && pointerType.current === '') {
      window.requestAnimationFrame(() => closeRef.current?.focus())
    }
  }, [open])
  useAnchoredPanel(open, triggerRef, panelRef, (cover) => closeOutOfSight(panelRef, triggerRef, close, cover))
  const hover = useHoverDismiss(open, () => openMode.current !== 'persistent', close)

  useEffect(() => {
    if (!open) return
    const onPointerDown = (event: PointerEvent) => {
      if (!regionRef.current?.contains(event.target as Node)) close()
    }
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key !== 'Escape') return
      event.preventDefault()
      close(true)
    }
    document.addEventListener('pointerdown', onPointerDown, true)
    document.addEventListener('keydown', onKeyDown)
    return () => {
      document.removeEventListener('pointerdown', onPointerDown, true)
      document.removeEventListener('keydown', onKeyDown)
    }
  }, [close, open])

  useEffect(() => {
    if (previousPlanID.current === plan?.plan_id) return
    previousPlanID.current = plan?.plan_id
    if (open) close()
  }, [close, open, plan?.plan_id])

  const data = plan?.estimated_bytes && plan.estimated_bytes > 0
    ? <>About <Quantity text={volume(plan.estimated_bytes)} /> plus protocol overhead</>
    : 'Data estimate unavailable'
  const duration = plan?.max_duration_seconds && plan.max_duration_seconds > 0
    ? `Up to ${plan.max_duration_seconds} seconds`
    : 'Duration unavailable'

  return (
    <div
      ref={regionRef}
      className="speedtest-impact"
      onPointerEnter={hover.onPointerEnter}
      onPointerLeave={hover.onPointerLeave}
    >
      <button
        ref={triggerRef}
        type="button"
        className="speedtest-impact-trigger"
        aria-haspopup="dialog"
        aria-expanded={open}
        aria-controls={panelID}
        onPointerDown={(event) => { pointerType.current = event.pointerType }}
        onClick={(event) => {
          if (open) {
            close()
            return
          }
          const persistent = event.detail === 0 || pointerType.current !== 'mouse'
          openMode.current = persistent ? 'persistent' : 'mouse'
          if (event.detail === 0) pointerType.current = ''
          setOpen(true)
        }}
      >
        Impact &amp; consent
      </button>
      <div
        ref={panelRef}
        id={panelID}
        className="speedtest-impact-popover"
        role="dialog"
        aria-modal="false"
        aria-labelledby={titleID}
        popover={supportsPopover ? 'manual' : undefined}
        hidden={!supportsPopover && !open}
        onFocusCapture={() => { openMode.current = 'persistent' }}
      >
        <div className="speedtest-impact-heading">
          <strong id={titleID}>Speed test impact &amp; consent</strong>
          <button
            ref={closeRef}
            type="button"
            className="speedtest-impact-close"
            aria-label="Close speed test impact and consent"
            onClick={() => close(true)}
          >
            ×
          </button>
        </div>
        <dl className="speedtest-plan">
          <div><dt>Vantage point</dt><dd>{disclosure?.vantage_point ? speedTestProvenance(disclosure.vantage_point) : 'Unavailable'}</dd></div>
          <div><dt>Provider</dt><dd>{plan?.provider || 'Unavailable'}</dd></div>
          <div><dt>Server</dt><dd>{plan?.endpoint || 'Unavailable'}</dd></div>
          <div><dt>Method</dt><dd>{plan?.method || 'Unavailable'}</dd></div>
          <div><dt>Data</dt><dd>{data}</dd></div>
          <div><dt>Duration</dt><dd>{duration}</dd></div>
          <div><dt>Download endpoint</dt><dd>{plan?.download_endpoint || 'Unavailable'}</dd></div>
          <div><dt>Upload endpoint</dt><dd>{plan?.upload_endpoint || 'Unavailable'}</dd></div>
          <div><dt>Router management calls</dt><dd><code>{typeof disclosure?.router_management_calls === 'boolean' ? String(disclosure.router_management_calls) : 'Unavailable'}</code></dd></div>
          <div><dt>Router changes</dt><dd><code>{typeof disclosure?.router_changes === 'boolean' ? String(disclosure.router_changes) : 'Unavailable'}</code></dd></div>
        </dl>
        <p>{disclosure?.saturation_warning || 'Connection-impact disclosure unavailable.'}</p>
        <p>{disclosure?.privacy || 'Privacy disclosure unavailable.'}</p>
        <p className="dash-note">
          Selecting Run speed test acknowledges this data use and possible temporary saturation.
        </p>
      </div>
    </div>
  )
}

/**
 * The newest attempt in one line: when, what it measured against the plan it
 * ran under, and from where. The vantage point sits in the same sentence as
 * every comparison: where the controller does not share the network's
 * internet connection, it is the only warning a reader gets. When the plan
 * has changed since, or was set only after the test, it says so: the test is
 * never compared with the new plan, here or by the below-plan alert. When the
 * newest attempt did not complete, the latest completed one follows it, since
 * that is the result the below-plan alert reads.
 */
function LastSpeedTest({ job, completed, planNow, alert }: {
  job: SpeedTestJob
  /** The latest completed attempt among those fetched, when the newest did not complete; the below-plan alert reads it. */
  completed: SpeedTestJob | undefined
  planNow: SpeedTestCollection['contracted_plan'] | undefined
  alert: SpeedTestCollection['below_plan_evidence'] | undefined
}) {
  if (job.state !== 'completed') {
    return (
      <>
        <p className="dash-speed-result">
          Last test {dateTimeMs(jobTime(job))} did not complete{job.error ? `: ${job.error}` : ''}. {vantageOf(job.provenance)}, against {sourceLabel(sourceOf(job))}.
        </p>
        {completed
          ? <CompletedSpeedTest job={completed} planNow={planNow} alert={alert} lead="Latest completed test" skipped={job} />
          : <p className="dash-note">No completed test appears in these recent attempts. The below-plan alert uses only completed tests; Speed test history lists every retained attempt.</p>}
      </>
    )
  }
  return <CompletedSpeedTest job={job} planNow={planNow} alert={alert} lead="Last test" />
}

function CompletedSpeedTest({ job, planNow, alert, lead, skipped }: {
  job: SpeedTestJob
  planNow: SpeedTestCollection['contracted_plan'] | undefined
  alert: SpeedTestCollection['below_plan_evidence'] | undefined
  lead: string
  /** A newer attempt that did not complete, which the alert skipped. */
  skipped?: SpeedTestJob
}) {
  const comparable = comparesWithPlan(job)
  const comparisons = (['download', 'upload'] as const).map((direction) => {
    const value = measuredFor(job, direction)
    return comparable && validTestValue(value) ? planComparison(value, contractedFor(job, direction)) : null
  })
  const figure = (direction: 'download' | 'upload', comparison: string | null) => {
    const value = measuredFor(job, direction)
    if (!validTestValue(value)) return <Unknown why={`the test recorded no ${direction} result`} />
    return <><Quantity text={formatTestRate(value)} />{comparison && ` (${comparison})`}</>
  }
  const at = dateTimeMs(jobTime(job))
  // One sentence on what the below-plan alert does with this test. The plan
  // cases explain the shares printed above, from the plan each test recorded;
  // whether the test counts (fresh, a usable finish, a rate the plan sets) is
  // the controller's own decision by its clock, never re-derived here.
  const ranUnder = job.contracted_plan_revision
  const ranWithPlan = planRate(job.contracted_download_mbps) || planRate(job.contracted_upload_mbps)
  const setNow = planNow != null && (planRate(planNow.download_mbps) || planRate(planNow.upload_mbps))
  const evidence = !comparable
    ? (job.provider === 'LibreSpeed'
      ? 'This test ran against the Owner’s own LibreSpeed server, which may be on this network, so it is not compared with the internet plan and the below-plan alert does not use it.'
      : `${notComparedReason(job)}, and the below-plan alert does not use it.`)
    : ranUnder == null ? null
    : !setNow ? (ranWithPlan
      ? 'The plan has been cleared since this test; its shares are of the plan it ran under. Set a plan and run a new test to check the below-plan alert.'
      : 'No internet plan is set. Set one in Settings → Site, then run a test to check the below-plan alert.')
    : ranUnder === 0 ? 'No plan was set when this test ran. Run a test under the current plan to check the below-plan alert.'
    : ranUnder !== planNow.updated_at ? `These shares use the plan in force at ${at}, not the current one. Run a test under the current plan to check the below-plan alert.`
    : alert?.job_id === job.id
      ? (alert.usable
        ? (skipped ? `The ${at} result qualifies for below-plan alerts. The ${dateTimeMs(jobTime(skipped))} attempt did not finish.` : null)
        : alert.reason ? `${alert.reason}.` : null)
    : null
  return (
    <>
      <p className="dash-speed-result">
        {lead} {at}: {figure('download', comparisons[0])} down, {figure('upload', comparisons[1])} up.{' '}
        {vantageOf(job.provenance)}, against {sourceLabel(sourceOf(job))}.
      </p>
      {evidence && <p className="dash-note">{evidence}</p>}
      {comparisons.some(Boolean) && <p className="dash-note dash-speed-caveat">{SPEED_CAVEAT}</p>}
    </>
  )
}

function SpeedTest({ onNavigate, role }: { onNavigate: (target: DashboardTarget) => void; role: AccountRole | undefined }) {
  const owner = role === 'owner'
  // Starting and cancelling need an Operator or above; a Viewer reads the
  // disclosure and the history.
  const viewer = role === 'viewer'
  /** The Owner's provider form is open: Run waits for Save or Cancel. */
  const [editingProvider, setEditingProvider] = useState(false)
  /**
   * The provider was just saved or found changed: the disclosure on screen
   * names the old one, so Run waits until a fresh read replaces it.
   */
  const [staleDisclosure, setStaleDisclosure] = useState(false)
  const [collection, setCollection] = useState<SpeedTestCollection | null>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const refreshGeneration = useRef(0)
  const refreshInFlight = useRef<Promise<SpeedTestCollection | null> | null>(null)
  const startInFlight = useRef(false)
  const planID = collection?.test?.plan_id ?? ''
  const consequenceID = useId()
  const loading = collection == null && !error
  const slow = useStillLoading(loading)

  const refresh = useCallback(async () => {
    if (refreshInFlight.current) return refreshInFlight.current
    const generation = ++refreshGeneration.current
    const request = api.speedTests(3).then((next) => {
      if (generation === refreshGeneration.current) {
        setCollection(next)
        setError('')
        setStaleDisclosure(false)
      }
      return next
    }).catch((cause) => {
      if (generation === refreshGeneration.current) {
        setError(errorText(cause))
        // A failed read leaves the figures, but never an evidence decision
        // that may since have changed (a plan edit, a result turning stale).
        setCollection((held) => held && { ...held, below_plan_evidence: { usable: false, job_id: null, reason: '' } })
      }
      return null
    }).finally(() => {
      if (refreshInFlight.current === request) refreshInFlight.current = null
    })
    refreshInFlight.current = request
    return request
  }, [])

  useEffect(() => {
    void refresh()
    return () => {
      refreshGeneration.current++
      refreshInFlight.current = null
    }
  }, [refresh])

  // Idle, the card is read again with the rest of the dashboard, so a plan
  // changed or a test run elsewhere never leaves it describing old evidence.
  useEffect(() => {
    const timer = window.setInterval(refresh, collection?.active ? 1_000 : REFRESH_MS)
    return () => window.clearInterval(timer)
  }, [collection?.active?.id, refresh])

  const start = async () => {
    if (startInFlight.current || busy || viewer || editingProvider || staleDisclosure || !planReady || !planID || collection?.active) return
    startInFlight.current = true
    refreshGeneration.current++
    refreshInFlight.current = null
    setBusy(true)
    setError('')
    try {
      const job = await api.startSpeedTest(planID, true)
      refreshGeneration.current++
      refreshInFlight.current = null
      setCollection((current) => mergeSpeedTest(current, job))
      void refresh()
    } catch (cause) {
      setError(errorText(cause))
      // Refused as a changed plan (another session changed the provider) or
      // because a test is active: the disclosure on screen is no longer what a
      // Run would be checked against, so Run waits for a fresh read.
      if (cause instanceof ApiError && cause.status === 409) setStaleDisclosure(true)
      void refresh()
    } finally {
      startInFlight.current = false
      setBusy(false)
    }
  }

  const cancel = async () => {
    const active = collection?.active
    if (!active || active.state === 'cancelling') return
    refreshGeneration.current++
    refreshInFlight.current = null
    setBusy(true)
    setError('')
    try {
      const job = await api.cancelSpeedTest(active.id)
      refreshGeneration.current++
      refreshInFlight.current = null
      setCollection((current) => mergeSpeedTest(current, job))
      void refresh()
    } catch (cause) {
      setError(errorText(cause))
      void refresh()
    } finally {
      setBusy(false)
    }
  }

  const active = collection?.active
  const activeProgress = active ? Math.max(0, Math.min(100, active.progress_percent)) : 0
  const plan = collection?.test
  const disclosure = collection?.disclosure
  const planReady = Boolean(
    plan?.plan_id && plan.provider && plan.method && plan.provenance === 'controller-host' &&
    plan.endpoint && plan.download_endpoint && plan.upload_endpoint &&
    plan.estimated_bytes > 0 && plan.max_duration_seconds > 0 &&
    disclosure?.vantage_point === 'controller-host' &&
    disclosure.router_management_calls === false && disclosure.router_changes === false &&
    disclosure.privacy?.trim() && disclosure.saturation_warning?.trim(),
  )
  const maxDuration = plan?.max_duration_seconds
  const estimatedBytes = plan?.estimated_bytes
  const history = (collection?.jobs ?? []).filter((job) => !active || job.id !== active.id).slice(0, 3)
  const libreSpeed = plan?.provider === 'LibreSpeed'
  const providerRoute = plan?.provider && plan.endpoint
    ? `${plan.provider} via ${plan.endpoint}`
    : 'provider or endpoint unavailable'
  const vantage = disclosure?.vantage_point === 'controller-host'
    ? 'controller host'
    : 'vantage point unavailable'
  const data = estimatedBytes && estimatedBytes > 0
    ? <>~<Quantity text={volume(estimatedBytes)} /> + overhead</>
    : 'data estimate unavailable'
  const duration = maxDuration && maxDuration > 0
    ? `up to ${maxDuration} seconds`
    : 'duration unavailable'
  // The owner's LibreSpeed server may be on this network: it sees the address
  // the controller uses to reach it, and the run loads only the path to it.
  const saturation = !disclosure?.saturation_warning?.trim()
    ? 'saturation disclosure unavailable'
    : libreSpeed ? 'may temporarily saturate the path to that server' : 'may temporarily saturate WAN'
  const privacy = !disclosure?.privacy?.trim()
    ? 'privacy disclosure unavailable'
    : libreSpeed ? 'the server sees the controller’s address on that path' : `public IP visible to ${plan?.provider || 'the provider'}`
  const routerImpact = disclosure?.router_management_calls === false && disclosure.router_changes === false
    ? 'no router calls or changes'
    : 'router safety unavailable'
  const providerUnusable = Boolean(collection?.provider?.error)
  const runnable = planReady && !staleDisclosure
  const runBlocked = viewer
    ? 'Viewers can read this disclosure and the history; running a test needs an Operator, an Admin or the Owner.'
    : editingProvider ? 'Save or cancel the provider change first; Run then uses the provider shown here.'
    : staleDisclosure ? 'Run waits until the new provider’s disclosure has been read.' : ''
  const runBlockedID = `${consequenceID}-blocked`
  const metrics: Array<[string, string]> = active ? [
    ['Download', formatTestRate(active.download_mbps)],
    ['Upload', formatTestRate(active.upload_mbps)],
    ['Idle latency', formatMilliseconds(active.idle_latency_ms)],
    ['Idle jitter', formatMilliseconds(active.idle_jitter_ms)],
    ['Loaded latency', formatMilliseconds(active.loaded_latency_ms)],
    ['Loaded jitter', formatMilliseconds(active.loaded_jitter_ms)],
  ] : []

  return (
    <Section title="Speed test" className="dash-speed"
      aside={<ScreenLink to="statistics" hash={SPEED_HISTORY_ANCHOR} onNavigate={onNavigate} focusKey="speed:history">Speed test history</ScreenLink>}>
      {loading && (
        <p className="dash-loading" role="status">
          <span className="dash-skeleton" aria-hidden />
          <span className="dash-sr">Loading the last speed test…</span>
          {slow && 'Still loading…'}
        </p>
      )}
      {!loading && !active && (history.length > 0
        ? <LastSpeedTest job={history[0]} completed={history.find((job) => job.state === 'completed')} planNow={collection?.contracted_plan} alert={collection?.below_plan_evidence} />
        : collection && <p className="dash-speed-result">No speed test has been run yet.</p>)}

      {active ? (
        <div className="speedtest-active">
          <div className="speedtest-active-heading">
            <div>
              <strong>{active.state === 'cancelling' ? 'Cancelling test…' : 'Test in progress'}</strong>
              <div className="dash-note">
                {active.provider} · {active.method} · {speedTestProvenance(active.provenance)}
                {' '}· {active.phase || active.state}
                {active.endpoint ? ` · ${active.endpoint}` : ''}
              </div>
            </div>
            <Button disabled={busy || viewer || active.state === 'cancelling'} onClick={cancel}
              aria-describedby={viewer ? runBlockedID : undefined}>
              {active.state === 'cancelling' ? 'Cancelling…' : 'Cancel'}
            </Button>
          </div>
          {viewer && <p id={runBlockedID} className="dash-note">Viewers can follow a test; cancelling it needs an Operator, an Admin or the Owner.</p>}
          <div
            className="speedtest-progress"
            role="progressbar"
            aria-label="Controller speed test progress"
            aria-valuemin={0}
            aria-valuemax={100}
            aria-valuenow={activeProgress}
            aria-valuetext={`${active.phase || active.state}, ${percent(activeProgress)}`}
            data-determinate={activeProgress > 0}
          >
            <span style={activeProgress > 0 ? { width: `${activeProgress}%` } : undefined} />
          </div>
          {activeProgress === 0 && <div className="speedtest-progress-label">Working…</div>}
          <dl className="speedtest-live-metrics">
            {metrics.map(([label, value]) => (
              <div key={label}><dt>{label}</dt><dd className="num"><Quantity text={value} /></dd></div>
            ))}
          </dl>
          <div className="dash-note">
            <Quantity text={volume(active.bytes_downloaded + active.bytes_uploaded)} /> transferred
          </div>
        </div>
      ) : !loading && (
        <div className="speedtest-launch" role="group" aria-label="Controller speed test">
          <SpeedTestProvider setting={collection?.provider} owner={owner} locked={busy} onEditingChange={setEditingProvider} onSaved={(saved) => {
            refreshGeneration.current++
            refreshInFlight.current = null
            setStaleDisclosure(true)
            // The provider line shows the saved setting at once; the disclosure and Run wait for the read.
            if (saved) setCollection((held) => held && { ...held, provider: saved })
            void refresh()
          }} />
          {/* An unusable saved setting is explained once, by the provider's own alert. */}
          {!providerUnusable && (staleDisclosure
            ? <div id={consequenceID} className="speedtest-launch-consequence" role="status">
              {error ? 'The new provider’s disclosure could not be read; Retry below.' : 'Reading the new provider’s disclosure…'}
            </div>
            : <>
              <div id={consequenceID} className="speedtest-launch-consequence">
                {providerRoute} · {vantage} · {data} · {duration} · {routerImpact} · {saturation} · {privacy}
                {disclosure?.provider_note && <span className="speedtest-launch-note">{disclosure.provider_note}</span>}
              </div>
              {!planReady && (
                <div className="speedtest-plan-unavailable" role="status">
                  Exact provider, endpoints, method, provenance, limits, and safety disclosures are unavailable or incomplete; Run remains disabled.
                </div>
              )}
            </>)}
          <div className="speedtest-launch-actions">
            {/* No consent popover without a disclosure that can be run. */}
            {runnable && !providerUnusable && <SpeedTestImpact plan={plan} disclosure={disclosure} />}
            <Button
              kind="primary"
              disabled={busy || viewer || editingProvider || !runnable}
              aria-describedby={[providerUnusable ? '' : consequenceID, runBlocked ? runBlockedID : ''].filter(Boolean).join(' ') || undefined}
              onClick={start}
            >
              {busy ? 'Starting…' : 'Run speed test'}
            </Button>
          </div>
          {runBlocked && <p id={runBlockedID} className="dash-note speedtest-run-blocked">{runBlocked}</p>}
        </div>
      )}

      {error && (
        <div className="dash-error" role="alert">
          <span className="dash-dot" data-tone="critical" aria-hidden />
          <span>Speed test unavailable: {error}</span>
          <button type="button" className="dash-text-button" disabled={busy} onClick={() => void refresh()}>Retry</button>
        </div>
      )}

      {history.length > 0 && (
        <details className="dash-disclosure">
          <summary>Previous tests</summary>
          <SpeedTestHistory jobs={history} />
        </details>
      )}
    </Section>
  )
}

/**
 * The dashboard (design direction 4.4): one sentence that says how the network
 * is, chosen by the seven rules in lib/dashboardHeadline, then the evidence
 * for it. Never a health score, and never a zero where the answer is unknown.
 */
export function Dashboard({ data, devices, devicesLoaded, onNavigate, onOpenDevice, role }: {
  data: DashboardData
  devices: Device[]
  devicesLoaded: boolean
  onNavigate: (target: DashboardTarget) => void
  onOpenDevice: (deviceID: number) => void
  /** The reader's role: the Owner alone changes the speed-test provider, and a Viewer cannot run a test. */
  role?: AccountRole
}) {
  const [alerts, setAlerts] = useState<AlertResponse | null>(null)
  const [loadError, setLoadError] = useState('')
  const [now, setNow] = useState(() => Date.now())
  const generation = useRef(0)
  const request = useRef<AbortController | null>(null)
  const attentionID = useId()

  const refresh = useCallback(async () => {
    const revision = ++generation.current
    request.current?.abort()
    const controller = new AbortController()
    request.current = controller
    try {
      const result = await api.alerts(controller.signal)
      if (revision !== generation.current) return
      setAlerts(result)
      setLoadError('')
    } catch (cause) {
      if (revision === generation.current && !controller.signal.aborted) setLoadError(errorText(cause))
    }
  }, [])

  useEffect(() => {
    void refresh()
    const timer = window.setInterval(() => { setNow(Date.now()); void refresh() }, REFRESH_MS)
    return () => {
      window.clearInterval(timer)
      generation.current++
      request.current?.abort()
    }
  }, [refresh])

  const root = useRef<HTMLDivElement>(null)
  const twoColumns = useTwoColumns(root)
  const pendingSlow = useStillLoading(alerts == null && !loadError)
  const line = headline({ data, devices, devicesLoaded, alerts, alertsFailed: loadError !== '', now })
  const list = line.attention
  const listed = list.count > 0
  const attention = listed &&
    <NeedsAttention list={list} id={attentionID} onNavigate={onNavigate} onOpenDevice={onOpenDevice} />
  const activity = <RecentActivity events={data.recent_events} devices={devices} onNavigate={onNavigate} />

  return (
    <div className="dash" ref={root}>
      <HeadlineBlock line={line} pendingSlow={pendingSlow} attentionID={attentionID} onNavigate={onNavigate} />
      {loadError && (
        <div className="dash-error" role="alert">
          <span className="dash-dot" data-tone="critical" aria-hidden />
          <span>
            Alert rules could not refresh: {loadError}
            {alerts && '. The last successful rules remain listed but may be out of date.'}
          </span>
          <button type="button" className="dash-text-button" onClick={() => void refresh()}>Retry</button>
        </div>
      )}
      <FleetSummary data={data} devices={devices} devicesLoaded={devicesLoaded}
        onNavigate={onNavigate} onOpenDevice={onOpenDevice} />
      {/* Two columns: Internet, Access points, Recent activity | Needs attention, Speed test.
          One column: Needs attention, Internet, Access points, Speed test, Recent activity. */}
      <div className="dash-grid">
        <div className="dash-main">
          {!twoColumns && attention}
          <Internet data={data} now={now} />
          <AccessPoints points={data.access_points} bucketMs={data.wan?.bucket_ms} now={now}
            onNavigate={onNavigate} onOpenDevice={onOpenDevice} />
          {twoColumns && activity}
        </div>
        <div className="dash-side">
          {twoColumns && attention}
          <SpeedTest onNavigate={onNavigate} role={role} />
          {!twoColumns && activity}
        </div>
      </div>
    </div>
  )
}

// ---- before the first payload ----

/** A grey block where a figure will be. */
function Block({ size }: { size?: 'headline' | 'short' }) {
  return <span className="dash-block" data-size={size} aria-hidden />
}

/**
 * The dashboard's final structure while the first payload is on its way: a
 * headline block, the section headings with blocks under them, and the chart
 * axes with no line. Nothing shows for the first 150 ms, so a fast load does
 * not flash, and "Still loading…" joins after ten seconds. If that first
 * request fails, the failure and its reason stand where the headline will be,
 * with one way to try again. Later failures never come here: the earlier
 * payload stays on screen (App).
 */
export function DashboardSkeleton({ error, onRetry }: {
  /** The server's reason the first request failed; empty while it is still running. */
  error: string
  onRetry: () => Promise<void> | void
}) {
  const failed = error !== ''
  const revealed = useElapsed(!failed, REVEAL_MS)
  const slow = useStillLoading(!failed)
  const [retrying, setRetrying] = useState(false)
  const twoColumns = useTwoColumns()
  if (!failed && !revealed) return <div className="dash" aria-busy="true" />

  const retry = async () => {
    setRetrying(true)
    try {
      await onRetry()
    } finally {
      setRetrying(false)
    }
  }
  const mid = (CHART.top + CHART.base) / 2
  const activity = (
    <Section title="Recent activity" className="dash-activity">
      <Block />
      <Block />
      <Block size="short" />
    </Section>
  )

  return (
    <div className="dash" aria-busy={!failed || undefined}>
      <header className="dash-head">
        {failed ? (
          <div className="dash-error" role="alert">
            <span className="dash-dot" data-tone="critical" aria-hidden />
            <span>Dashboard unavailable: {error}</span>
            <button type="button" className="dash-text-button" disabled={retrying} onClick={() => void retry()}>Retry</button>
          </div>
        ) : (
          <>
            <Block size="headline" />
            <p className="dash-loading" role="status">
              <span className="dash-sr">Loading the dashboard…</span>
              {slow && 'Still loading…'}
            </p>
          </>
        )}
      </header>
      <div className="dash-grid" aria-hidden={failed || undefined}>
        <div className="dash-main">
          <Section title="Internet" className="dash-internet">
            <Block />
            <figure className="dash-chart" aria-hidden>
              <div className="dash-chart-frame">
                <div className="dash-chart-scale">
                  <span style={{ top: '100%' }} data-edge="base">0</span>
                </div>
                <div className="dash-chart-plot">
                  <svg viewBox={`0 0 ${CHART.width} ${CHART.height}`} preserveAspectRatio="none">
                    <line className="dash-chart-grid" x1="0" x2={CHART.width} y1={CHART.top} y2={CHART.top} />
                    <line className="dash-chart-grid" x1="0" x2={CHART.width} y1={mid} y2={mid} />
                    <line className="dash-chart-base" x1="0" x2={CHART.width} y1={CHART.base} y2={CHART.base} />
                  </svg>
                </div>
              </div>
            </figure>
          </Section>
          <Section title="Access points" className="dash-aps">
            <Block />
            <Block />
            <Block size="short" />
          </Section>
          {twoColumns && activity}
        </div>
        <div className="dash-side">
          <Section title="Speed test" className="dash-speed">
            <Block />
            <Block size="short" />
          </Section>
          {!twoColumns && activity}
        </div>
      </div>
    </div>
  )
}
