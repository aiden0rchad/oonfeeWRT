import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import type { KeyboardEvent as ReactKeyboardEvent, ReactNode } from 'react'
import { api } from '../lib/api'
import { live } from '../lib/live'
import type { RadiosResponse, RadioView } from '../lib/api'
import { Banner, Button, DetailsPopover, Unknown } from '../components/ui'
import { NARROW_QUERY, useMedia } from '../lib/media'
import { DataGrid } from '../components/DataGrid'
import type { Column, ListCell } from '../components/DataGrid'
import { StateLine } from './InsightsState'
import { age as ageText, bandName as formatBand, dateTimeMs, dbm, decimal, percent, plainNumber, withUnit } from '../lib/format'
import { SLOT_MAX, bandStrip, htmodeWidth, slotMin } from '../lib/channelPlan'
import type { BandStrip, StripTick } from '../lib/channelPlan'
import { ChannelAnalyser } from './ChannelAnalyser'
import './Radios.css'

const metricKinds = [
  'radio_utilization_pct',
  'radio_interference_pct',
  'radio_rx_airtime_pct',
  'radio_tx_airtime_pct',
  'radio_retry_delta_pct',
  'radio_tx_fail_delta_pct',
  'radio_signal_avg_dbm',
] as const

type MetricKind = typeof metricKinds[number]
type MetricValue = { value?: number; ts?: number; refreshFailed?: boolean }
type Metrics = Record<string, Partial<Record<MetricKind, MetricValue>>>
type Row = { deviceID: number; deviceName: string; radio: RadioView }

const metricFreshnessSeconds = 15 * 60
// One 5m rollup bucket beyond the freshness contract catches a point whose
// boundary falls just before `from` without fetching a day we never display.
const metricQueryBoundaryAllowanceSeconds = 5 * 60
const metricRefreshMilliseconds = 5 * 60 * 1000

const BANDS = ['2g', '5g', '6g'] as const

const radioID = (deviceID: number, key: string) => `${deviceID}/${key}`
const radioName = (row: Row) => `${row.deviceName} ${row.radio.radio_key}`
const canScan = (row: Row) => row.radio.scan_capability === 'present' && (row.radio.interfaces ?? []).some((iface) => iface.name.trim() !== '')

export function Radios() {
  const [data, setData] = useState<RadiosResponse | null>(null)
  const [metrics, setMetrics] = useState<Metrics>({})
  const [deviceFilter, setDeviceFilter] = useState('all')
  const [bandFilter, setBandFilter] = useState('all')
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const [metricError, setMetricError] = useState('')
  const [scanTarget, setScanTarget] = useState<{ deviceID: number; name: string; radio: RadioView } | null>(null)
  const [acknowledged, setAcknowledged] = useState(false)
  const [scanning, setScanning] = useState(false)
  const [scanError, setScanError] = useState('')
  const [notice, setNotice] = useState('')
  const dialogRef = useRef<HTMLDivElement>(null)
  const dialogTitleRef = useRef<HTMLHeadingElement>(null)
  const scanAlertRef = useRef<HTMLDivElement>(null)
  const dialogWasOpenRef = useRef(false)
  const returnFocusRef = useRef<HTMLButtonElement | null>(null)
  const scanOpenerRef = useRef<Row | null>(null)
  const tableHeadingRef = useRef<HTMLHeadingElement | null>(null)
  const requestGeneration = useRef(0)
  const pageRef = useRef<HTMLDivElement>(null)
  const [pageWidth, setPageWidth] = useState(0)
  const metricsRef = useRef<Metrics>({})

  const load = useCallback(async () => {
    const generation = ++requestGeneration.current
    setLoading(true)
    try {
      const next = await api.radios()
      if (generation !== requestGeneration.current) return
      const now = Math.floor(Date.now() / 1000)
      const entries = await Promise.all(next.devices.flatMap((device) => device.radios.flatMap((radio) =>
        metricKinds.map(async (kind) => {
          try {
            const series = await api.stats(
              kind,
              device.device_id,
              radio.radio_key,
              now - metricFreshnessSeconds - metricQueryBoundaryAllowanceSeconds,
              now,
            )
            const point = series.points.at(-1)
            return [radioID(device.device_id, radio.radio_key), kind,
              point ? { value: point.avg, ts: point.ts } : undefined, false] as const
          } catch {
            return [radioID(device.device_id, radio.radio_key), kind, undefined, true] as const
          }
        }),
      )))
      if (generation !== requestGeneration.current) return
      const nextMetrics: Metrics = {}
      let failures = 0
      for (const [id, kind, value, failed] of entries) {
        if (failed) failures++
        const retained = failed
          ? { ...(metricsRef.current[id]?.[kind] ?? {}), refreshFailed: true }
          : value
        if (retained == null) continue
        nextMetrics[id] = { ...(nextMetrics[id] ?? {}), [kind]: retained }
      }
      metricsRef.current = nextMetrics
      setData(next)
      setMetrics(nextMetrics)
      setError('')
      setMetricError(failures === 0 ? '' :
        `${failures} radio metric ${failures === 1 ? 'request' : 'requests'} failed to refresh. ` +
        'Successful metrics are current; failed metrics retain and label their last evidence.')
    } catch (e) {
      if (generation !== requestGeneration.current) return
      setError(e instanceof Error ? e.message : String(e))
      setMetricError('')
      const retained = markMetricsRefreshFailed(metricsRef.current)
      metricsRef.current = retained
      setMetrics(retained)
    } finally {
      if (generation === requestGeneration.current) setLoading(false)
    }
  }, [])

  useEffect(() => {
    void load()
    return () => { requestGeneration.current++ }
  }, [load])

  const watchKey = (data?.devices ?? []).map((device) => device.device_id).sort((a, b) => a - b).join(',')
  useEffect(() => {
    if (!watchKey) return
    const releases = watchKey.split(',').map(Number).map((id) => live.watch(id))
    const refresh = window.setInterval(() => void load(), metricRefreshMilliseconds)
    return () => {
      window.clearInterval(refresh)
      releases.forEach((release) => release())
    }
  }, [watchKey, load])

  useEffect(() => {
    if (scanTarget) {
      dialogWasOpenRef.current = true
      // Focus from script goes to the heading, which draws no ring (4.12), not to the full-screen backdrop.
      dialogTitleRef.current?.focus()
    } else if (dialogWasOpenRef.current) {
      dialogWasOpenRef.current = false
      // The control that opened the confirmation, or, when the layout changed under it (the page crossed 720 px and
      // the row was drawn again), the same radio's opener in the new layout, found by device and radio key (names can
      // repeat): its Scan… in the table, its Details in the list. With the radio gone (filtered out, removed), or focus
      // refused, the Radios heading.
      const opener = returnFocusRef.current
      const row = scanOpenerRef.current
      const page = pageRef.current
      const again = opener?.isConnected ? opener : row && page
        ? page.querySelector<HTMLElement>(`[data-scan-radio="${CSS.escape(radioID(row.deviceID, row.radio.radio_key))}"] button`)
        : null
      again?.focus()
      if (!again || document.activeElement !== again) tableHeadingRef.current?.focus()
    }
  }, [scanTarget])

  useEffect(() => {
    const el = pageRef.current
    if (!el || typeof ResizeObserver === 'undefined') return
    const measure = () => setPageWidth(el.clientWidth)
    const ro = new ResizeObserver(measure)
    ro.observe(el)
    measure()
    return () => ro.disconnect()
  }, [])

  useEffect(() => { if (scanError) scanAlertRef.current?.focus() }, [scanError])

  const rows = useMemo<Row[]>(() => (data?.devices ?? []).flatMap((device) =>
    device.radios.map((radio) => ({ deviceID: device.device_id, deviceName: device.name, radio })))
    .filter((row) => deviceFilter === 'all' || String(row.deviceID) === deviceFilter)
    .filter((row) => bandFilter === 'all' || row.radio.band === bandFilter),
  [data, deviceFilter, bandFilter])

  const strips = useMemo(() => BANDS
    .map((band) => bandStrip(band, rows.filter((row) => row.radio.band === band).map((row) => ({ name: radioName(row), radio: row.radio }))))
    .filter((strip) => strip.ticks.length > 0), [rows])

  const showingLastGood = error !== '' && data !== null

  const runScan = async () => {
    if (!scanTarget || !acknowledged) return
    setScanning(true)
    setScanError('')
    try {
      await api.scanRadio(scanTarget.deviceID, scanTarget.radio.radio_key, acknowledged)
      const completed = `${scanTarget.name} · ${scanTarget.radio.radio_key} scan completed.`
      closeScan()
      setNotice(completed)
      await load()
    } catch (e) {
      setScanError(e instanceof Error ? e.message : String(e))
    } finally {
      setScanning(false)
    }
  }

  const closeScan = () => {
    setScanTarget(null)
    setAcknowledged(false)
    setScanError('')
  }

  // `returnTo`: where focus goes when the confirmation closes: the Scan… pressed, or, for a Scan… inside a Details
  // panel (which closes as the confirmation opens), that panel's trigger.
  const openScan = (row: Row, returnTo: HTMLButtonElement | null) => {
    returnFocusRef.current = returnTo
    scanOpenerRef.current = row
    setScanTarget({ deviceID: row.deviceID, name: row.deviceName, radio: row.radio })
    setAcknowledged(false)
    setScanError('')
    setNotice('')
  }

  const trapDialog = (event: ReactKeyboardEvent<HTMLDivElement>) => {
    if (event.key === 'Escape' && !scanning) {
      event.preventDefault()
      closeScan()
      return
    }
    if (event.key !== 'Tab') return
    const focusable = Array.from(dialogRef.current?.querySelectorAll<HTMLElement>(
      'button:not([disabled]), input:not([disabled]), select:not([disabled]), [tabindex="0"]',
    ) ?? [])
    if (focusable.length === 0) return
    const first = focusable[0]
    const last = focusable[focusable.length - 1]
    const active = document.activeElement
    if (event.shiftKey && (active === first || active === dialogTitleRef.current || active === dialogRef.current)) {
      event.preventDefault(); last.focus()
    } else if (!event.shiftKey && active === last) {
      event.preventDefault(); first.focus()
    }
  }

  const narrow = useMedia(NARROW_QUERY)
  const { columns, hiddenNote, scanColumn, listDetails } = radioColumns(rows, metrics, showingLastGood, openScan, pageWidth, narrow)

  // Below 720 px the Suggested column is not drawn; its facts, and any readings that gave way, stay one press away
  // as text, behind one control beside the band: a 56 px row has room for one 44 px touch target, not two.
  const stateCell: ListCell<Row> = {
    header: 'Band',
    render: (row) => (
      <span className="radios-list-state" data-scan-radio={radioID(row.deviceID, row.radio.radio_key)}>
        {bandName(row.radio.band)}
        {listDetails(row)}
      </span>
    ),
  }

  const filtered = deviceFilter !== 'all' || bandFilter !== 'all'
  const fiveGHz = rows.filter((row) => row.radio.band === '5g')
  const dfsUnreported = fiveGHz.filter((row) => row.radio.channels_known && row.radio.channels.some((channel) => channel.dfs == null))
  const listUnreported = rows.filter((row) => !row.radio.channels_known)
  const partial = strips.flatMap((strip) => strip.blocks.filter((block) => block.sideUnknown))
  const mixed = strips.flatMap((strip) => strip.ticks.filter((tick) => tick.state === 'mixed').map((tick) => tick.channel))

  return (
    <>
    <div ref={pageRef} className="radios-page" inert={scanTarget != null} aria-hidden={scanTarget != null}>
      <div className="radios-toolbar" role="group" aria-label="Radio filters">
        <label className="radios-filter">
          Access point
          <select value={deviceFilter} onChange={(e) => setDeviceFilter(e.target.value)}>
            <option value="all">All</option>
            {data?.devices.map((device) => <option key={device.device_id} value={device.device_id}>{device.name}</option>)}
          </select>
        </label>
        <label className="radios-filter">
          Band
          <select value={bandFilter} onChange={(e) => setBandFilter(e.target.value)}>
            <option value="all">All</option><option value="2g">2.4 GHz</option><option value="5g">5 GHz</option><option value="6g">6 GHz</option>
          </select>
        </label>
        <div className="radios-toolbar-end">
          <Button onClick={() => void load()} disabled={loading}>{loading ? 'Refreshing…' : 'Refresh'}</Button>
        </div>
      </div>

      {error && (data == null
        ? <StateLine tone="critical" onRetry={() => void load()}>{error} — no radio inventory has loaded.</StateLine>
        : <StateLine tone="warning">{error} — showing the last successful radio state.</StateLine>)}
      {metricError && <StateLine tone="warning">{metricError}</StateLine>}
      {notice && <p className="radios-notice" role="status">{notice}</p>}
      {data && data.gaps.length > 0 && (
        <div className="radios-caveat">
          <span>
            Radio coverage is partial: {decimal(data.gaps.length)}{' '}
            {data.gaps.length === 1 ? 'source gap is' : 'source gaps are'} recorded.
          </span>
          <WhyPopover label="Why? About radio coverage" title="Radio coverage">
            <p>Missing data is not rendered as zero. These are the exact source limits:</p>
            <ul>{data.gaps.map((gap) => <li key={gap}>{gap}</li>)}</ul>
            <p>
              For stale or failed collection, open the named device and review its connection
              and “What the controller cannot read here.” Restore reachability for an offline
              router; refresh controller access only for a reported permission denial. Then
              allow another poll and refresh this page.
            </p>
            <p>
              An unknown channel list may be a firmware or driver limit; refreshing cannot
              make an unsupported source available. A stale scan can also leave suggestions
              unavailable. Running an RF scan is optional and requires separate consent because
              it can interrupt connected clients.
            </p>
          </WhyPopover>
        </div>
      )}

      {strips.length > 0 && (
        <section className="radios-section" aria-labelledby="radios-plan-heading">
          <div className="radios-section-head">
            <h2 id="radios-plan-heading" className="radios-heading">Channel plan</h2>
            <Legend strips={strips} />
          </div>
          <div className="radios-strips">
            {strips.map((strip) => <ChannelStrip key={strip.band} strip={strip} />)}
          </div>
          {(dfsUnreported.length > 0 || listUnreported.length > 0 || mixed.length > 0 || partial.length > 0) && (
            <div className="radios-caveat">
              {dfsUnreported.length > 0 && (
                <span>
                  DFS state is not reported by {dfsUnreported.length === rows.length ? 'these radios' : dfsUnreported.length === fiveGHz.length ? 'the 5 GHz radios' : names(dfsUnreported)}.
                </span>
              )}
              {listUnreported.length > 0 && (
                <span>{listUnreported.length === 1 ? 'The channel list of' : 'The channel lists of'} {names(listUnreported)} {listUnreported.length === 1 ? 'is' : 'are'} not reported.</span>
              )}
              {partial.map((block) => (
                <span key={`${block.channel}/${block.users.join()}`}>
                  {block.users.join(' and ')} {block.users.length === 1 ? 'is' : 'are'} on {partialPlacement(block)}, so only the primary 20 MHz is drawn.
                </span>
              ))}
              {mixed.length > 0 && (
                <span>{mixed.length === 1 ? 'Channel' : 'Channels'} {mixed.join(', ')} {mixed.length === 1 ? 'is' : 'are'} restricted on some of these radios only.</span>
              )}
              <WhyPopover label="Why? About channel states" title="Channel states">
                <p>
                  The controller cannot prove which restricted channels require DFS, so it labels
                  them restricted rather than guessing. OpenWrt&apos;s <code>freqlist.restricted</code>{' '}
                  flag is not proof of radar/DFS state. Configured channel exclusions are also
                  unavailable in this release.
                </p>
                <p>
                  No controller setting or RF scan can fill this evidence gap. Check the router&apos;s
                  wireless settings and driver information for its reported restrictions. Refresh
                  can update channel availability, but DFS remains unknown without an explicit source.
                </p>
              </WhyPopover>
            </div>
          )}
        </section>
      )}

      {!(error && data == null) && (
        <section className="radios-section" aria-labelledby="radios-table-heading">
          <h2 ref={tableHeadingRef} id="radios-table-heading" className="radios-heading" tabIndex={-1}>Radios</h2>
          <DataGrid
            tableLabel="Per-radio observability"
            noun="radios"
            rows={rows}
            columns={columns}
            rowKey={(row) => radioID(row.deviceID, row.radio.radio_key)}
            count={data ? `${decimal(rows.length)} ${rows.length === 1 ? 'radio' : 'radios'}` : undefined}
            note={hiddenNote}
            status={{ loading: loading && data == null }}
            list={{ state: stateCell, facts: ['channel', scanColumn ? 'scan' : 'utilization'] }}
            empty={filtered ? 'No radios match these filters.' : 'No radios are reported.'}
          />
        </section>
      )}

      {data && (
        <ChannelAnalyser
          radios={rows.map((row) => ({ id: radioID(row.deviceID, row.radio.radio_key), deviceName: row.deviceName, radio: row.radio,
            canScan: canScan(row), utilization: metrics[radioID(row.deviceID, row.radio.radio_key)]?.radio_utilization_pct }))}
          narrow={narrow}
          why={(
            <WhyPopover label="Why? About neighbouring networks" title="Neighbouring networks">
              <p>
                A scan lists the networks this radio could hear at that moment. It cannot see networks out of its
                range, non-Wi-Fi interference, or how much the neighbours transmit. The controller keeps one scan
                per radio, so there is no trend; scans run only when you start one.
              </p>
              <p>
                {rows.find((row) => row.radio.analysis)?.radio.analysis?.basis ?? 'Scan congestion is worked out from the networks one scan saw.'}{' '}
                A network whose width the scan does not report is counted as 40 MHz centred on its channel. The scan
                does not say which side a 2.4 GHz 40 MHz network&apos;s second half is on, so that is drawn centred too.
              </p>
              <p>
                Utilization is different: the radio measures how busy its own channel was, on every poll. Neither
                value changes a channel; this is advice only.
              </p>
            </WhyPopover>
          )}
        />
      )}
    </div>
    {scanTarget && (
      <div ref={dialogRef} role="dialog" aria-modal="true" aria-labelledby="radio-scan-title"
        tabIndex={-1} onKeyDown={trapDialog} className="radios-dialog"
        style={{ position: 'fixed', inset: 0, zIndex: 1000, padding: 20, overflowY: 'auto',
          display: 'grid', placeItems: 'center', background: 'rgba(0,0,0,.62)' }}>
        <div style={{ width: 'min(560px, 100%)' }}>
          <section className="ui-card">
            <header className="ui-card-header">
              <h2 ref={dialogTitleRef} id="radio-scan-title" tabIndex={-1} className="radios-dialog-title">Scan {scanTarget.name} · {scanTarget.radio.radio_key}</h2>
            </header>
            <div className="ui-card-body" data-padded="true">
            <Banner tone="critical">
              This takes one serving radio off-channel and may briefly interrupt every client on it. It targets only this device and this stable radio.
            </Banner>
            {scanError && <div ref={scanAlertRef} role="alert" tabIndex={-1} className="radios-scan-alert"><Banner tone="critical">Scan failed: {scanError}</Banner></div>}
            <label className="radios-acknowledge">
              <input type="checkbox" checked={acknowledged} onChange={(event) => setAcknowledged(event.target.checked)} />
              I understand this scan can disrupt connected clients on {scanTarget.radio.radio_key}.
            </label>
            <div style={{ display: 'flex', gap: 8 }}>
              <Button kind="primary" disabled={!acknowledged || scanning} onClick={() => void runScan()}>{scanning ? 'Scanning…' : 'Run one scan'}</Button>
              <Button disabled={scanning} onClick={closeScan}>Cancel</Button>
            </div>
            </div>
          </section>
        </div>
      </div>
    )}
    </>
  )
}

function WhyPopover({ label, title, children }: { label: string; title: string; children: ReactNode }) {
  return (
    <DetailsPopover triggerLabel="Why?" triggerAriaLabel={label} openTriggerAriaLabel={label} title={title}
      className="radios-why" panelClassName="radios-why-panel">
      {children}
    </DetailsPopover>
  )
}

function names(rows: Row[]) {
  const all = rows.map(radioName)
  return all.length <= 2 ? all.join(' and ') : `${all.slice(0, -1).join(', ')} and ${all.at(-1)}`
}

function Legend({ strips }: { strips: BandStrip[] }) {
  const states = new Set(strips.flatMap((strip) => strip.ticks.map((tick) => tick.state)))
  return (
    <ul className="radios-legend" aria-label="Channel plan legend">
      <li><span className="radio-legend-sample" data-state="in-use" aria-hidden="true">36</span>In use</li>
      {(states.has('restricted') || states.has('mixed')) && (
        <li><span className="radio-legend-sample" data-state="restricted" aria-hidden="true">52</span>Restricted</li>
      )}
      {states.has('unknown') && (
        <li><span className="radio-legend-sample" data-state="unknown" aria-hidden="true">60</span>Availability not reported</li>
      )}
    </ul>
  )
}

function ChannelStrip({ strip }: { strip: BandStrip }) {
  const label = bandName(strip.band)
  // A strip wider than its column scrolls inside itself; it holds nothing focusable, so while it overflows the
  // scroller is the tab stop that lets the arrow keys reach the rest of it.
  const scroller = useRef<HTMLDivElement>(null)
  const [overflows, setOverflows] = useState(false)
  useEffect(() => {
    const el = scroller.current
    if (!el || typeof ResizeObserver === 'undefined') return
    const measure = () => setOverflows(el.scrollWidth - el.clientWidth > 1)
    const ro = new ResizeObserver(measure)
    ro.observe(el)
    measure()
    return () => ro.disconnect()
  }, [])
  return (
    <div className="radio-band">
      <div className="radio-band-label" aria-hidden="true">{label}</div>
      <div ref={scroller} className="radio-strip-scroll" data-scroll-x
        {...(overflows ? { tabIndex: 0, role: 'region', 'aria-label': `${label} channel plan, scrolls sideways` } : {})}>
        <div className="radio-strip" style={{ minWidth: strip.slots * slotMin(strip.ticks.map((tick) => tick.channel)), maxWidth: strip.slots * SLOT_MAX }}>
          {strip.blocks.map((block) => (
            <span
              key={`${block.from}-${block.to}-${block.channel}`}
              className="radio-block"
              style={{ left: `${block.left * 100}%`, width: `${block.width * 100}%` }}
              title={blockLabel(block)}
              aria-hidden="true"
            />
          ))}
          <ul className="radio-ticks" aria-label={`${label} channels`}>
            {strip.ticks.map((tick) => (
              <li
                key={tick.channel}
                className="radio-channel"
                data-state={tick.state}
                data-covered={tick.covered && tick.state !== 'in-use' ? 'true' : undefined}
                data-edge={tick.edge ? 'true' : undefined}
                style={{ left: `${tick.left * 100}%`, width: `${tick.width * 100}%` }}
                title={tickLabel(tick, strip)}
                aria-label={tickLabel(tick, strip)}
              >
                {tick.channel}
              </li>
            ))}
          </ul>
        </div>
      </div>
    </div>
  )
}

/** Why a bonded channel in use is drawn as its primary 20 MHz only. */
function partialPlacement(block: BandStrip['blocks'][number]) {
  const width = block.widthMHz == null ? 'a bonded channel' : `a ${withUnit(block.widthMHz, 'MHz')} channel`
  return block.from < 3000 ? `${width} whose secondary side is not reported` : `${width} whose position in the band is not established`
}

function blockLabel(block: BandStrip['blocks'][number]) {
  const width = block.widthMHz == null ? 'width not reported' : withUnit(block.widthMHz, 'MHz')
  const side = block.sideUnknown ? `; ${partialPlacement(block)}, so only the primary 20 MHz is drawn` : ''
  return `In use by ${block.users.join(' and ')}: channel ${block.channel}, ${width}, ${decimal(block.from)}–${withUnit(block.to, 'MHz')}${side}`
}

function tickLabel(tick: StripTick, strip: BandStrip) {
  const users = strip.blocks.filter((block) => block.channel === tick.channel).flatMap((block) => block.users)
  const state = tick.state === 'in-use'
    ? `in use by ${users.join(' and ') || 'a radio'}`
    : tick.state === 'mixed' ? 'restricted on some radios only'
      : tick.state === 'unknown' ? 'availability not reported' : tick.state
  const partialBlock = strip.blocks.find((block) => block.channel === tick.channel && block.sideUnknown)
  const partial = partialBlock ? `; ${partialPlacement(partialBlock)}, so only the primary 20 MHz is drawn` : ''
  return `Channel ${tick.channel} · ${withUnit(tick.mhz, 'MHz')}, ${state}${tick.covered && tick.state !== 'in-use' ? ', inside a channel in use' : ''}${strip.band === '5g' ? ', DFS unknown' : ''}${partial}`
}

/** The radio's name column, and the room the other columns leave for it. */
const SUBJECT_WIDTH = 160
const FIT_SLACK = 16
/** Columns give way in this order as the page narrows. A dropped Suggested column's evidence moves beside the radio's name. */
const FIT_ORDER = ['airtime', 'interference', 'retry', 'suggested', 'signal']
/** The reading columns, in table order. */
const METRIC_KEYS = ['utilization', 'interference', 'airtime', 'retry', 'signal']

/** The table's columns, less every column that is unavailable on every row; `hiddenNote` says which and why. */
function radioColumns(rows: Row[], metrics: Metrics, showingLastGood: boolean, openScan: (row: Row, returnTo: HTMLButtonElement | null) => void, pageWidth: number, narrow: boolean) {
  const values = (row: Row) => metrics[radioID(row.deviceID, row.radio.radio_key)] ?? {}
  const reported = (kinds: MetricKind[]) => rows.some((row) => kinds.some((kind) => metricKnown(values(row)[kind])))

  const metricColumn = (key: string, header: string, kinds: MetricKind[], format: (value: number) => string, width = 96): Column<Row> => ({
    key, header, kind: 'number', width,
    render: (row) => kinds.length === 1
      ? metric(values(row)[kinds[0]], format)
      : <>{metric(values(row)[kinds[0]], format)} / {metric(values(row)[kinds[1]], format)}</>,
    sortBy: kinds.length === 1 ? (row) => values(row)[kinds[0]]?.value ?? -Infinity : undefined,
  })

  // Set once the columns are fitted: the Suggested column gave way, so its evidence sits beside the radio's name.
  let suggestionMoved = false
  // The metric columns that gave way, with their values kept one press away as text.
  let droppedMetrics: Column<Row>[] = []
  const readingsBody = (row: Row) => droppedMetrics.length === 0 ? null : (
    <ul className="radios-readings">
      {droppedMetrics.map((column) => <li key={column.key}><span>{column.header}</span><span>{column.render(row)}</span></li>)}
    </ul>
  )
  const readingsDetails = (row: Row, className: string) => droppedMetrics.length === 0 ? null : (
    <DetailsPopover triggerLabel="Readings" triggerAriaLabel={`Readings for ${radioName(row)}`}
      openTriggerAriaLabel={`Readings for ${radioName(row)}`} title={`Readings · ${radioName(row)}`}
      className={`radios-why ${className}`} panelClassName="radios-why-panel">
      {readingsBody(row)}
    </DetailsPopover>
  )
  // The latest scan as one line of text, for a list row's Details. Only a completed scan has a neighbour count: a
  // failed or unfinished one stored no observations to count.
  const scanStatus = (row: Row) => {
    const scan = row.radio.latest_scan
    if (!scan) return 'No scan is stored.'
    const at = when(scan.finished_at ?? scan.started_at)
    return scan.status === 'completed'
      ? `Latest scan completed, ${at}: ${decimal(row.radio.latest_observations.length)} BSS.`
      : `Latest scan ${scan.status}, ${at}; no neighbours counted.`
  }
  // A list row's one control: the suggestion alone keeps its own name; readings, a scan the radio can run, or both
  // with a suggestion, are the radio's Details. The row itself has room for no second 44 px target, so Scan… is here.
  const listDetails = (row: Row) => {
    const readings = readingsBody(row)
    const scannable = canScan(row)
    if (!readings && !scannable) return suggestionDetails(row, 'radios-list-details')
    const suggestion = suggestionBody(row)
    const headed = [suggestion, readings, scannable].filter(Boolean).length > 1
    return (
      <DetailsPopover triggerLabel="Details" triggerAriaLabel={`Details for ${radioName(row)}`}
        openTriggerAriaLabel={`Details for ${radioName(row)}`} title={`Details · ${radioName(row)}`}
        className="radios-why radios-list-details" panelClassName="radios-why-panel">
        {(close) => (
          <>
            {suggestion && <><p className="radios-why-head">Suggested channel</p>{suggestion}</>}
            {readings && <>{headed && <p className="radios-why-head">Readings</p>}{readings}</>}
            {scannable && (
              <div className="radios-list-scan">
                {headed && <p className="radios-why-head">RF scan</p>}
                <p>{scanStatus(row)}</p>
                <Button onClick={(event) => {
                  const trigger = event.currentTarget.closest('.details-popover')?.querySelector<HTMLButtonElement>('.details-popover-trigger')
                  close()
                  openScan(row, trigger ?? null)
                }}>Scan…</Button>
              </div>
            )}
          </>
        )}
      </DetailsPopover>
    )
  }
  const candidates: Array<{ column: Column<Row>; shown: boolean }> = [
    { shown: true, column: {
      key: 'radio', header: 'Radio', kind: 'name',
      render: (row) => (
        <span className="radios-subject">
          <span className="radios-subject-device" title={row.deviceName}>{row.deviceName}</span>
          <span className="radios-subject-key"> · {row.radio.radio_key}</span>
          {suggestionMoved && suggestionDetails(row, 'radios-subject-details')}
          {readingsDetails(row, 'radios-subject-details')}
          {(row.radio.stale || showingLastGood) && (
            <span className="radios-stale">
              {showingLastGood ? 'Last known · refresh failed' : `Last known · ${when(row.radio.inventory_observed_at)}`}
            </span>
          )}
        </span>
      ),
      sortBy: radioName,
    } },
    { shown: true, column: { key: 'band', header: 'Band', width: 72, render: (row) => bandName(row.radio.band), sortBy: (row) => row.radio.band ?? '' } },
    { shown: true, column: {
      key: 'channel', header: 'Channel', width: 112, render: channelText,
      sortBy: (row) => row.radio.current_channel ?? -1,
    } },
    { shown: reported(['radio_utilization_pct']), column: metricColumn('utilization', 'Utilization', ['radio_utilization_pct'], airtimePercent) },
    { shown: reported(['radio_interference_pct']), column: metricColumn('interference', 'Interference', ['radio_interference_pct'], airtimePercent) },
    // Columns that do not fit give way in `FIT_ORDER`, below.
    { shown: reported(['radio_rx_airtime_pct', 'radio_tx_airtime_pct']), column: { ...metricColumn('airtime', 'RX / TX airtime', ['radio_rx_airtime_pct', 'radio_tx_airtime_pct'], airtimePercent, 136) } },
    { shown: reported(['radio_retry_delta_pct', 'radio_tx_fail_delta_pct']), column: metricColumn('retry', 'Retry / fail', ['radio_retry_delta_pct', 'radio_tx_fail_delta_pct'], retryPercent, 128) },
    { shown: reported(['radio_signal_avg_dbm']), column: metricColumn('signal', 'Signal', ['radio_signal_avg_dbm'], dbm) },
    { shown: rows.some((row) => row.radio.suggested), column: {
      key: 'suggested', header: 'Suggested', width: 170,
      render: (row) => row.radio.suggested
        ? <span className="radios-suggested">Ch {row.radio.suggested.channel} · {plainNumber(row.radio.suggested.score, 1)}{suggestionDetails(row, 'radios-cell-details')}</span>
        : <Unknown why="No suggestion: it needs a completed RF scan of this radio" />,
    } },
    { shown: rows.some((row) => canScan(row) || row.radio.latest_scan), column: {
      key: 'scan', header: 'RF scan', width: 168,
      render: (row) => (
        <span className="radios-scan" data-scan-radio={radioID(row.deviceID, row.radio.radio_key)}>
          {canScan(row)
            // A list row's fact slot is one line: it shows the scan's state, and Scan… sits in the row's Details.
            ? (narrow ? !row.radio.latest_scan && <span className="radios-muted">Not scanned</span> : <Button onClick={(event) => openScan(row, event.currentTarget)}>Scan…</Button>)
            : !row.radio.latest_scan && <Unknown why={`This radio cannot be scanned (capability: ${row.radio.scan_capability})`} />}
          {row.radio.latest_scan && (
            <span className="radios-muted"
              title={`Latest scan ${row.radio.latest_scan.status}, ${when(row.radio.latest_scan.finished_at ?? row.radio.latest_scan.started_at)}`}>
              {row.radio.latest_scan.status === 'completed' ? `${decimal(row.radio.latest_observations.length)} BSS` : `Scan ${row.radio.latest_scan.status}`}
              <span className="radios-sr">, latest scan {when(row.radio.latest_scan.finished_at ?? row.radio.latest_scan.started_at)}</span>
            </span>
          )}
        </span>
      ),
    } },
  ]

  const hidden = rows.length === 0 ? [] : candidates.filter((candidate) => !candidate.shown).map((candidate) => candidate.column)
  let columns = rows.length === 0 ? candidates.map((candidate) => candidate.column) : candidates.filter((candidate) => candidate.shown).map((candidate) => candidate.column)
  // The table never scrolls sideways: while the columns need more than the page has, the least-read one gives way.
  if (rows.length > 0 && pageWidth > 0) {
    const need = () => SUBJECT_WIDTH + columns.slice(1).reduce((sum, column) => sum + (column.width ?? 0), 0)
    for (const key of FIT_ORDER) {
      if (need() <= pageWidth - FIT_SLACK) break
      if (!columns.some((column) => column.key === key)) continue
      const gone = columns.find((column) => column.key === key)!
      columns = columns.filter((column) => column !== gone)
      if (key === 'suggested') suggestionMoved = true
      else droppedMetrics.push(gone)
    }
  }
  const scanHidden = hidden.some((column) => column.key === 'scan')
  // A list row (below 720 px) draws only the channel and one more fact, whatever the fit above kept: every other
  // reported reading goes behind its Details.
  if (narrow && rows.length > 0) {
    const listed = scanHidden ? 'utilization' : 'scan'
    droppedMetrics = candidates.filter(({ column, shown }) => shown && METRIC_KEYS.includes(column.key) && column.key !== listed)
      .map(({ column }) => column)
  }
  const suggestedHidden = hidden.some((column) => column.key === 'suggested')
  const metricsHidden = hidden.filter((column) => column.key !== 'scan' && column.key !== 'suggested').map((column) => column.header)
  const parts: string[] = []
  if (metricsHidden.length > 0) {
    parts.push(`${list(metricsHidden)} ${metricsHidden.length === 1 ? 'is' : 'are'} hidden: no radio has reported ${metricsHidden.length === 1 ? 'it' : 'them'} in the last 15 minutes.`)
  }
  if (droppedMetrics.length > 0) {
    // Back in column order, as the table would print them.
    droppedMetrics = candidates.map((candidate) => candidate.column).filter((column) => droppedMetrics.includes(column))
    const names = droppedMetrics.map((column) => column.header)
    parts.push(`${list(names)} ${names.length === 1 ? 'is' : 'are'} hidden at this width: open ${narrow ? "Details beside the radio's band" : "Readings beside the radio's name"} to read ${names.length === 1 ? 'it' : 'them'}.`)
  }
  const anyCanScan = rows.some(canScan)
  const cannot = rows.length === 1 ? 'this radio cannot' : 'none of these radios can'
  if (scanHidden && suggestedHidden) {
    parts.push(`Suggested channels need an RF scan, and ${cannot} be scanned.`)
  } else if (scanHidden) {
    parts.push(`RF scan is hidden: ${cannot} be scanned.`)
  } else if (suggestedHidden) {
    parts.push(anyCanScan
      ? `Suggested channels appear after an RF scan: run a scan from ${narrow ? "the radio's Details" : 'the RF scan column'}.`
      : `Suggested channels appear after an RF scan, and ${cannot} be scanned now.`)
  }
  return { columns, hiddenNote: parts.length > 0 ? parts.join(' ') : undefined, scanColumn: !scanHidden && rows.length > 0, listDetails }
}

/** The suggestion's evidence as text; informational only, no control to apply it. */
function suggestionBody(row: Row) {
  const suggested = row.radio.suggested
  if (!suggested) return null
  return (
    <>
      <p>
        Channel {suggested.channel}, score {plainNumber(suggested.score, 1)}. Based on scan {when(suggested.observed_at)}. {suggested.basis}
      </p>
      <p>This is advice only; the controller changes no channel.</p>
    </>
  )
}

/** The suggestion's evidence in a nonmodal popover. */
function suggestionDetails(row: Row, className: string) {
  const body = suggestionBody(row)
  if (!body) return null
  return (
    <DetailsPopover triggerLabel="Suggestion" triggerAriaLabel={`Suggested channel for ${radioName(row)}`}
      openTriggerAriaLabel={`Suggested channel for ${radioName(row)}`} title={`Suggested channel · ${radioName(row)}`}
      className={`radios-why ${className}`} panelClassName="radios-why-panel">
      {body}
    </DetailsPopover>
  )
}

function list(items: string[]) {
  return items.length <= 2 ? items.join(' and ') : `${items.slice(0, -1).join(', ')} and ${items.at(-1)}`
}

function channelText(row: Row) {
  const radio = row.radio
  if (radio.current_ambiguous) return 'Ambiguous'
  if (radio.current_channel == null) return <Unknown why="The radio does not report its current channel" />
  const width = htmodeWidth(radio.htmode)
  return width == null ? decimal(radio.current_channel) : `${decimal(radio.current_channel)} · ${withUnit(width, 'MHz')}`
}

const airtimePercent = (value: number) => percent(value, 0)
const retryPercent = (value: number) => percent(value, 1)

/** Something to print: a sample, or a failed request that has to be said. */
function metricKnown(point: MetricValue | undefined) {
  return point != null && ((point.value != null && point.ts != null) || point.refreshFailed === true)
}

function metric(point: MetricValue | undefined, format: (value: number) => string) {
  if (point == null) return <Unknown why="The radio has not reported this in the last 15 minutes" />
  if (point.value == null || point.ts == null) {
    return point.refreshFailed
      ? <span title="The latest metric request failed and no earlier sample is available" className="radios-warning">Refresh failed</span>
      : <Unknown why="The radio has not reported this in the last 15 minutes" />
  }
  const age = Math.floor(Date.now() / 1000) - point.ts
  const stale = age > metricFreshnessSeconds || age < -60
  const formatted = format(point.value)
  if (!stale && !point.refreshFailed) return formatted
  const label = [stale ? 'Stale' : 'Last known', point.refreshFailed ? 'refresh failed' : '']
    .filter(Boolean).join(' · ')
  return (
    <span title={`Last metric sample was ${ageText(point.ts)}${point.refreshFailed ? '; the latest refresh failed' : ''}`}>
      <span>{formatted}</span> <span className="radios-warning">{label}</span>
    </span>
  )
}

function markMetricsRefreshFailed(metrics: Metrics): Metrics {
  const retained: Metrics = {}
  for (const [id, values] of Object.entries(metrics)) {
    retained[id] = Object.fromEntries(
      Object.entries(values).map(([kind, value]) => [kind, { ...value, refreshFailed: true }]),
    ) as Partial<Record<MetricKind, MetricValue>>
  }
  return retained
}

function bandName(band?: string) {
  return formatBand(band) ?? 'Unknown'
}

function when(ts?: number) {
  return ts ? dateTimeMs(ts) : 'time unavailable'
}
