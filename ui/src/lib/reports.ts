import type { Point, Series } from './api'
import { latency, percent, rateFromBytes, withUnit } from './format'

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
