import type { DashboardMetric } from '../../lib/api'
import { validWANValue } from '../../lib/dashboardFacts'
import { decimal, rate } from '../../lib/format'
import { wanTrendCeiling } from '../Dashboard'

const WIDTH = 240
const TOP = 2
const BASE = 30

const num = (value: number) => String(Math.round(value * 100) / 100)

/** Index ranges [from, to] of consecutive entries that share `flags[i] === wanted`. */
function runs(flags: boolean[], wanted: boolean): Array<[number, number]> {
  const found: Array<[number, number]> = []
  let from = -1
  flags.forEach((flag, index) => {
    if (flag === wanted) {
      if (from < 0) from = index
    } else if (from >= 0) {
      found.push([from, index - 1])
      from = -1
    }
  })
  if (from >= 0) found.push([from, flags.length - 1])
  return found
}

/** True when the metric has at least one usable sample to draw. */
export function hasObservedSamples(metric: DashboardMetric | undefined): boolean {
  return (metric?.points ?? []).some((point) => validWANValue(metric?.kind ?? '', point.value))
}

/**
 * A compact zero-based trend for one WAN direction. Runs of valid samples are
 * joined; null or invalid samples are never joined across and never drawn as
 * zero — they show as a dashed gap on the baseline.
 */
export function CleanSparkline({ label, metric }: { label: string; metric: DashboardMetric | undefined }) {
  const points = metric?.points ?? []
  const kind = metric?.kind ?? ''
  const valid = points.map((point) => validWANValue(kind, point.value))
  const observed = points.flatMap((point) => validWANValue(kind, point.value) ? [point.value] : [])
  if (!metric || observed.length === 0) {
    return <p className="clean-spark-empty">No samples in the past 6 hours</p>
  }

  const missing = points.length - observed.length
  const ceiling = wanTrendCeiling(kind, observed)
  const slot = WIDTH / points.length
  const cx = (index: number) => (index + 0.5) * slot
  const y = (index: number) => BASE - ((points[index].value as number) / ceiling) * (BASE - TOP)

  return (
    <svg
      className="clean-spark"
      viewBox={`0 0 ${WIDTH} 32`}
      preserveAspectRatio="none"
      role="img"
      aria-label={`${label}, past six hours in five-minute averages: ${decimal(observed.length)} available and ${decimal(missing)} unavailable samples; zero-based scale to ${rate(ceiling, metric.unit)}`}
    >
      <line className="clean-spark-baseline" x1={0} x2={WIDTH} y1={BASE} y2={BASE} />
      {runs(valid, true).map(([from, to]) => {
        let area: string
        let line: string
        if (from === to) {
          const level = num(y(from))
          const left = num(cx(from) - slot / 2)
          const right = num(cx(from) + slot / 2)
          area = `M${left} ${BASE} V${level} H${right} V${BASE} Z`
          line = `M${left} ${level} H${right}`
        } else {
          const path: string[] = []
          for (let index = from; index <= to; index++) path.push(`L${num(cx(index))} ${num(y(index))}`)
          line = `M${path.join(' ').slice(1)}`
          area = `M${num(cx(from))} ${BASE} ${path.join(' ')} L${num(cx(to))} ${BASE} Z`
        }
        return (
          <g key={`v${from}`}>
            <path className="clean-spark-area" d={area} />
            <path className="clean-spark-line" d={line} />
          </g>
        )
      })}
      {runs(valid, false).map(([from, to]) => (
        <line
          key={`g${from}`}
          className="clean-spark-gap"
          x1={num(from * slot)}
          x2={num((to + 1) * slot)}
          y1={BASE}
          y2={BASE}
        />
      ))}
    </svg>
  )
}
