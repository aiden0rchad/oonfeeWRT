import { useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import type { CSSProperties, KeyboardEvent as ReactKeyboardEvent, ReactNode } from 'react'
import type { RadioChannelRollup, RadioScanBSS, RadioView } from '../lib/api'
import { Button } from '../components/ui'
import { DataGrid } from '../components/DataGrid'
import type { Column } from '../components/DataGrid'
import { age, bandName as formatBand, dateTimeMs, dbm, decimal, mac, percent, withUnit } from '../lib/format'
import { SLOT_MAX, axisAt, axisSegment, currentOf, occupiedSpan, overlapsChannels, slotMin, stripAxis } from '../lib/channelPlan'
import type { StripAxis } from '../lib/channelPlan'

/** One radio as the analyser draws it. `utilization` is the radio's own measured channel utilization, kept apart from
 *  the scan's congestion on purpose: the two are different measurements and never share a name. */
export interface AnalyserRadio {
  id: string
  deviceName: string
  radio: RadioView
  canScan: boolean
  utilization?: { value?: number; ts?: number; refreshFailed?: boolean }
}

/** A heat-strip row: a channel of the roll-up, or this radio's current channel when the roll-up does not list it
 *  (`notListed` says why: the list leaves it out, or the radio reports no list at all). */
type AnalyserRow = RadioChannelRollup & { notListed?: 'left-out' | 'list-unknown' }

/** The signal range the chart's height spans. */
const SIGNAL_TOP = -20
const SIGNAL_BOTTOM = -100
const SIGNAL_GRID = [-40, -60, -80]
/** The same age past which the controller stops making a suggestion from a scan. */
const SCAN_OLD_MS = 24 * 3600 * 1000
const UTILIZATION_FRESH_SECONDS = 15 * 60
/** The heat tooltip's distance from its cell, and how long it waits before going when the pointer leaves the cell or
 *  the tooltip: long enough to cross the gap between them. */
const TIP_GAP = 4
const TIP_HIDE_DELAY_MS = 300

export type CongestionLevel = 'none' | 'low' | 'moderate' | 'high'

/** The heat strip's four steps of one blue ramp. They group a continuous value for the eye; the readout prints it. */
export function congestionLevel(value: number | null): CongestionLevel | null {
  if (value == null) return null
  return value === 0 ? 'none' : value < 25 ? 'low' : value < 50 ? 'moderate' : 'high'
}

const bandName = (band?: string) => formatBand(band) ?? 'Unknown band'
const radioLabel = (item: AnalyserRadio) => `${item.deviceName} · ${item.radio.radio_key}`
const unscoredRestricted = (row: AnalyserRow) => row.availability === 'restricted' && !row.notListed

/** "Neighbouring networks": one chart and heat strip per radio whose latest scan completed, and one line for each
 *  radio without one. Read-only; nothing here starts a scan or changes a channel. */
export function ChannelAnalyser({ radios, why, narrow = false }: { radios: AnalyserRadio[]; why: ReactNode; narrow?: boolean }) {
  if (radios.length === 0 || !radios.some((item) => item.radio.latest_scan || item.canScan)) return null
  const analysed = radios.filter((item) => item.radio.analysis)
  const missing = radios.filter((item) => !item.radio.analysis)
  return (
    <section className="radios-section" aria-labelledby="radios-neighbours-heading">
      <div className="radios-section-head">
        <h2 id="radios-neighbours-heading" className="radios-heading">Neighbouring networks</h2>
        {analysed.length > 0 && <CongestionLegend />}
      </div>
      <p className="radios-caveat">
        <span>Scan congestion comes from the networks one stored scan saw. It is not the utilization the radio measures.</span>
        {why}
      </p>
      {analysed.map((item) => <RadioNeighbours key={item.id} item={item} />)}
      {missing.length > 0 && (
        <ul className="radio-analysis-missing" aria-label="Radios without neighbour data">
          {missing.map((item) => (
            <li key={item.id}><span className="radio-analysis-missing-name">{radioLabel(item)}</span> {missingText(item, narrow)}</li>
          ))}
        </ul>
      )}
    </section>
  )
}

/** Below 720 px (`narrow`) a radio's Scan… sits in its Details, not in an RF scan column. */
function missingText(item: AnalyserRadio, narrow: boolean) {
  const scan = item.radio.latest_scan
  if (scan?.status === 'failed') return `Neighbours unknown: the latest scan failed (${dateTimeMs(scan.finished_at ?? scan.started_at)}).`
  if (scan && scan.status !== 'completed') return `Neighbours unknown: a scan started ${dateTimeMs(scan.started_at)} has not finished.`
  if (scan) return `Neighbours unknown: the latest scan (started ${dateTimeMs(scan.started_at)}) has no finish time, so it cannot be dated.`
  return item.canScan
    ? `Neighbours unknown: no scan is stored. Run one from ${narrow ? "the radio's Details in the list" : 'the RF scan column'}; it can interrupt clients on this radio.`
    : `Neighbours unknown: no scan is stored, and this radio cannot be scanned (capability: ${item.radio.scan_capability}).`
}

function CongestionLegend() {
  return (
    <ul className="radios-legend" aria-label="Scan congestion legend">
      <li><span className="radio-heat-sample" data-level="none" aria-hidden="true">0</span>No weighted overlap</li>
      <li><span className="radio-heat-sample" data-level="low" aria-hidden="true">12</span>Low, under 25</li>
      <li><span className="radio-heat-sample" data-level="moderate" aria-hidden="true">37</span>Moderate, 25–49.9</li>
      <li><span className="radio-heat-sample" data-level="high" aria-hidden="true">62</span>High, 50 and over</li>
      <li><span className="radio-heat-sample" data-availability="restricted" aria-hidden="true">–</span>Restricted: no value</li>
      <li><span className="radio-heat-sample" data-availability="unknown" aria-hidden="true">?</span>Unknown</li>
    </ul>
  )
}

/** The radio's band: as the inventory says, else that of its current frequency (as the controller resolves it for
 *  the suggestion), else the band most of its scanned channels are in. */
function bandOf(radio: RadioView) {
  if (radio.band) return radio.band
  const current = currentOf(radio)
  if (current) return current.mhz < 2500 ? '2g' : current.mhz < 5925 ? '5g' : '6g'
  const counts = new Map<string, number>()
  radio.analysis?.channels.forEach((row) => row.band && counts.set(row.band, (counts.get(row.band) ?? 0) + 1))
  return [...counts].sort((a, b) => b[1] - a[1])[0]?.[0] ?? ''
}

/** The channel numbers a fit-to-width phone axis has room for: the first of each run and this radio's own. */
function phoneLabels(axis: StripAxis, rows: AnalyserRow[], current: { channel: number; mhz: number } | null) {
  const out = new Set<number>()
  if (current) out.add(current.channel)
  for (const segment of axis.segments) {
    const first = rows.find((row) => row.mhz >= segment.from && row.mhz <= segment.to)
    if (first && !(current && first.channel !== current.channel && Math.abs(first.mhz - current.mhz) < 3 * axis.spacing)) out.add(first.channel)
  }
  return out
}

function RadioNeighbours({ item }: { item: AnalyserRadio }) {
  const { radio } = item
  const analysis = radio.analysis!
  const band = bandOf(radio)
  const current = currentOf(radio)
  const currentChannel = current?.channel
  const currentMHz = current?.mhz
  const channels = useMemo<AnalyserRow[]>(() => {
    // Without a channel list the rows are the channels the scan saw, and none can be valued: each says why, and keeps
    // what the scan saw on it.
    const rows: AnalyserRow[] = analysis.channels.filter((row) => !band || !row.band || row.band === band)
      .map((row) => radio.channels_known ? row : { ...row, notListed: 'list-unknown' as const })
    if (currentChannel != null && currentMHz != null && !rows.some((row) => row.channel === currentChannel)) {
      rows.push({ band, channel: currentChannel, mhz: currentMHz, availability: 'unknown', networks: 0, overlapping: 0,
        unknown_signal: 0, widths: [], unknown_width: 0, congestion: null, notListed: radio.channels_known ? 'left-out' : 'list-unknown' })
      rows.sort((a, b) => a.mhz - b.mhz)
    }
    return rows
  }, [analysis, band, currentChannel, currentMHz, radio.channels_known])
  // A network is drawn when it covers one of these channels' 20 MHz, the interval the score counts it on; the axis
  // then reaches as far as it does, so it is drawn whole. No heat cell is added for a channel the radio does not list.
  const centres = useMemo(() => channels.map((row) => row.mhz), [channels])
  const drawn = useMemo(() => radio.latest_observations.filter((row) => overlapsChannels(centres, row.span_from_mhz, row.span_to_mhz)),
    [centres, radio.latest_observations])
  const axis = useMemo(() => stripAxis(band, centres, [
    ...(currentMHz != null ? [{ home: currentMHz, ...occupiedSpan(band, currentMHz, radio.htmode) }] : []),
    ...drawn.map((row) => ({ home: row.mhz, from: row.span_from_mhz, to: row.span_to_mhz })),
  ]), [band, centres, currentMHz, radio.htmode, drawn])
  const undrawn = radio.latest_observations.length - drawn.length
  const estimated = drawn.some((row) => !row.span_width_known || row.span_placement_estimated)
  const signalMissing = drawn.some((row) => row.signal == null)
  const defaultChannel = channels.find((row) => row.channel === currentChannel) ?? channels[0]
  const [selected, setSelected] = useState(defaultChannel?.channel)
  const selectedRow = channels.find((row) => row.channel === selected) ?? defaultChannel
  const [showTable, setShowTable] = useState(false)
  const observedAt = analysis.observed_at
  const old = Date.now() - observedAt > SCAN_OLD_MS
  const headingID = `radio-analysis-${item.id.replace(/[^a-z0-9]/gi, '-')}`
  const slots = axis.length / axis.spacing
  const canvasStyle = { '--radio-analysis-min': `${slots * slotMin(channels.map((row) => row.channel))}px`, maxWidth: slots * SLOT_MAX } as CSSProperties
  const labelled = phoneLabels(axis, channels, current)
  // On a phone the radio's own channel label is a badge wider than its slot. It is centred on its tick and, where that
  // would cross an edge of the plot, held just inside it: measured from the badge's real width, so a sparse list's
  // wide slots, an edge channel and enlarged text all place it right. A badge wider than the whole plot (one channel,
  // large text) starts at the plot's left edge, which is the scroller's, and runs into the space beside a plot capped
  // short of the screen. `null` until measured: then CSS centres it.
  const axisRef = useRef<HTMLUListElement>(null)
  const [badgeLeft, setBadgeLeft] = useState<number | null>(null)
  useLayoutEffect(() => {
    const plot = axisRef.current
    const slot = plot?.querySelector<HTMLElement>('.radio-channel[data-state="in-use"]')
    const label = slot?.querySelector<HTMLElement>('.radio-channel-label')
    if (!plot || !slot || !label) {
      setBadgeLeft(null)
      return
    }
    const measure = () => {
      const [p, s, width] = [plot.getBoundingClientRect(), slot.getBoundingClientRect(), label.getBoundingClientRect().width]
      if (p.width <= 0) return
      const centred = s.width / 2 - width / 2
      const left = Math.max(p.left - s.left, Math.min(p.right - s.left - width, centred))
      setBadgeLeft((was) => was != null && Math.abs(was - left) < 0.5 ? was : left)
    }
    const observer = typeof ResizeObserver === 'undefined' ? null : new ResizeObserver(measure)
    observer?.observe(plot)
    observer?.observe(label)
    measure()
    return () => observer?.disconnect()
  }, [axis, currentChannel])

  return (
    <article className="radio-analysis" aria-labelledby={headingID}>
      <header className="radio-analysis-head">
        <h3 id={headingID} className="radio-analysis-title">{radioLabel(item)}</h3>
        <span className="radio-analysis-band">{bandName(band)}{current ? ` · on channel ${current.channel}` : ''}</span>
      </header>
      <p className="radio-analysis-meta">
        <span className="radio-analysis-snapshot">Snapshot, not continuous</span>
        <span>
          Scanned {dateTimeMs(observedAt)} ({age(observedAt / 1000)}) · {decimal(radio.latest_observations.length)}{' '}
          {radio.latest_observations.length === 1 ? 'network' : 'networks'} seen
        </span>
        {old && <span className="radios-warning">Older than a day</span>}
        {radio.stale && <span className="radios-warning">Channel list last known</span>}
      </p>
      {channels.length === 0 ? (
        <p className="radios-caveat">
          No channel to show: {radio.channels_known
            ? 'the radio lists no channel in this band and does not report its current channel.'
            : 'the radio reports neither its channel list nor its current channel.'}
        </p>
      ) : (
        <>
          <div className="radio-analysis-plot">
            <div className="radio-analysis-gutter" aria-hidden="true">
              <div className="radio-analysis-yaxis">
                {SIGNAL_GRID.map((value) => <span key={value} style={{ bottom: `${signalHeight(value)}%` }}>{dbm(value)}</span>)}
              </div>
              <span className="radio-analysis-row-label">Channel</span>
              <span className="radio-analysis-row-label">Scan congestion</span>
            </div>
            <div className="radio-analysis-scroll" data-scroll-x>
              <div className="radio-analysis-canvas" style={canvasStyle}>
                <NeighbourChart axis={axis} band={band} radio={radio} observations={drawn} selected={selectedRow} />
                <ul ref={axisRef} className="radio-analysis-axis" aria-hidden="true">
                  {channels.map((row) => {
                    const slot = slotOf(axis, row.mhz)
                    const inUse = row.channel === currentChannel
                    return slot && (
                      <li key={row.channel} className="radio-channel" data-state={inUse ? 'in-use' : undefined}
                        data-minor={labelled.has(row.channel) ? undefined : 'true'}
                        data-badge-placed={inUse && badgeLeft != null ? 'true' : undefined}
                        style={{ left: `${slot.left * 100}%`, width: `${slot.width * 100}%`,
                          ...(inUse && badgeLeft != null ? { '--radio-badge-left': `${badgeLeft}px` } : {}) } as CSSProperties}>
                        <span className="radio-channel-label">{row.channel}</span>
                      </li>
                    )
                  })}
                </ul>
                <HeatStrip axis={axis} rows={channels} currentChannel={currentChannel} label={radioLabel(item)}
                  selected={selectedRow?.channel} onSelect={setSelected} />
              </div>
            </div>
          </div>
          <ul className="radio-analysis-key" aria-label="Chart marks">
            {current && (
              <li>
                <span className="radio-analysis-key-mark" data-mark="own" aria-hidden="true" />
                {currentMHz != null && occupiedSpan(band, currentMHz, radio.htmode).sideUnknown
                  ? 'This radio’s channel: primary 20 MHz only, its bonded position is not established'
                  : 'This radio’s channel'}
              </li>
            )}
            {drawn.length > 0 && <li><span className="radio-analysis-key-mark" data-mark="network" aria-hidden="true" />A network: height is signal, width is its span</li>}
            {estimated && <li><span className="radio-analysis-key-mark" data-mark="estimated" aria-hidden="true" />Dashed: width or position estimated</li>}
            {signalMissing && <li><span className="radio-analysis-key-mark" data-mark="no-signal" aria-hidden="true" />Hatched and low: signal not reported</li>}
          </ul>
        </>
      )}
      {selectedRow && (
        <>
          <label className="radio-analysis-picker">
            Channel
            <select aria-label={`Channel, ${radioLabel(item)}`} value={selectedRow.channel} onChange={(event) => setSelected(Number(event.target.value))}>
              {channels.map((row) => (
                <option key={row.channel} value={row.channel}>
                  {row.channel} · {row.congestion != null ? decimal(row.congestion, 1) : unscoredRestricted(row) ? 'restricted' : 'unknown'}
                </option>
              ))}
            </select>
          </label>
          <p className="radio-analysis-readout">
            <strong>Channel {selectedRow.channel}{selectedRow.channel === currentChannel ? ', this radio’s channel' : ''}</strong>
            {' · '}{factsText(selectedRow)}
          </p>
        </>
      )}
      {undrawn > 0 && (
        <p className="radios-caveat">
          {decimal(undrawn)} {undrawn === 1 ? 'network does' : 'networks do'} not overlap this radio&apos;s channels and {undrawn === 1 ? 'is' : 'are'} not drawn; the table lists {undrawn === 1 ? 'it' : 'them'}.
        </p>
      )}
      <MeasuredUtilization value={item.utilization} />
      <div className="radio-analysis-actions">
        <Button aria-expanded={showTable} onClick={() => setShowTable((open) => !open)}>
          {showTable ? 'Hide the networks' : 'Networks as a table'}
        </Button>
      </div>
      {showTable && <NeighbourTable label={radioLabel(item)} rows={radio.latest_observations} />}
    </article>
  )
}

function signalHeight(signal: number) {
  return (Math.min(SIGNAL_TOP, Math.max(SIGNAL_BOTTOM, signal)) - SIGNAL_BOTTOM) / (SIGNAL_TOP - SIGNAL_BOTTOM) * 100
}

function slotOf(axis: StripAxis, mhz: number) {
  const index = axisSegment(axis, mhz)
  return index < 0 ? null : { left: axisAt(axis, mhz - axis.spacing / 2, index), width: axis.spacing / axis.length }
}

/** Height by signal, span by width: each network is drawn over the MHz the score counted it on. */
function NeighbourChart({ axis, band, radio, observations, selected }: {
  axis: StripAxis; band: string; radio: RadioView; observations: RadioScanBSS[]; selected?: AnalyserRow
}) {
  const current = currentOf(radio)
  const own = current ? occupiedSpan(band, current.mhz, radio.htmode) : null
  const place = (home: number, from: number, to: number) => {
    const index = axisSegment(axis, home)
    if (index < 0) return null
    const segment = axis.segments[index]
    const low = Math.max(from, segment.from)
    const high = Math.min(to, segment.to)
    return { left: axisAt(axis, low, index), width: (high - low) / axis.length }
  }
  const ownPlace = current && own ? place(current.mhz, own.from, own.to) : null
  const selectedSlot = selected ? slotOf(axis, selected.mhz) : null
  // Weakest first, so the strongest is on top where they overlap.
  const ordered = [...observations].sort((a, b) => (a.signal ?? SIGNAL_BOTTOM - 1) - (b.signal ?? SIGNAL_BOTTOM - 1))
  return (
    <div className="radio-analysis-chart" aria-hidden="true">
      {SIGNAL_GRID.map((value) => <span key={value} className="radio-analysis-grid" style={{ bottom: `${signalHeight(value)}%` }} />)}
      {ownPlace && <span className="radio-analysis-own" style={{ left: `${ownPlace.left * 100}%`, width: `${ownPlace.width * 100}%` }} />}
      {selectedSlot && <span className="radio-analysis-selected" style={{ left: `${selectedSlot.left * 100}%`, width: `${selectedSlot.width * 100}%` }} />}
      {ordered.map((row) => {
        const at = place(row.mhz, row.span_from_mhz, row.span_to_mhz)
        if (!at) return null
        return (
          <span key={`${row.bssid}/${row.mhz}`} className="radio-neighbour"
            data-signal-unknown={row.signal == null ? 'true' : undefined}
            data-estimated={!row.span_width_known || row.span_placement_estimated ? 'true' : undefined}
            style={{ left: `${at.left * 100}%`, width: `${at.width * 100}%`, height: row.signal == null ? '8%' : `${signalHeight(row.signal)}%` }}
            title={networkText(row)} />
        )
      })}
    </div>
  )
}

/** A cell's face: a whole number cut down, never rounded up, so it stays in its step of the legend (49.9 is 49, not
 *  50), and never 0 for a value above zero. The readout and the cell's tooltip give the exact value. */
function cellText(row: AnalyserRow) {
  if (row.congestion == null) return unscoredRestricted(row) ? '–' : '?'
  return row.congestion > 0 && row.congestion < 1 ? '<1' : String(Math.floor(row.congestion))
}

/** The cell's face, in its name too where the exact value does not already contain it (WCAG 2.5.3, label in name). */
function shownAs(row: AnalyserRow) {
  if (row.congestion == null) return ''
  const shown = cellText(row)
  return decimal(row.congestion, 1).includes(shown) ? '' : `; shown as ${shown}`
}

/** One cell per channel; a single tab stop, arrow keys move along it, and the readout under it says the facts. Each
 *  cell shows its facts in a tooltip on hover and on focus alike (UI-SPEC: heatmap cells get per-mark tooltips); the
 *  tooltip repeats the cell's name, so it is hidden from assistive technology. As WCAG 1.4.13 asks, it stays while
 *  the pointer is on the cell or on the tooltip (a short delay carries it across the gap), stays while its cell has
 *  focus, and Escape dismisses it. */
function HeatStrip({ axis, rows, currentChannel, label, selected, onSelect }: {
  axis: StripAxis; rows: AnalyserRow[]; currentChannel?: number; label: string
  selected?: number; onSelect: (channel: number) => void
}) {
  const refs = useRef(new Map<number, HTMLLIElement>())
  const focusNext = useRef<number | null>(null)
  // `anchor` is the cell's box when the tooltip opened; `left`/`top` are set once the tooltip has been measured.
  const [tip, setTip] = useState<{
    channel: number; anchor: { left: number; top: number; bottom: number }
    left?: number; top?: number; placement?: 'above' | 'below'
  } | null>(null)
  const tipRef = useRef<HTMLDivElement>(null)
  const hideTimer = useRef<ReturnType<typeof setTimeout> | null>(null)
  const cancelHide = () => {
    if (hideTimer.current) clearTimeout(hideTimer.current)
    hideTimer.current = null
  }
  useEffect(() => cancelHide, [])
  useEffect(() => {
    if (focusNext.current == null) return
    refs.current.get(focusNext.current)?.focus()
    focusNext.current = null
  })
  // A fixed tooltip would part from its cell when anything scrolls. One opened by focus follows its cell (focusing a
  // cell can itself scroll it into view); one opened by the pointer alone is put away. Escape dismisses it wherever
  // focus is, including when it was opened by the pointer alone.
  const openChannel = tip?.channel
  useEffect(() => {
    if (openChannel == null) return
    const onScroll = () => {
      const cell = refs.current.get(openChannel)
      if (cell && document.activeElement === cell) {
        const rect = cell.getBoundingClientRect()
        setTip({ channel: openChannel, anchor: { left: rect.left, top: rect.top, bottom: rect.bottom } })
        return
      }
      cancelHide()
      setTip(null)
    }
    const onKey = (event: KeyboardEvent) => {
      if (event.key !== 'Escape') return
      cancelHide()
      setTip(null)
    }
    window.addEventListener('scroll', onScroll, true)
    window.addEventListener('keydown', onKey)
    return () => {
      window.removeEventListener('scroll', onScroll, true)
      window.removeEventListener('keydown', onKey)
    }
  }, [openChannel])
  // Kept inside the viewport: first drawn at the left edge so it takes its natural size, measured before it is
  // painted, then placed. Below the cell when it fits there, else above it when it fits there, else on whichever
  // side has more room, held 8 px inside the edge.
  useLayoutEffect(() => {
    const el = tipRef.current
    if (!tip || tip.left != null || !el) return
    const { innerWidth, innerHeight } = window
    const [width, height] = [el.offsetWidth, el.offsetHeight]
    const below = tip.anchor.bottom + TIP_GAP
    const above = tip.anchor.top - TIP_GAP - height
    const placement = below + height <= innerHeight - 8 ? 'below'
      : above >= 8 ? 'above'
        : innerHeight - tip.anchor.bottom >= tip.anchor.top ? 'below' : 'above'
    const top = Math.max(8, Math.min(innerHeight - 8 - height, placement === 'below' ? below : above))
    const left = Math.max(8, Math.min(innerWidth - 8 - width, tip.anchor.left))
    setTip({ ...tip, left, top, placement })
  }, [tip])
  const showTip = (channel: number) => {
    cancelHide()
    const rect = refs.current.get(channel)?.getBoundingClientRect()
    if (rect) setTip({ channel, anchor: { left: rect.left, top: rect.top, bottom: rect.bottom } })
  }
  // The pointer left the cell or the tooltip: put it away after a moment, unless the pointer has reached the other
  // one by then or the cell has keyboard focus.
  const hideSoon = (channel: number) => {
    cancelHide()
    hideTimer.current = setTimeout(() => {
      hideTimer.current = null
      if (document.activeElement === refs.current.get(channel)) return
      setTip((current) => current?.channel === channel ? null : current)
    }, TIP_HIDE_DELAY_MS)
  }
  const hideNow = (channel: number) => {
    cancelHide()
    setTip((current) => current?.channel === channel ? null : current)
  }
  const move = (event: ReactKeyboardEvent<HTMLUListElement>) => {
    const index = rows.findIndex((row) => row.channel === selected)
    const next = event.key === 'ArrowRight' || event.key === 'ArrowDown' ? index + 1
      : event.key === 'ArrowLeft' || event.key === 'ArrowUp' ? index - 1
        : event.key === 'Home' ? 0 : event.key === 'End' ? rows.length - 1 : null
    if (next == null) return
    event.preventDefault()
    const row = rows[Math.max(0, Math.min(rows.length - 1, next))]
    if (!row) return
    focusNext.current = row.channel
    onSelect(row.channel)
  }
  const nameOf = (row: AnalyserRow) => `Channel ${row.channel}${row.channel === currentChannel ? ', this radio’s channel' : ''}`
  const tipRow = tip && rows.find((row) => row.channel === tip.channel)
  return (
    <>
      <ul className="radio-heat" role="listbox" aria-label={`Scan congestion by channel, ${label}`} aria-orientation="horizontal" onKeyDown={move}>
        {rows.map((row) => {
          const slot = slotOf(axis, row.mhz)
          if (!slot) return null
          const level = congestionLevel(row.congestion)
          const isSelected = row.channel === selected
          return (
            <li key={row.channel} ref={(el) => { if (el) refs.current.set(row.channel, el); else refs.current.delete(row.channel) }}
              role="option" aria-selected={isSelected} tabIndex={isSelected ? 0 : -1}
              className="radio-heat-cell" data-level={level ?? undefined}
              data-availability={row.congestion == null ? (unscoredRestricted(row) ? 'restricted' : 'unknown') : undefined}
              style={{ left: `${slot.left * 100}%`, width: `${slot.width * 100}%` }}
              aria-label={`${nameOf(row)}: ${factsText(row, '; ')}${shownAs(row)}`}
              onClick={() => onSelect(row.channel)}
              onMouseEnter={() => showTip(row.channel)}
              onMouseLeave={() => hideSoon(row.channel)}
              onFocus={() => showTip(row.channel)}
              onBlur={() => hideNow(row.channel)}>
              <span className="radio-heat-value" data-face={row.congestion != null && row.congestion > 0 ? 'number' : 'state'}>{cellText(row)}</span>
            </li>
          )
        })}
      </ul>
      {tip && tipRow && (
        <div ref={tipRef} className="radio-heat-tip" data-channel={tipRow.channel} data-placement={tip.placement} aria-hidden="true"
          style={{ left: tip.left ?? 0, top: tip.top ?? 0 }}
          onMouseEnter={cancelHide} onMouseLeave={() => hideSoon(tipRow.channel)}>
          <strong>{nameOf(tipRow)}</strong>
          <span>{factsText(tipRow)}</span>
        </div>
      )}
    </>
  )
}

export function congestionText(row: AnalyserRow) {
  if (row.notListed === 'left-out') return 'congestion unknown: not in this radio’s channel list'
  if (row.notListed === 'list-unknown') return 'congestion unknown: this radio does not report its channel list'
  if (row.congestion == null) return row.availability === 'restricted' ? 'restricted, so no congestion value' : 'congestion unknown: availability not reported'
  if (row.congestion === 0 && row.overlapping > 0) return 'scan congestion 0.0 of 100: the networks overlapping it are too weak to count'
  return `scan congestion ${decimal(row.congestion, 1)} of 100`
}

/** What the scan saw on a channel. An unscored channel with nothing overlapping says nothing, rather than "empty". */
export function rollupText(row: AnalyserRow) {
  if (row.overlapping === 0) return row.congestion != null ? 'no network seen overlapping it' : ''
  const parts = [`${decimal(row.networks)} on it, ${decimal(row.overlapping)} overlapping`]
  parts.push(row.strongest_dbm != null
    ? `strongest ${dbm(row.strongest_dbm)}${row.unknown_signal > 0 ? `, ${decimal(row.unknown_signal)} without a signal` : ''}`
    : 'signal not reported')
  const widths = row.widths.map((width) => `${withUnit(width.mhz, 'MHz')} ×${decimal(width.networks)}`)
  if (row.unknown_width > 0) widths.push(`${decimal(row.unknown_width)} width not reported`)
  parts.push(widths.join(', '))
  return parts.join(' · ')
}

function factsText(row: AnalyserRow, separator = ' · ') {
  const rollup = rollupText(row)
  return rollup ? `${congestionText(row)}${separator}${rollup}` : congestionText(row)
}

function widthText(row: RadioScanBSS) {
  const width = withUnit(row.span_width_mhz, 'MHz')
  if (!row.span_width_known) return `${width} assumed, not reported`
  if (!row.span_placement_estimated) return width
  return row.mhz < 3000 ? `${width}, side not reported` : `${width}, position estimated`
}

function networkText(row: RadioScanBSS) {
  return `${row.ssid || 'Hidden network'} (${row.bssid}): channel ${row.channel}, ${widthText(row)}, ${row.signal == null ? 'signal not reported' : dbm(row.signal)}`
}

/** The radio's own measurement of the channel it is on. A different quantity from the scan's congestion, drawn apart.
 *  The series is kept per radio, not per channel, so a sample is never labelled with a channel number: after a channel
 *  change it may describe the previous one. */
function MeasuredUtilization({ value }: { value?: AnalyserRadio['utilization'] }) {
  const fresh = value?.value != null && value.ts != null && Math.floor(Date.now() / 1000) - value.ts <= UTILIZATION_FRESH_SECONDS
  return (
    <div className="radio-analysis-utilization">
      <span className="radio-analysis-utilization-label">Utilization measured by the radio on its own channel</span>
      {value?.value != null && value.ts != null ? (
        <span className="radio-analysis-utilization-value">
          <span className="radio-analysis-meter" aria-hidden="true">
            <span style={{ width: `${Math.max(0, Math.min(100, value.value))}%` }} />
          </span>
          {percent(value.value, 0)}
          <span className={fresh && !value.refreshFailed ? 'radios-muted' : 'radios-warning'}>
            {fresh ? age(value.ts) : `Stale · ${age(value.ts)}`}{value.refreshFailed ? ' · refresh failed' : ''}
          </span>
        </span>
      ) : (
        <span className="radios-muted">{value?.refreshFailed ? 'Refresh failed' : 'Not reported in the last 15 minutes'}</span>
      )}
    </div>
  )
}

function NeighbourTable({ label, rows }: { label: string; rows: RadioScanBSS[] }) {
  const columns: Column<RadioScanBSS>[] = [
    { key: 'ssid', header: 'Network', kind: 'name',
      render: (row) => row.ssid ? row.ssid : <span className="radios-muted">Hidden network</span>, sortBy: (row) => row.ssid },
    { key: 'bssid', header: 'BSSID', kind: 'mac', render: (row) => mac(row.bssid), sortBy: (row) => row.bssid },
    { key: 'channel', header: 'Channel', kind: 'number', width: 88, render: (row) => decimal(row.channel), sortBy: (row) => row.mhz },
    { key: 'width', header: 'Width', width: 248, minWidth: 248, render: widthText, sortBy: (row) => row.span_width_mhz },
    { key: 'signal', header: 'Signal', kind: 'number', width: 128, minWidth: 128,
      render: (row) => row.signal == null ? <span className="radios-muted">Not reported</span> : dbm(row.signal),
      sortBy: (row) => row.signal ?? -Infinity },
  ]
  const ordered = [...rows].sort((a, b) => (b.signal ?? -Infinity) - (a.signal ?? -Infinity))
  return (
    <DataGrid tableLabel={`Networks seen by ${label}`} noun="networks" rows={ordered} columns={columns}
      rowKey={(row) => `${row.bssid}/${row.mhz}`} count={`${decimal(rows.length)} ${rows.length === 1 ? 'network' : 'networks'}`}
      list={{ state: 'signal', facts: ['channel', 'width'] }} listWhenCramped empty="The scan saw no networks." />
  )
}
