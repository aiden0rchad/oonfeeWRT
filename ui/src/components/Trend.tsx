import type { ReactNode } from 'react'
import { axisCeiling, seriesPaths } from '../lib/dashboardSeries'
import './Trend.css'

/** The sparkline's drawing box: 96 by 20, a hairline base at the bottom, two pixels of headroom. */
const BOX = { width: 96, top: 2, base: 19 }

/**
 * The one 96 x 20 sparkline (design direction 4.5): no axis, a zero-based scale
 * whose top is `axisCeiling` of the peak, one line per run of observed values.
 * A `null` is a sample that was not observed: it breaks the line and is never
 * drawn as zero or joined across.
 *
 * Without an observed value there is nothing to draw, so `empty` is returned
 * instead; the caller says why (an `Unknown`, usually). `label` writes the text
 * alternative from the observed range, since only the caller knows the unit.
 */
export function Trend({ values, label, empty, className }: {
  values: Array<number | null>
  label: (range: { min: number; max: number; count: number }) => string
  empty: ReactNode
  className?: string
}) {
  let min = Infinity
  let max = -Infinity
  let count = 0
  for (const value of values) {
    if (value == null) continue
    count++
    if (value < min) min = value
    if (value > max) max = value
  }
  if (count === 0) return <>{empty}</>
  const paths = seriesPaths(values, axisCeiling(max), BOX)
  return (
    <svg className={className ? `trend ${className}` : 'trend'} width={BOX.width} height="20" viewBox="0 0 96 20"
      preserveAspectRatio="none" role="img" aria-label={label({ min, max, count })}>
      <line className="trend-base" x1="0" x2={BOX.width} y1="19.5" y2="19.5" />
      {paths.lines.map((path, index) => <path key={index} className="trend-line" d={path} />)}
    </svg>
  )
}
