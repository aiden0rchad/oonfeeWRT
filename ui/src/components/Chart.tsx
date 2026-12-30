import { useEffect, useRef } from 'react'
import uPlot from 'uplot'
import 'uplot/dist/uPlot.min.css'
import type { Point } from '../lib/api'
import { axisTimes, dateTime, decimal, thinAxisTimes } from '../lib/format'

const axisFont = '12px ui-sans-serif, system-ui, sans-serif'
/** The least space between two time-axis labels, in CSS pixels. */
const LABEL_GAP = 8

export type TimeChartPoint = Pick<Point, 'ts' | 'cnt'> & {
  avg: number | null
  min: number | null
  max: number | null
}

/**
 * The stored points on the requested window's bucket grid, with a null bucket
 * wherever nothing was stored. The rollup query returns only the buckets it
 * holds, so without this a withheld or missed interval is drawn as a straight
 * line across it (see "does NOT interpolate across gaps" below).
 */
export function alignChartPoints(observed: Point[], window: readonly [number, number], resolution?: string): TimeChartPoint[] {
  const seconds = resolution === '1h' ? 60 * 60 : 5 * 60
  const [from, to] = window
  const first = Math.ceil(from / seconds) * seconds
  const end = Math.floor(to / seconds) * seconds
  const byTimestamp = new Map(observed.map((point) => [point.ts, point]))
  const aligned: TimeChartPoint[] = []
  for (let ts = first; ts < end; ts += seconds) {
    aligned.push(byTimestamp.get(ts) ?? { ts, avg: null, min: null, max: null, cnt: 0 })
  }
  return aligned
}

/**
 * The shared time chart.
 *
 * Four things it does deliberately.
 *
 * It draws the min/max band behind the average. A five-minute rollup averages
 * away exactly the spike an operator is looking for, and a line without its
 * band silently claims a smoothness the data does not have. The band is a flat
 * 12% tint of the line's own colour.
 *
 * It does NOT interpolate across gaps. A rate series produces no sample after a
 * reboot, a missed poll or a counter reset, and drawing a straight line over
 * that invents traffic that did not happen. uPlot leaves a real hole when the
 * value is null, which is why gaps are filled with null rather than dropped.
 *
 * It never uses a status colour for a series. Those are reserved (UI-SPEC §3):
 * a red line must mean "critical", not "the fourth series".
 *
 * It does not let a fitted axis pass for a zero-based one. With `floor: 'zero'`
 * the axis starts at zero (rates, loss, shares); with `floor: 'break'` it may
 * start above zero, and then a break mark is drawn at its foot and the summary
 * says where it starts.
 */
export function TimeChart({
  points,
  label,
  format,
  height = 180,
  colour = 'var(--series-1)',
  resolution,
  window,
  note,
  emptyNote,
  minSpan,
  floor,
  ceiling,
  summary,
  marks,
}: {
  points: TimeChartPoint[]
  label: string
  format: (v: number, step?: number) => string
  height?: number
  colour?: string
  resolution?: string
  /** The narrowest y-range worth drawing, in the series' own units.
   *
   *  uPlot fits the axis to the data, so a series that barely moves gets
   *  magnified until its rounding noise fills the chart: channel occupancy
   *  sitting between 63.020% and 63.030% was drawn as a dramatic climb, with
   *  three-decimal labels too wide for the gutter and clipped to "i3.030%".
   *  That is the same wrong this file already refuses for the noise floor — a
   *  convincing line made of nothing. A flat series should look flat, so give
   *  percentages a floor of about a point. */
  minSpan?: number
  /** Where the y-axis starts: 'zero' always at zero; 'break' fitted to the
   *  data, with a break mark whenever that leaves zero off the axis. Omitted,
   *  uPlot fits the axis (with `minSpan` applied). */
  floor?: 'zero' | 'break'
  /** The highest value the axis may show ("100" for a share), so headroom never prints "105%". */
  ceiling?: number
  /** The requested [from, to] in unix seconds. */
  window?: [number, number]
  /** What this series measures, when two charts of the same quantity from
   *  different sources sit next to each other and the title cannot say it
   *  without becoming a sentence. Rendered with the resolution rather than in
   *  the title row, which is a flex row whose buttons a sentence squeezes. */
  note?: string
  /** What to say when there is nothing to draw.
   *
   *  The default explains the ordinary case — a series that is recorded on
   *  every poll and has not had five minutes yet. It is WRONG for a series
   *  collected only in the focused tier, where waiting is precisely the thing
   *  that does not help: the operator would close the panel to wait, and
   *  closing it is what stops the collection. Any chart whose series is not
   *  written on every baseline poll has to say so itself. */
  emptyNote?: string
  /** The text alternative while there is something to draw, for a series
   *  that is not a min/max/average rollup (the default summary speaks of
   *  buckets, averages and ranges). */
  summary?: string
  /** Moments to mark along the top of the plot (Unix seconds), each a small downward triangle in the text colour,
   *  never a status colour: an event such as a link change seen between two reads. The caller says what they mean in
   *  `note` and `summary`, since a mark has no words of its own. */
  marks?: number[]
}) {
  const host = useRef<HTMLDivElement>(null)
  const plot = useRef<uPlot | null>(null)

  useEffect(() => {
    if (!host.current) return
    const el = host.current

    const css = (name: string) =>
      getComputedStyle(document.documentElement)
        .getPropertyValue(name.replace('var(', '').replace(')', ''))
        .trim() || name

    const stroke = colour.startsWith('var(') ? css(colour) : colour
    const ink = css('--text-secondary')
    const grid = css('--border')

    const xs = points.map((p) => p.ts)
    const avg = points.map((p) => p.avg)
    const lo = points.map((p) => p.min)
    const hi = points.map((p) => p.max)
    // Connected observations read as a trend, not a cloud of overlapping dots.
    // An isolated observation still needs a marker: no line can represent it.
    const isolated = avg.flatMap((value, index) =>
      value != null && avg[index - 1] == null && avg[index + 1] == null ? [index] : [],
    )

    // The rightmost tick label of the latest layout pass. uPlot computes the axis values before the padding on each
    // pass, so the padding below sizes itself from the label actually drawn there.
    let edgeLabel: string | null = null
    const opts: uPlot.Options = {
      width: el.clientWidth || 600,
      height,
      // The right padding is half the widest line of the rightmost tick's label (its time and, when it starts a new
      // day or falls in another year, its date), as if that tick sat on the edge: the label is then never cropped,
      // wherever the tick falls. Before the first pass has labels, the edge's own label stands in. Measured in CSS
      // pixels with the axis font, as the y axis does.
      padding: [8, (u) => {
        const fallback = window?.[1] ?? xs[xs.length - 1]
        const label = edgeLabel ?? (fallback == null ? null : axisTimes([fallback])[0])
        if (label == null) return 20
        u.ctx.save()
        u.ctx.font = axisFont
        const widest = Math.max(0, ...label.split('\n').map((line) => u.ctx.measureText(line).width))
        u.ctx.restore()
        return Math.max(20, Math.ceil(widest / 2) + 2)
      }, 0, 0],
      cursor: { y: false, points: { size: 5 } },
      legend: { show: false },
      // The x range is the window that was ASKED for, not the extent of the
      // data that came back. Letting uPlot infer it from the points makes a
      // single sample produce a degenerate range — it renders year labels for
      // data from this afternoon — and, worse, silently rescales so a series
      // with two hours of history looks identical to one with two weeks.
      scales: {
        x: { time: true, range: window ? () => window : undefined },
        y: floor || minSpan
          ? { range: (_u, dMin, dMax) => yRange(dMin, dMax, { floor, minSpan, ceiling }) }
          : {},
      },
      axes: [
        {
          stroke: ink,
          grid: { show: false },
          ticks: { stroke: grid },
          font: axisFont,
          // A label that would run into the one before it is left off (uPlot spaces the ticks by an estimate, and
          // "28 Dec 2026" is wider than it allows on a narrow chart), measured with the axis font like the gutters.
          values: (u, ticks) => {
            u.ctx.save()
            u.ctx.font = axisFont
            let right = -Infinity
            const labels = thinAxisTimes(ticks, (tick, label) => {
              const half = Math.max(...label.split('\n').map((line) => u.ctx.measureText(line).width)) / 2
              const x = u.valToPos(tick, 'x')
              if (x - half < right + LABEL_GAP) return false
              right = x + half
              return true
            })
            u.ctx.restore()
            edgeLabel = labels.filter((label) => label !== '').at(-1) ?? null
            return labels
          },
        },
        {
          stroke: ink,
          grid: { stroke: grid, width: 1 },
          ticks: { stroke: grid, size: 10 },
          gap: 5,
          font: axisFont,
          size: (u, values) => {
            if (!values) return 58 // Initial layout runs before tick labels exist.
            // uPlot's axis size includes the ticks and gap. Measure the actual
            // labels in CSS pixels, independent of the canvas's pixel ratio,
            // then reserve another 4px so glyph edges cannot touch the crop.
            u.ctx.save()
            u.ctx.font = axisFont
            const width = Math.max(0, ...values.map((value) => value == null ? 0 : u.ctx.measureText(value).width))
            u.ctx.restore()
            return Math.max(58, Math.ceil(width) + 10 + 5 + 4)
          },
          values: (_u, vals) => axisLabels(vals, format),
        },
      ],
      series: [
        { value: (_u, v) => (v == null ? '' : dateTime(v, { seconds: true })) },
        // The band, drawn first so the average sits on top of it.
        { stroke: 'transparent', fill: hexWithAlpha(stroke, BAND_ALPHA), points: { show: false } },
        { stroke: 'transparent', fill: 'transparent', points: { show: false } },
        {
          label,
          stroke,
          width: 2,
          spanGaps: false,
          // 7 px: a lone hour near the edge of a mostly empty plot must still be seen.
          points: { show: false, filter: isolated.length ? isolated : null, size: 7, width: 0, fill: stroke },
          value: (_u, v) => (v == null ? 'no data' : format(v)),
        },
      ],
      bands: [{ series: [1, 2], fill: hexWithAlpha(stroke, BAND_ALPHA) }],
      hooks: floor === 'break' || marks?.length ? {
        draw: [(u) => {
          if (floor === 'break') drawAxisBreak(u, ink)
          if (marks?.length) drawMarks(u, marks, css('--text-primary'))
        }],
      } : undefined,
    }

    plot.current = new uPlot(opts, [xs, hi, lo, avg], el)
    const ro = new ResizeObserver(() => {
      plot.current?.setSize({ width: el.clientWidth, height })
    })
    ro.observe(el)
    return () => {
      ro.disconnect()
      plot.current?.destroy()
      plot.current = null
    }
  }, [points, label, format, height, colour, window, minSpan, floor, ceiling, marks])

  const observed = points.filter((point): point is TimeChartPoint & {
    avg: number
    min: number
    max: number
  } => point.avg != null && point.min != null && point.max != null)

  // Below the chart in BOTH states, deliberately. The note is what tells two
  // charts of the same quantity apart, and an empty one is exactly when that
  // matters most — "why is this one blank and the one above it not?" is a
  // question only the note answers.
  const footnote = (resolution || note) && (
    <div style={{ fontSize: 'var(--text-xs)', color: 'var(--text-muted)', marginTop: 4 }}>
      {note}
      {note && resolution && observed.length > 0 && ' · '}
      {resolution && observed.length > 0 && (
        <>
          {resolution === '1h' ? 'hourly' : '5-minute'} rollup · shaded band is
          min/max within each bucket
        </>
      )}
    </div>
  )

  let axisNote = ''
  if (floor === 'break' && observed.length > 0) {
    const [start] = yRange(Math.min(...observed.map((point) => point.min)), Math.max(...observed.map((point) => point.max)), { floor, minSpan, ceiling })
    if (start > 0) axisNote = ` The axis starts at ${format(start)}, not zero.`
  }
  const chartSummary = observed.length > 0 && summary ? summary : observed.length > 0
    ? `${label}: ${decimal(observed.length)} observed rollup bucket${observed.length === 1 ? '' : 's'} from ${dateTime(observed[0].ts, { seconds: true })} to ${dateTime(observed.at(-1)!.ts, { seconds: true })}. Latest average ${format(observed.at(-1)!.avg)}; observed range ${format(Math.min(...observed.map((point) => point.min)))} to ${format(Math.max(...observed.map((point) => point.max)))}.${axisNote}`
    : `${label}: ${emptyNote ?? 'No data yet — telemetry is written every five minutes'}.`

  if (observed.length === 0) {
    return (
      <div>
        <div
          role="img"
          aria-label={chartSummary}
          style={{
            height,
            display: 'grid',
            placeItems: 'center',
            color: 'var(--text-muted)',
            fontSize: 'var(--text-xs)',
            border: '1px dashed var(--border)',
            borderRadius: 6,
            padding: '0 12px',
            textAlign: 'center',
          }}
        >
          {emptyNote ?? 'No data yet — telemetry is written every five minutes'}
        </div>
        {footnote}
      </div>
    )
  }

  return (
    <div>
      <div ref={host} role="img" aria-label={chartSummary} />
      {footnote}
    </div>
  )
}

function hexWithAlpha(hex: string, alpha: number): string {
  const m = hex.trim().match(/^#([0-9a-f]{6})$/i)
  if (!m) return hex
  const n = parseInt(m[1], 16)
  return `rgba(${(n >> 16) & 255}, ${(n >> 8) & 255}, ${n & 255}, ${alpha})`
}

const BAND_ALPHA = 0.12

/**
 * The y-range for an axis floor.
 *
 * 'zero' starts at zero and leaves a tenth of headroom over the highest value
 * (at least `minSpan`), capped at `ceiling`. 'break' fits the data with a fifth
 * of its span as margin, but starts at zero after all when the fitted floor
 * would sit in the lower half of the axis: there the break would save little
 * room and cost a mark. Without a floor, `minSpan` widens a flat series.
 */
export function yRange(
  dMin: number,
  dMax: number,
  { floor, minSpan = 0, ceiling }: { floor?: 'zero' | 'break'; minSpan?: number; ceiling?: number },
): [number, number] {
  if (!Number.isFinite(dMin) || !Number.isFinite(dMax)) return [0, Math.max(1, minSpan)]
  if (floor === 'zero') {
    const top = Math.max(dMax, minSpan)
    const high = top > 0 ? top * 1.1 : 1
    return [0, ceiling != null && dMax <= ceiling ? Math.min(high, ceiling) : high]
  }
  if (floor === 'break') {
    const span = Math.max(dMax - dMin, minSpan, Math.abs(dMax) * 0.1, Number.EPSILON)
    const low = dMin - span * 0.2
    const high = dMax + span * 0.2
    // Readings below zero (a temperature) keep their signed range; only an all-positive or zero series snaps to zero.
    if (dMin < 0) return [low, Math.max(high, low + minSpan)]
    return low <= high / 2 ? [0, high] : [low, high]
  }
  return widenTo(dMin, dMax, minSpan)
}

/**
 * The axis-break mark: a short stub of the y-axis at the foot of the plot,
 * crossed by two parallel slashes, drawn only while the scale starts above zero.
 */
function drawAxisBreak(u: uPlot, ink: string) {
  const low = u.scales.y.min
  if (low == null || !(low > 0)) return
  const r = uPlot.pxRatio
  const x = u.bbox.left
  const y = u.bbox.top + u.bbox.height
  const ctx = u.ctx
  ctx.save()
  ctx.strokeStyle = ink
  ctx.lineWidth = 1.5 * r
  ctx.lineCap = 'round'
  ctx.beginPath()
  ctx.moveTo(x, y)
  ctx.lineTo(x, y - 4 * r)
  ctx.moveTo(x, y - 11 * r)
  ctx.lineTo(x, y - 22 * r)
  ctx.moveTo(x - 5 * r, y - 4 * r)
  ctx.lineTo(x + 5 * r, y - 8 * r)
  ctx.moveTo(x - 5 * r, y - 7 * r)
  ctx.lineTo(x + 5 * r, y - 11 * r)
  ctx.stroke()
  ctx.restore()
}

/**
 * A downward triangle along the top of the plot at each mark inside the x range. Marks whose triangles or counts
 * would touch are drawn as one triangle at their middle with their count beside it, and a line along the top over the
 * stretch they span.
 */
function drawMarks(u: uPlot, marks: number[], ink: string) {
  const r = uPlot.pxRatio
  const top = u.bbox.top
  const left = u.bbox.left
  const right = u.bbox.left + u.bbox.width
  const xs = marks.map((mark) => Math.round(u.valToPos(mark, 'x', true))).filter((x) => x >= left && x <= right).sort((a, b) => a - b)
  const ctx = u.ctx
  ctx.save()
  ctx.fillStyle = ink
  ctx.font = `${11 * r}px system-ui, sans-serif`
  ctx.textBaseline = 'top'
  const half = 4 * r
  const gap = 6 * r
  // A group is drawn at its middle with its count beside it, on the side the plot has room for. Its extent is
  // measured after that placement; two groups whose extents touch are merged and placed again, until none do, so a
  // count flipped to the left near the edge can never sit on its neighbour.
  type Group = { first: number, last: number, n: number, x: number, left: boolean, from: number, to: number }
  const place = (first: number, last: number, n: number): Group => {
    const x = Math.round((first + last) / 2)
    // The count and the space before it; it goes to the left only when it would run past the plot's right edge.
    const width = n > 1 ? gap + ctx.measureText(String(n)).width : 0
    const left = x + width > right
    return { first, last, n, x, left, from: left ? x - Math.max(width, half) : x - half, to: left ? x + half : x + Math.max(width, half) }
  }
  let groups = xs.map((x) => place(x, x, 1))
  for (let merged = true; merged;) {
    merged = false
    const next: Group[] = []
    for (const g of groups) {
      const prev = next.at(-1)
      if (prev && g.from - prev.to < 2 * r) {
        next[next.length - 1] = place(prev.first, g.last, prev.n + g.n)
        merged = true
      } else next.push(g)
    }
    groups = next
  }
  for (const g of groups) {
    // A group wider than one triangle also gets a line along the top from its first mark to its last, so its one
    // triangle reads as the changes in that stretch rather than one moment at its middle.
    if (g.last - g.first > 2 * half) {
      ctx.fillRect(g.first, top, g.last - g.first, Math.max(1, Math.round(1.5 * r)))
    }
    ctx.beginPath()
    ctx.moveTo(g.x - half, top)
    ctx.lineTo(g.x + half, top)
    ctx.lineTo(g.x, top + 6 * r)
    ctx.closePath()
    ctx.fill()
    if (g.n > 1) {
      ctx.textAlign = g.left ? 'right' : 'left'
      ctx.fillText(String(g.n), g.left ? g.x - gap : g.x + gap, top)
    }
  }
  ctx.restore()
}

/**
 * Widen a data range to at least `min`, keeping it centred.
 *
 * Clamped at zero on the low side, because every series this is used for is a
 * percentage or a rate and a negative floor would draw axis room for values
 * that cannot occur.
 */
export function widenTo(
  dMin: number,
  dMax: number,
  min: number,
): [number, number] {
  const span = dMax - dMin
  if (!(min > 0) || span >= min) return [dMin, dMax]
  const pad = (min - span) / 2
  const lo = dMin - pad
  return lo < 0 ? [0, Math.max(min, dMax)] : [lo, dMax + pad]
}

/**
 * Label a y-axis's ticks, telling the formatter how far apart they are.
 *
 * Precision has to come from the SPACING between ticks, not from how big the
 * numbers are. Exported and named rather than left inline in the uPlot options,
 * because the property worth testing is this composition — that neighbouring
 * ticks come out as different strings — and a closure inside a chart config
 * cannot be reached by a test. The formatter alone passing its own tests proved
 * nothing about whether the axis ever handed it a step; it did not, and no test
 * noticed.
 *
 * What is still NOT covered, stated rather than implied: the single call site
 * in the uPlot options. Inlining `vals.map(v => format(v))` there again would
 * restore the bug and break no test, because that options object needs a real
 * canvas to reach. One line, and it is this one — treat it as load-bearing.
 */
export function axisLabels(
  vals: number[],
  format: (v: number, step?: number) => string,
): string[] {
  const step = vals.length > 1 ? Math.abs(vals[1] - vals[0]) : 0
  return vals.map((v) => format(v, step))
}
