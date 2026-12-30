import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import type { RefObject } from 'react'
import { api } from '../lib/api'
import type { ContractedPlan, SpeedTestCollection, SpeedTestJob } from '../lib/api'
import { Button } from '../components/ui'
import { Quantity } from '../components/Quantity'
import { axisCeiling } from '../lib/dashboardSeries'
import { dateTimeMs, latency } from '../lib/format'
import {
  comparesWithPlan, contractedFor, jobTime, mbps, measuredFor, notComparedReason, planComparison, planRate,
  SPEED_CAVEAT, SPEED_HISTORY_ANCHOR, SPEED_VANTAGE, sourceLabel, sourceOf, sourcesOf, validRate, vantageOf,
} from '../lib/speedtest'
import type { SpeedSource } from '../lib/speedtest'
import { SpeedSourcePicker } from '../components/SpeedSourcePicker'
import { StateLine } from './InsightsState'

type Direction = 'download' | 'upload'

/** Rows shown before "Show all": enough for a month of daily tests. */
const FIRST_ROWS = 30

/** Reader input that ends keeping a landed heading at the top. */
const RELEASE_EVENTS = ['wheel', 'touchstart', 'keydown', 'pointerdown'] as const

/**
 * Every retained controller speed test (the controller keeps the newest 500,
 * D21), read against the contracted plan.
 *
 * Each test is compared with the plan that was in force when it ran, so a
 * later plan change does not rewrite old comparisons. Tests are drawn as
 * separate dots and never joined: they run when someone presses Run, days or
 * weeks apart, and a line between two of them would claim a measurement that
 * was never made. Failed and cancelled attempts are listed, never charted,
 * and never compared with the plan, even when they measured one direction.
 *
 * Each provider and server is its own source (Phase 23): the charts show one
 * source at a time, the newest completed test's unless the reader picks
 * another, so results measured against different servers are never drawn as
 * one series. The table lists every result with its source.
 */
export function SpeedHistory({ revision }: { revision: number }) {
  const [collection, setCollection] = useState<SpeedTestCollection | null>(null)
  const [error, setError] = useState('')
  const [retry, setRetry] = useState(0)
  const [showAll, setShowAll] = useState(false)
  /** The source the reader picked; the newest completed test's when none, or when it is no longer retained. */
  const [chosenSource, setChosenSource] = useState<string | null>(null)
  const heading = useRef<HTMLHeadingElement>(null)
  const results = useRef<HTMLDivElement>(null)

  useEffect(() => {
    let active = true
    api.speedTests(500).then((next) => {
      if (!active) return
      setCollection(next)
      setError('')
    }).catch((reason: unknown) => {
      if (active) setError(reason instanceof Error ? reason.message : String(reason))
    })
    return () => { active = false }
  }, [revision, retry])

  // A link to this section (the Dashboard's "Speed test history") lands on its
  // heading at once, while the section may still be loading, so focus never
  // moves later behind the reader's back, and on a failed load the reader is
  // already in the section with Retry. The charts above may still be loading
  // and grow, and WebKit has no scroll anchoring, so the heading is kept at
  // the top while the page settles, until the reader scrolls, types or
  // presses, or 5 seconds pass. Later refreshes leave the reader where they are.
  useEffect(() => {
    if (window.location.hash !== `#${SPEED_HISTORY_ANCHOR}`) return
    const target = heading.current
    if (!target) return
    target.focus({ preventScroll: true })
    target.scrollIntoView({ block: 'start' })
    const page = target.closest('section')?.parentElement
    if (!page || typeof ResizeObserver !== 'function') return
    const observer = new ResizeObserver(() => target.scrollIntoView({ block: 'start' }))
    observer.observe(page)
    const release = () => {
      observer.disconnect()
      window.clearTimeout(timer)
      for (const name of RELEASE_EVENTS) window.removeEventListener(name, release, true)
    }
    const timer = window.setTimeout(release, 5000)
    for (const name of RELEASE_EVENTS) window.addEventListener(name, release, { capture: true, passive: true })
    return release
  }, [])

  const jobs = collection?.jobs ?? []
  const completed = jobs.filter((job) => job.state === 'completed')
  const unfinished = jobs.length - completed.length
  const rows = showAll ? jobs : jobs.slice(0, FIRST_ROWS)
  const sources = sourcesOf(completed)
  const source = sources.find((item) => item.key === chosenSource) ?? sources[0]
  const charted = source ? completed.filter((job) => sourceOf(job).key === source.key) : []

  return (
    <section id={SPEED_HISTORY_ANCHOR} className="statistics-section" aria-labelledby="statistics-speed-title">
      <div className="statistics-section-heading">
        <h2 id="statistics-speed-title" ref={heading} tabIndex={-1}>Speed test history</h2>
        <p>
          {collection
            ? `${jobs.length} ${jobs.length === 1 ? 'result' : 'results'}; the newest ${collection.limits.max_history} are kept`
            : 'loading'} · not limited by the time range
        </p>
      </div>

      {error && <StateLine tone={collection ? 'warning' : 'critical'} onRetry={() => setRetry((n) => n + 1)}>
        Speed test history could not refresh: {error}.{collection && ' Showing the last successful response.'}
      </StateLine>}
      {!collection && !error && <p className="statistics-empty" role="status">Loading speed test history…</p>}

      {collection && <>
        <PlanLine plan={collection.contracted_plan} />
        <p className="statistics-speed-caveat">
          {SPEED_CAVEAT} A busy network, or a controller on Wi-Fi, lowers the result without the line being at fault.
        </p>
        {jobs.length === 0
          ? <p className="statistics-empty">No speed test has been run yet. Run one from the Dashboard.</p>
          : <>
            {sources.length > 1 && <div className="statistics-speed-sources">
              <p className="statistics-chart-note">
                These results were measured against {sources.length} providers or servers. The charts show one at a
                time and never combine them; the table below lists every result with where it ran.
              </p>
              <SpeedSourcePicker sources={sources} completed={completed} value={source.key} onChange={setChosenSource} />
            </div>}
            <div className="statistics-chart-grid statistics-speed-charts">
              <SpeedTrend direction="download" jobs={charted} source={source} />
              <SpeedTrend direction="upload" jobs={charted} source={source} />
            </div>
            <p className="statistics-chart-note">
              {unfinished > 0 && <>
                {unfinished} failed or cancelled {unfinished === 1 ? 'attempt is' : 'attempts are'} listed below and not charted.{' '}
              </>}
              <button type="button" className="statistics-speed-exact" onClick={() => {
                results.current?.scrollIntoView({ block: 'start' })
                results.current?.focus({ preventScroll: true })
              }}>View exact results</button>
            </p>
            <SpeedTable jobs={rows} region={results} />
            {jobs.length > FIRST_ROWS && (
              <div className="statistics-speed-more">
                <Button onClick={() => setShowAll((value) => !value)}>
                  {showAll ? `Show the newest ${FIRST_ROWS}` : `Show all ${jobs.length} results`}
                </Button>
              </div>
            )}
          </>}
      </>}
    </section>
  )
}

function PlanLine({ plan }: { plan: ContractedPlan }) {
  const down = planRate(plan.download_mbps) ? plan.download_mbps : null
  const up = planRate(plan.upload_mbps) ? plan.upload_mbps : null
  if (down == null && up == null) {
    return (
      <p className="statistics-speed-plan">
        No current plan is set, so new tests are not compared with one. Earlier tests keep the comparison with the plan
        they ran under. An Admin or Owner can set the plan in Settings, Site.
      </p>
    )
  }
  return (
    <p className="statistics-speed-plan">
      Plan now: {down != null ? <Quantity text={mbps(down)} /> : 'no rate'} down, {up != null ? <Quantity text={mbps(up)} /> : 'no rate'} up.
      {' '}Completed Cloudflare tests are compared with the plan rates recorded when they ran, where a plan was set. A
      test against the Owner’s own LibreSpeed server measures the path to that server and is not compared.
    </p>
  )
}

/** Tracks an element's width, so the SVG is drawn at its real size and its text never scales. */
function useWidth(fallback: number) {
  const ref = useRef<HTMLDivElement>(null)
  const [width, setWidth] = useState(fallback)
  useLayoutEffect(() => {
    const element = ref.current
    if (!element || typeof ResizeObserver === 'undefined') return
    const measure = () => { if (element.clientWidth > 0) setWidth(element.clientWidth) }
    measure()
    const observer = new ResizeObserver(measure)
    observer.observe(element)
    return () => observer.disconnect()
  }, [])
  return [ref, width] as const
}

const HEIGHT = 176
const PAD = { top: 10, right: 10, bottom: 8, left: 8 }

function SpeedTrend({ direction, jobs, source }: { direction: Direction; jobs: SpeedTestJob[]; source: SpeedSource | undefined }) {
  const [ref, width] = useWidth(560)
  const title = direction === 'download' ? 'Download' : 'Upload'
  const points = jobs
    .filter((job) => validRate(measuredFor(job, direction)))
    .sort((a, b) => jobTime(a) - jobTime(b))

  if (points.length === 0) {
    return (
      <article className="statistics-chart">
        <header className="statistics-chart-head"><div className="statistics-chart-title"><h3>{title}</h3></div></header>
        <p className="statistics-empty">No completed test recorded a {direction} rate.</p>
      </article>
    )
  }

  const values = points.map((job) => measuredFor(job, direction) as number)
  // A LibreSpeed source measured the path to the Owner's server, so no plan
  // is drawn against it.
  const comparable = points.every(comparesWithPlan)
  const plans = points.map((job) => comparable ? contractedFor(job, direction) : null)
  const ceiling = axisCeiling(Math.max(...values, ...plans.filter(planRate)))
  const plotWidth = Math.max(1, width - PAD.left - PAD.right)
  const plotHeight = HEIGHT - PAD.top - PAD.bottom
  const first = jobTime(points[0])
  const last = jobTime(points[points.length - 1])
  const x = (t: number) => PAD.left + (last === first ? plotWidth / 2 : ((t - first) / (last - first)) * plotWidth)
  const y = (value: number) => PAD.top + plotHeight * (1 - value / ceiling)

  // The plan in force at each test is a short mark at that test; two
  // neighbouring tests under the same plan are joined by a dashed run.
  let marks = ''
  let runs = ''
  points.forEach((job, index) => {
    const plan = plans[index]
    if (!planRate(plan)) return
    const at = x(jobTime(job))
    marks += `M${at - 6} ${y(plan)}H${at + 6}`
    const next = points[index + 1]
    if (next && plans[index + 1] === plan) runs += `M${at + 6} ${y(plan)}H${x(jobTime(next)) - 6}`
  })
  const planned = plans.some(planRate)
  const below = points.filter((job, index) => {
    const plan = plans[index]
    return planRate(plan) && (measuredFor(job, direction) as number) < plan
  }).length

  const range = `${dateTimeMs(first)} to ${dateTimeMs(last)}`
  const label = `${title} from ${points.length} ${points.length === 1 ? 'test' : 'tests'}`
    + `${source ? ` against ${sourceLabel(source)}` : ''}, ${range}, `
    + `on a scale from 0 to ${mbps(ceiling)}. `
    + (!comparable ? `${notComparedReason(points[0])}. ` : planned ? `${below} of them below the plan in force when they ran. ` : 'No plan was set for these tests. ')
    + `${SPEED_VANTAGE}.`

  // The scale is HTML in its own column, so the column grows with its labels
  // at any text size and the plot takes what is left; the SVG holds no text.
  return (
    <article className="statistics-chart">
      <header className="statistics-chart-head">
        <div className="statistics-chart-title"><h3>{title}</h3></div>
        <span className="statistics-chart-meta">{points.length} {points.length === 1 ? 'test' : 'tests'}{source && <> · {sourceLabel(source)}</>} · {SPEED_VANTAGE.toLowerCase()}</span>
      </header>
      <div className="statistics-speed-plotgrid">
        <div className="statistics-speed-scale" aria-hidden="true"
          style={{ height: plotHeight, marginTop: PAD.top }}>
          {[ceiling, ceiling / 2, 0].map((tick) => <span key={tick}>{mbps(tick)}</span>)}
        </div>
        <div ref={ref} className="statistics-speed-figure" role="img" aria-label={label}>
          <svg width={width} height={HEIGHT} aria-hidden="true">
            {[0, ceiling / 2, ceiling].map((tick) => (
              <line key={tick} className="statistics-speed-grid" x1={0} x2={width} y1={y(tick)} y2={y(tick)} />
            ))}
            {runs && <path className="statistics-speed-plan-run" d={runs} />}
            {marks && <path className="statistics-speed-plan-mark" d={marks} />}
            {points.map((job, index) => (
              <circle key={job.id} className="statistics-speed-dot" data-series={direction}
                cx={x(jobTime(job))} cy={y(values[index])} r={3.5}>
                <title>{tooltip(job, direction)}</title>
              </circle>
            ))}
          </svg>
        </div>
        <div className="statistics-speed-footer">
          <span>{dateTimeMs(first)}</span>
          {last !== first && <span>{dateTimeMs(last)}</span>}
        </div>
      </div>
      <div className="statistics-speed-legend" aria-hidden="true">
        <span data-mark="dot" data-series={direction}>Measured result</span>
        {planned && <span data-mark="plan">Plan at test time</span>}
        {!comparable && <span>{notComparedReason(points[0])}</span>}
      </div>
    </article>
  )
}

function tooltip(job: SpeedTestJob, direction: Direction) {
  const value = measuredFor(job, direction) as number
  const comparison = comparesWithPlan(job) ? planComparison(value, contractedFor(job, direction)) : null
  return [mbps(value), comparison, dateTimeMs(jobTime(job), { seconds: true }), sourceLabel(sourceOf(job)), vantageOf(job.provenance)].filter(Boolean).join(' · ')
}

/**
 * A table on wide screens; below 720 px each test is a stacked block (time,
 * result and source together, then the labelled rates), so a rate is never
 * scrolled away from the test it belongs to.
 */
function SpeedTable({ jobs, region }: { jobs: SpeedTestJob[]; region: RefObject<HTMLDivElement | null> }) {
  // Explicit roles: below 720 px the rows are blocks, and some engines drop
  // table semantics from elements whose display is changed.
  return (
    <div ref={region} className="statistics-speed-scroll" role="region" aria-label="Speed test results" tabIndex={0}>
      <table className="statistics-speed-table" role="table">
        <thead role="rowgroup">
          <tr role="row">
            <th scope="col" role="columnheader" className="statistics-speed-test">Test</th>
            <th scope="col" role="columnheader">Result</th>
            <th scope="col" role="columnheader" className="num">Download · against plan</th>
            <th scope="col" role="columnheader" className="num">Upload · against plan</th>
            <th scope="col" role="columnheader" className="num">Idle latency</th>
          </tr>
        </thead>
        <tbody role="rowgroup">
          {jobs.map((job) => (
            <tr key={job.id} role="row">
              <th scope="row" role="rowheader" className="statistics-speed-test">
                <time dateTime={new Date(jobTime(job)).toISOString()}>{dateTimeMs(jobTime(job), { seconds: true })}</time>
                <small>{sourceLabel(sourceOf(job))}</small>
                <small>{vantageOf(job.provenance)}</small>
                {job.state === 'completed' && !comparesWithPlan(job) && <small>{notComparedReason(job)}</small>}
              </th>
              <td role="cell" className="statistics-speed-state">
                {job.state === 'completed' ? 'Completed' : 'Failed'}{job.error ? <small>{job.error}</small> : null}
              </td>
              <td role="cell" className="num" data-label="Download">{rateCell(job, 'download')}</td>
              <td role="cell" className="num" data-label="Upload">{rateCell(job, 'upload')}</td>
              <td role="cell" className="num" data-label="Idle latency">{validRate(job.idle_latency_ms) ? <Quantity text={latency(job.idle_latency_ms)} /> : '—'}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  )
}

/**
 * The rate, and under it how it compares with the plan the test ran under. A
 * failed attempt can have measured one direction before it stopped; that
 * partial figure is shown and never compared. A result that is not compared
 * says why once, beside its source, so the two rates stay compact here.
 */
function rateCell(job: SpeedTestJob, direction: Direction) {
  const measured = measuredFor(job, direction)
  if (!validRate(measured)) return '—'
  if (job.state !== 'completed') return <><Quantity text={mbps(measured)} /><small>Not compared: the test did not complete</small></>
  if (!comparesWithPlan(job)) return <><Quantity text={mbps(measured)} /><small>Not compared</small></>
  const comparison = planComparison(measured, contractedFor(job, direction))
  return <><Quantity text={mbps(measured)} /><small>{comparison ?? 'No plan set at test time'}</small></>
}
