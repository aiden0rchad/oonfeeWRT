import type { DashboardMetric, DashboardWAN } from './api'
import { validWANValue } from './dashboardFacts'

/**
 * Geometry for the dashboard's charts. Pure, so the rules are testable without
 * a browser: a sample that was not observed is null, is never drawn as zero
 * and is never joined across; every scale starts at zero.
 */

/** The most intervals one chart draws; a longer window keeps its newest ones. */
const MAX_SLOTS = 576

/** A round number at or above the peak, at least 10% above it: the top of a zero-based axis. */
export function axisCeiling(peak: number): number {
  if (!Number.isFinite(peak) || peak <= 0) return 1
  const target = peak * 1.1
  const magnitude = 10 ** Math.floor(Math.log10(target))
  const normalized = target / magnitude
  const factor = [1, 1.25, 1.5, 2, 2.5, 3, 4, 5, 7.5, 10].find((candidate) => candidate >= normalized) ?? 10
  return factor * magnitude
}

/**
 * The start time (epoch ms) of every interval the charts cover: the payload's
 * window in steps of its bucket, extended to hold any sample stamped at the
 * window's end. Without a usable window the samples' own timestamps are used,
 * so nothing is invented between them.
 */
export function slotTimes(
  wan: Pick<DashboardWAN, 'from' | 'to' | 'bucket_ms'> | null | undefined,
  metrics: Array<DashboardMetric | undefined>,
): number[] {
  const stamps = metrics.flatMap((metric) => (metric?.points ?? []).map((point) => point.ts))
    .filter((ts) => Number.isFinite(ts))
  const from = wan?.from ?? 0
  const to = wan?.to ?? 0
  const bucket = wan?.bucket_ms ?? 0
  if (!(bucket > 0) || !(to > from)) return [...new Set(stamps)].sort((left, right) => left - right)
  const span = Math.round((to - from) / bucket)
  const stamped = stamps.map((ts) => Math.round((ts - from) / bucket)).filter((index) => index <= span)
  const last = Math.max(span - 1, ...stamped)
  const count = Math.min(MAX_SLOTS, last + 1)
  return Array.from({ length: count }, (_, index) => from + (last + 1 - count + index) * bucket)
}

/** One value per interval: the metric's valid sample there, or null when it was not observed. */
export function slotValues(times: number[], metric: DashboardMetric | undefined, bucket = 0): Array<number | null> {
  const kind = metric?.kind ?? ''
  const origin = times[0] ?? 0
  const index = new Map(times.map((time, position) => [bucket > 0 ? Math.round((time - origin) / bucket) : time, position]))
  const values: Array<number | null> = times.map(() => null)
  for (const point of metric?.points ?? []) {
    const position = index.get(bucket > 0 ? Math.round((point.ts - origin) / bucket) : point.ts)
    if (position !== undefined && validWANValue(kind, point.value)) values[position] = point.value
  }
  return values
}

/** Index ranges [from, to] of consecutive observed values. */
export function observedRuns(values: Array<number | null>): Array<[number, number]> {
  const found: Array<[number, number]> = []
  let from = -1
  values.forEach((value, index) => {
    if (value != null) {
      if (from < 0) from = index
    } else if (from >= 0) {
      found.push([from, index - 1])
      from = -1
    }
  })
  if (from >= 0) found.push([from, values.length - 1])
  return found
}

const coordinate = (value: number) => String(Math.round(value * 100) / 100)

/**
 * SVG paths for one series on a zero-based scale: one line (and one closed
 * area) per run of observed values. A lone observed interval is drawn across
 * its own width. Unobserved intervals draw nothing.
 */
export function seriesPaths(
  values: Array<number | null>,
  ceiling: number,
  box: { width: number; top: number; base: number },
): { lines: string[]; areas: string[] } {
  const slot = values.length > 0 ? box.width / values.length : 0
  const x = (index: number) => (index + 0.5) * slot
  const y = (index: number) => box.base - (Math.min(values[index] as number, ceiling) / ceiling) * (box.base - box.top)
  const lines: string[] = []
  const areas: string[] = []
  for (const [from, to] of observedRuns(values)) {
    if (from === to) {
      const level = coordinate(y(from))
      const left = coordinate(x(from) - slot / 2)
      const right = coordinate(x(from) + slot / 2)
      lines.push(`M${left} ${level} H${right}`)
      areas.push(`M${left} ${box.base} V${level} H${right} V${box.base} Z`)
      continue
    }
    const steps: string[] = []
    for (let index = from; index <= to; index++) steps.push(`${coordinate(x(index))} ${coordinate(y(index))}`)
    lines.push(`M${steps.join(' L')}`)
    areas.push(`M${coordinate(x(from))} ${box.base} L${steps.join(' L')} L${coordinate(x(to))} ${box.base} Z`)
  }
  return { lines, areas }
}

export type ReachCell = 'reply' | 'no-reply' | 'none'

/** The reachability timeline: a reply, no reply, or no measurement in each interval. */
export function reachCells(values: Array<number | null>): ReachCell[] {
  return values.map((value) => (value == null ? 'none' : value > 0 ? 'reply' : 'no-reply'))
}
