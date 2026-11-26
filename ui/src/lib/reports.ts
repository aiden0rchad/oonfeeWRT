import type { Point, ReportFigure, RouterReport, Series } from './api'
import { decimal, latency, percent, rateFromBytes, withUnit } from './format'

export interface ReportMetric {
  id: 'site_wan_up' | 'site_wan_latency_ms' | 'site_wan_loss_pct' | 'iface_rx_bps' | 'iface_tx_bps'
  label: string
  /** The unit of the CSV value column. */
  unit: string
  bounds: readonly [number, number]
  /** What the table shows for an average. */
  format: (n: number) => string
  /** An absolute change in the same units (percentage points for the two percentages). */
  difference: (n: number) => string
  /** The value rounded as `format` displays it, where that precision is fixed. */
  round?: (n: number) => number
  /** Stored value × scale = the CSV value. */
  scale: number
  /** Read from the gateway's verified WAN interface series, so absent without one. */
  traffic: boolean
}

const points = (scale: number, decimals = 2) => (n: number) => withUnit(n * scale, 'pp', decimals)

/** The five rows of a report, in order. Rates print in bits per second, as everywhere else. */
export const reportMetrics: readonly ReportMetric[] = [
  { id: 'site_wan_up', label: 'Observed reachability', unit: '%', bounds: [0, 1], format: (n) => percent(n * 100, 2), round: (n) => Math.round(n * 10000) / 10000, difference: points(100), scale: 100, traffic: false },
  { id: 'site_wan_latency_ms', label: 'Average latency', unit: 'ms', bounds: [0, Number.MAX_VALUE], format: latency, round: (n) => Math.abs(n) >= 99.95 ? Math.round(n) : Math.round(n * 10) / 10, difference: latency, scale: 1, traffic: false },
  { id: 'site_wan_loss_pct', label: 'Average packet loss', unit: '%', bounds: [0, 100], format: (n) => percent(n, 1), round: (n) => Math.round(n * 10) / 10, difference: points(1, 1), scale: 1, traffic: false },
  { id: 'iface_rx_bps', label: 'Average download', unit: 'B/s', bounds: [0, Number.MAX_VALUE], format: rateFromBytes, difference: rateFromBytes, scale: 1, traffic: true },
  { id: 'iface_tx_bps', label: 'Average upload', unit: 'B/s', bounds: [0, Number.MAX_VALUE], format: rateFromBytes, difference: rateFromBytes, scale: 1, traffic: true },
]

/**
 * The Change cell. "No change" is decided on what the reader sees: equal
 * displayed averages, whatever the raw difference, so the table never shows
 * "+0 bps" beside two identical readings.
 */
export function describeChange(metric: Pick<ReportMetric, 'format' | 'difference' | 'round'>, current: number | null | undefined, previous: number | null | undefined): string {
  if (current == null) return '—'
  if (previous == null) return 'No prior observations'
  if (metric.format(current) === metric.format(previous)) return 'No change'
  // Subtract the readings as displayed, so a rounding boundary ("0.1%" vs "0.0%") is not lost.
  const delta = metric.round ? metric.round(current) - metric.round(previous) : current - previous
  const shown = metric.difference(Math.abs(delta))
  // A difference that rounds to zero ("0.00 pp") is no change to the reader either.
  if (!/[1-9]/.test(shown)) return 'No change'
  return `${delta > 0 ? '+' : '−'}${shown}`
}

export interface ReportSummary {
  points: Point[]
  expected: number
  observed: number
  samples: number
  average: number | null
  peak: number | null
  coverage: number
  /** The length of one counted interval, the series' resolution. */
  intervalSeconds: number
}

/** Only complete, aligned, valid buckets contribute. Coverage is time-bucket
 * coverage; it is deliberately not a claim that every poll succeeded. */
export function summarizeSeries(series: Series, from: number, to: number, bounds: readonly [number, number]): ReportSummary {
  const step = series.resolution === '1h' ? 3600 : 300
  const start = Math.ceil(from / step) * step
  const end = Math.floor(to / step) * step
  const unique = new Map<number, Point>()
  for (const point of series.points ?? []) {
    if (!Number.isSafeInteger(point.ts) || point.ts % step !== 0 || point.ts < start || point.ts + step > end ||
        !Number.isSafeInteger(point.cnt) || point.cnt <= 0 ||
        ![point.avg, point.min, point.max].every(Number.isFinite) ||
        point.min > point.avg || point.avg > point.max || point.min < bounds[0] || point.max > bounds[1]) continue
    unique.set(point.ts, point)
  }
  const points = [...unique.values()].sort((a, b) => a.ts - b.ts)
  const expected = Math.max(0, (end - start) / step)
  const samples = points.reduce((sum, point) => sum + point.cnt, 0)
  return {
    points, expected, observed: points.length, samples,
    average: samples ? points.reduce((sum, point) => sum + point.avg * (point.cnt / samples), 0) : null,
    peak: points.length ? Math.max(...points.map((point) => point.max)) : null,
    coverage: expected ? points.length / expected : 0,
    intervalSeconds: step,
  }
}

export function reportCSV(rows: Array<Array<string | number | null>>) {
  return rows.map((row) => row.map((value) => {
    let text = value == null ? '' : String(value)
    // Quoting alone does not prevent spreadsheet formula interpretation.
    if (typeof value === 'string' && /^[\s]*[=+@-]/.test(text)) text = `'${text}`
    return `"${text.replaceAll('"', '""')}"`
  }).join(',')).join('\r\n') + '\r\n'
}

/** One figure of one router in the router report: what the table draws and what the CSV writes. */
export interface RouterFigureRow {
  id: string
  deviceID: number
  router: string
  label: string
  /** The unit of the CSV value column. */
  unit: string
  interfaceKey: string
  /** The CSV value, in `unit`; null when nothing was observed. */
  value: number | null
  /** How the value was aggregated over the period, as the CSV states it. */
  aggregation: string
  shown: string
  /** The supporting fact, or why there is no value. */
  detail: string
  /** The period's peak, formatted, when the detail is that peak. */
  peak: string | null
  observed: number
  expected: number
  /** The length of one counted interval: five minutes for availability, the report's resolution otherwise. */
  intervalSeconds: number
  samples: number
}

export const SAMPLE_WEIGHTED = 'sample-weighted mean'
export const WINDOW_MEAN = 'mean of the answered share of each polled 5-minute window'

/** "5 min", "1 h": the length of a coverage interval. */
export function intervalLength(seconds: number): string {
  return seconds % 3600 === 0 ? withUnit(seconds / 3600, 'h') : withUnit(seconds / 60, 'min')
}

const roundTrip = (ms: number) => withUnit(ms, 'ms', ms >= 99.95 ? 0 : 1)

/** An answered share as a percentage to two places, never rounded onto 100 % or 0 % when a poll went the
 *  other way: 100 % is reserved for every poll answered, 0 % for none. */
export function availabilityShown(share: number): string {
  const pct = share * 100
  if (share < 1 && pct >= 99.995) return '>99.99%'
  if (share > 0 && pct < 0.005) return '<0.01%'
  return percent(pct, 2)
}

/** Every figure beside its own coverage, in a fixed order per router. Availability and the poll round trip
 *  count only from the start of poll history; memory and traffic from the period's start. A figure with no
 *  value says which of three reasons applies: nothing recorded on this controller yet, no interval of the
 *  period eligible (before adoption or recording), or eligible intervals with nothing stored. */
export function routerFigureRows(report: RouterReport): RouterFigureRow[] {
  const rows: RouterFigureRow[] = []
  const missing = (poll: boolean, expected: number): [string, string] => {
    if (poll && report.history_start == null) return ['No history yet', 'Recorded from this controller’s first poll after the upgrade that added it']
    if (!expected) return ['No eligible intervals', poll ? 'The period ends before this router was adopted or recording began' : 'The period ends before this router was adopted']
    return ['No samples in this period', 'No usable readings for this figure in the period']
  }
  for (const router of report.routers) {
    const base = { deviceID: router.device_id, router: router.name, interfaceKey: '' }
    const a = router.availability
    const [aShown, aWhy] = a.value == null ? missing(true, a.expected) : [availabilityShown(a.value), '']
    rows.push({ ...base, id: `${router.device_id}:availability`, label: 'Availability', unit: '%', aggregation: WINDOW_MEAN,
      value: a.value == null ? null : a.value * 100, shown: aShown,
      detail: a.value == null ? aWhy : `${decimal(a.answered)} / ${decimal(a.polls)} polls answered` +
        (a.silent ? ` · ${decimal(a.silent)} ${a.silent === 1 ? 'window' : 'windows'} without replies` : ''),
      observed: a.observed, expected: a.expected, intervalSeconds: a.interval_seconds, samples: a.polls, peak: null })
    const figure = (id: string, label: string, unit: string, f: ReportFigure, format: (n: number) => string, poll: boolean, interfaceKey = '') => {
      const [shown, why] = f.average == null ? missing(poll, f.expected) : [format(f.average), '']
      const peak = f.average == null || f.peak == null ? null : format(f.peak)
      rows.push({ ...base, id: `${router.device_id}:${id}`, label, unit, interfaceKey, aggregation: SAMPLE_WEIGHTED, value: f.average,
        shown, detail: f.average == null ? why : peak == null ? '—' : `Peak ${peak}`, peak,
        observed: f.observed, expected: f.expected, intervalSeconds: f.interval_seconds, samples: f.samples })
    }
    figure('round-trip', 'Poll round trip', 'ms', router.poll_round_trip_ms, roundTrip, true)
    figure('memory', 'Memory in use', '%', router.memory_pct, (n) => percent(n, 0), false)
    if (router.cpu_pct) figure('cpu', 'CPU in use', '%', router.cpu_pct, (n) => percent(n, 0), false)
    for (const iface of router.interfaces) {
      figure(`rx:${iface.key}`, `Receive on ${iface.key}`, 'B/s', iface.rx_bps, rateFromBytes, false, iface.key)
      figure(`tx:${iface.key}`, `Send on ${iface.key}`, 'B/s', iface.tx_bps, rateFromBytes, false, iface.key)
    }
  }
  return rows
}
