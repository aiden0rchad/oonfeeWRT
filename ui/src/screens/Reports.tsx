import { useEffect, useMemo, useState } from 'react'
import { api } from '../lib/api'
import type { Dashboard, RouterReport, Series } from '../lib/api'
import { describeChange, intervalLength, reportCSV, reportMetrics, routerFigureRows, SAMPLE_WEIGHTED, summarizeSeries } from '../lib/reports'
import type { ReportMetric, ReportSummary, RouterFigureRow } from '../lib/reports'
import { Button, DetailsPopover } from '../components/ui'
import { DataGrid } from '../components/DataGrid'
import type { Column, ListCell } from '../components/DataGrid'
import { Quantity } from '../components/Quantity'
import { RangeControl, useRangeParam } from '../components/RangeControl'
import { useUrlFilters } from '../components/gridHooks'
import type { RangeOption } from '../components/RangeControl'
import { dateTime, decimal } from '../lib/format'
import { StateLine } from './InsightsState'
import { ClientAvailabilitySection, RoamingSection } from './ReportsClients'
import type { ClientReportState } from './ReportsClients'
import './Reports.css'

type PeriodID = '24h' | '7d' | '30d'

const periods = [
  { id: '24h', short: '24 h', label: '24 hours', days: 1 },
  { id: '7d', short: '7 d', label: '7 days', days: 7 },
  { id: '30d', short: '30 d', label: '30 days', days: 30 },
] as const satisfies readonly (RangeOption<PeriodID> & { days: number })[]

interface Result { current?: ReportSummary; previous?: ReportSummary; error?: string; previousError?: string }
interface Report {
  period: PeriodID; revision: number
  from: number; to: number; previousFrom: number; gateway: Dashboard['wan']['gateway']; target: string
  results: Record<string, Result>
}
interface Row { metric: ReportMetric; result?: Result; unmeasured: boolean }
interface Routers { period: PeriodID; revision: number; report?: RouterReport; error?: string }

/** The report's end: the last whole hour, so both periods and the router report share one boundary. */
function reportEnd() { return Math.floor(Date.now() / 3_600_000) * 3600 }

export function Reports() {
  const [period, setPeriod] = useRangeParam(periods, '7d')
  const [{ router: routerParam }, setRouterQuery] = useUrlFilters({ router: '' })
  const days = periods.find((option) => option.id === period)!.days
  const [revision, setRevision] = useState(0)
  const [loadedReport, setReport] = useState<Report | null>(null)
  // A report belongs to the period and refresh that asked for it; any other is withheld at once.
  const report = loadedReport?.period === period && loadedReport.revision === revision ? loadedReport : null
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')

  // One end for the WAN periods and the router report of the same selection; a refresh (revision) re-reads the clock.
  const end = useMemo(() => reportEnd(), [period, revision])
  const [loadedRouters, setRouters] = useState<Routers | null>(null)
  const routers = loadedRouters?.period === period && loadedRouters.revision === revision ? loadedRouters : null

  useEffect(() => {
    let active = true
    const to = end
    const from = to - days * 86400
    Promise.resolve().then(() => api.routerReport(from, to)).then((report) => {
      if (report.from !== from || report.to !== to || !['5m', '1h'].includes(report.resolution) || !Array.isArray(report.routers)) {
        throw new Error('The controller returned a different report')
      }
      if (active) setRouters({ period, revision, report })
    }).catch((e: unknown) => {
      if (active) setRouters({ period, revision, error: e instanceof Error ? e.message : String(e) })
    })
    return () => { active = false }
  }, [period, days, revision, end])

  // Availability per client, for the same period; its rows also feed the roaming client picker.
  const clientKey = `${period}|${revision}|${end}`
  const [loadedClients, setClients] = useState<ClientReportState | null>(null)
  const clients = loadedClients?.key === clientKey ? loadedClients : null
  useEffect(() => {
    let active = true
    const to = end
    const from = to - days * 86400
    Promise.resolve().then(() => api.clientReport(from, to)).then((report) => {
      if (report.from !== from || report.to !== to || !Array.isArray(report.clients)) {
        throw new Error('The controller returned a different report')
      }
      if (active) setClients({ key: clientKey, report })
    }).catch((e: unknown) => {
      if (active) setClients({ key: clientKey, error: e instanceof Error ? e.message : String(e) })
    })
    return () => { active = false }
  }, [days, end, clientKey])

  useEffect(() => {
    let active = true
    setLoading(true)
    setReport(null)
    setError('')
    const run = async () => {
      try {
        const dashboard = await api.dashboard()
        // Hour alignment gives both periods the same complete-window boundary,
        // including hourly rollups for longer reports.
        const to = end
        const from = to - days * 86400
        const previousFrom = from - days * 86400
        const gateway = dashboard.wan.gateway
        const results: Record<string, Result> = {}
        if (gateway) await Promise.all(reportMetrics.map(async (metric) => {
          if (metric.traffic && !gateway.series_key) return
          const key = metric.traffic ? gateway.series_key! : ''
          const [current, previous] = await Promise.allSettled([
            api.stats(metric.id, gateway.device_id, key, from, to),
            api.stats(metric.id, gateway.device_id, key, previousFrom, from),
          ])
          const summarize = (series: Series, start: number, end: number) => {
            if (series.kind !== metric.id || series.device_id !== gateway.device_id || series.key !== key ||
              !['5m', '1h'].includes(series.resolution)) throw new Error('The controller returned a different series')
            return summarizeSeries(series, start, end, metric.bounds)
          }
          const result: Result = {}
          try {
            if (current.status === 'rejected') throw current.reason
            result.current = summarize(current.value, from, to)
          } catch (e) { result.error = e instanceof Error ? e.message : String(e) }
          try {
            if (previous.status === 'rejected') throw previous.reason
            result.previous = summarize(previous.value, previousFrom, from)
          } catch (e) { result.previousError = e instanceof Error ? e.message : String(e) }
          results[metric.id] = result
        }))
        if (active) setReport({ period, revision, from, to, previousFrom, gateway, target: dashboard.wan.target, results })
      } catch (e) {
        if (active) setError(e instanceof Error ? e.message : String(e))
      } finally { if (active) setLoading(false) }
    }
    void run()
    return () => { active = false }
  }, [period, days, revision, end])

  function exportReport() {
    if (!canExport) return
    const rows: Array<Array<string | number | null>> = [[
      'metric', 'unit', 'source', 'from_utc', 'to_utc', 'value', 'aggregation',
      'observed_intervals', 'expected_intervals', 'interval_seconds', 'samples',
      'previous_value', 'previous_observed_intervals', 'previous_expected_intervals', 'previous_interval_seconds',
      'interface',
    ]]
    if (report) for (const metric of reportMetrics) {
      const result = report.results[metric.id]
      if (!result?.current) continue
      const { current, previous } = result
      rows.push([metric.label, metric.unit, report.gateway?.name ?? '', new Date(report.from * 1000).toISOString(),
        new Date(report.to * 1000).toISOString(), current.average == null ? null : current.average * metric.scale, SAMPLE_WEIGHTED,
        current.observed, current.expected, current.intervalSeconds, current.samples,
        previous?.average == null ? null : previous.average * metric.scale,
        previous?.observed ?? null, previous?.expected ?? null, previous?.intervalSeconds ?? null,
        metric.traffic ? report.gateway?.series_key ?? '' : ''])
    }
    if (routers?.report) for (const row of routerRows) {
      rows.push([row.label, row.unit, row.router, new Date(routers.report.from * 1000).toISOString(),
        new Date(routers.report.to * 1000).toISOString(), row.value, row.aggregation,
        row.observed, row.expected, row.intervalSeconds, row.samples, null, null, null, null, row.interfaceKey])
    }
    const url = URL.createObjectURL(new Blob([reportCSV(rows)], { type: 'text/csv;charset=utf-8' }))
    const link = document.createElement('a')
    link.href = url
    link.download = `oonfeewrt-report-${new Date(end * 1000).toISOString().slice(0, 10)}.csv`
    link.click()
    window.setTimeout(() => URL.revokeObjectURL(url), 1000)
  }

  const gateway = report?.gateway
  const rows: Row[] = gateway
    ? reportMetrics.map((metric) => ({ metric, result: report.results[metric.id], unmeasured: metric.traffic && !gateway.series_key }))
    : []
  const allRouterRows = routers?.report ? routerFigureRows(routers.report) : []
  const pickable = routers?.report?.routers ?? []
  const picked = pickable.find((router) => String(router.device_id) === routerParam)
  // The picker narrows the table and the export alike; an unknown or removed router shows all.
  const routerRows = picked ? allRouterRows.filter((row) => row.deviceID === picked.device_id) : allRouterRows
  // Export waits for both requests of this period and refresh to settle, so a file never silently lacks one part;
  // the label names the parts the file will actually hold.
  const wanUsable = !!gateway && Object.values(report?.results ?? {}).some((result) => result.current?.observed)
  const routersUsable = routerRows.some((row) => row.observed > 0)
  const settled = !loading && !!routers
  const canExport = settled && (wanUsable || routersUsable)
  const wanWritten = !!report && reportMetrics.some((metric) => report.results[metric.id]?.current)
  const routersWritten = !!routers?.report && routerRows.length > 0
  const exportLabel = !settled ? 'Export CSV'
    : wanWritten && !routersWritten ? 'Export WAN CSV' : routersWritten && !wanWritten ? 'Export router CSV' : 'Export CSV'
  const periodLabel = periods.find((option) => option.id === period)!.label
  const unmeasured = rows.filter((row) => row.unmeasured)
  const failures = groupErrors(rows, (row) => row.result?.error)
  const priorFailures = groupErrors(rows, (row) => row.result?.previousError)

  // The count and its unit wrap when the text is enlarged (Reports.css) rather than clip in a narrow cell.
  const coverage = (summary?: ReportSummary) => summary
    ? <><span className="reports-nowrap">{decimal(summary.observed)} / {decimal(summary.expected)}</span> intervals</>
    : '—'
  const columns: Column<Row>[] = [
    { key: 'metric', header: 'Metric', render: (row) => row.metric.label, required: true },
    { key: 'current', header: 'This period', kind: 'number', width: 128, render: (row) => <CurrentValue row={row} /> },
    {
      key: 'change', header: 'Change', kind: 'number', width: 176,
      render: (row) => row.result?.previousError && row.result.current
        ? <span className="reports-muted">Prior period unavailable</span>
        : describeChange(row.metric, row.result?.current?.average, row.result?.previous?.average),
    },
    { key: 'coverage', header: 'Coverage', kind: 'number', width: 168, render: (row) => <span className="reports-coverage">{coverage(row.result?.current)}</span> },
    { key: 'prior', header: 'Prior coverage', kind: 'number', width: 168, render: (row) => <span className="reports-prior-coverage">{coverage(row.result?.previous)}</span> },
  ]
  const coverageFacts: ListCell<Row> = {
    header: 'Coverage',
    // Each period's coverage stands on its own: a failed current request does not hide the prior one.
    render: (row) => row.result?.current || row.result?.previous
      ? <>
        <span>Coverage {row.result.current ? coverage(row.result.current) : '—'}</span>
        {row.result.previous && <> · <span>prior {coverage(row.result.previous)}</span></>}
      </>
      : '—',
  }
  const history = routers?.report?.history_start
  const routerColumns: Column<RouterFigureRow>[] = [
    {
      key: 'figure', header: 'Figure', required: true,
      // The group header row is hidden from assistive technology, so each row names its router too.
      render: (row) => <>{row.label}<span className="dg-sr-only">, {row.router}</span></>,
    },
    {
      key: 'current', header: 'This period', kind: 'number', width: 168,
      render: (row) => row.value == null
        ? <span className="reports-muted">{row.shown}</span>
        : <span className="reports-value"><Quantity text={row.shown} percent={row.unit === '%'} /></span>,
    },
    // Detail wraps rather than clips: it holds the outage evidence, or why a figure has no value.
    {
      key: 'detail', header: 'Detail', width: 320,
      render: (row) => <span className="reports-detail">{row.peak == null ? row.detail : <>Peak <Quantity text={row.peak} percent={row.unit === '%'} /></>}</span>,
    },
    { key: 'coverage', header: 'Coverage', kind: 'number', width: 176, render: (row) => <RouterCoverage row={row} /> },
  ]
  const routerCoverage: ListCell<RouterFigureRow> = {
    header: 'Coverage',
    render: (row) => <>Coverage <RouterCoverage row={row} /></>,
  }

  return <div className="insights-page reports-page">
    <div className="insights-toolbar" role="group" aria-label="Report controls">
      <RangeControl label="Report period" options={periods} value={period} onChange={setPeriod} />
      <div className="insights-toolbar-end">
        <Button onClick={() => setRevision((n) => n + 1)} disabled={loading}>{loading ? 'Refreshing…' : 'Refresh'}</Button>
        <Button onClick={exportReport} disabled={!canExport}>{exportLabel}</Button>
      </div>
    </div>

    <div className="reports-context">
      <p className="reports-period">
        {gateway
          ? <>{gateway.name || 'Gateway'} · <time dateTime={new Date(report.from * 1000).toISOString()}>{dateTime(report.from)}</time>
            {' – '}<time dateTime={new Date(report.to * 1000).toISOString()}>{dateTime(report.to)}</time> · WAN compared with the preceding {periodLabel}</>
          : `The last ${periodLabel}; WAN compared with the preceding ${periodLabel}`}
      </p>
      <div className="insights-caveat">
        <span className="reports-nowrap">Completed intervals only</span><span className="insights-pause">. </span>
        <span className="reports-nowrap"><strong>Unknown is not downtime</strong></span><span className="insights-pause">. </span>
        <DetailsPopover triggerLabel="Why?" triggerAriaLabel="Why? How to read this report" openTriggerAriaLabel="Why? How to read this report"
          title="How to read this report" className="insights-why" panelClassName="insights-why-panel">
          <p>
            <strong>Reachability, not an uptime guarantee.</strong> The gateway&apos;s probes to {report?.target || 'the fixed target'} responded
            in the observed samples shown. A missing sample can mean a collection gap; it is not proof that your Internet
            connection went down.
          </p>
          <p>
            <strong>Comparable numbers need comparable coverage.</strong> Averages are weighted by stored sample counts. Each
            period shows its own coverage, so a short burst of observations cannot quietly stand in for a whole month.
            Buckets with samples can still contain missed polls.
          </p>
          <p>
            <strong>Router availability is the average answered share of the five-minute windows in which the controller
            polled the router.</strong> A poll is answered when the router returns it, even if it refuses or garbles some of
            the questions inside; it is unanswered when no reply came back (no connection, a failed login, a reset, a timeout). Each
            polled window counts once, however many polls it held, so a router that stopped answering (and was polled less
            often) is not flattered; the poll counts beside it are the raw tally. A window with no poll (the controller was
            stopped or restarting, or polling of that router was paused) is a gap: it lowers coverage and never counts as
            downtime. So is the window in which the controller came back from a crash, whose earlier polls were lost. Poll
            round trip is the time from the controller sending a poll to the router&apos;s answer, across the network both
            ways plus the router&apos;s own work; it is not the Internet latency measured by the gateway.
          </p>
          <p>
            <strong>Router coverage counts intervals of the length shown beside it.</strong> Availability always counts
            five-minute windows; the other router figures count the report&apos;s own intervals (one hour for the longer
            periods), because only hourly rollups are kept that far back. Availability and poll round trip count from the
            earliest poll record kept (to the hour once it is over 14 days old); memory and traffic count from each
            router&apos;s adoption.
          </p>
          <p>
            <strong>Client availability is presence on Wi-Fi, read from the routers&apos; logs.</strong> A client is present from
            the moment an access point logs it joining until one logs it leaving; a roam from one access point to another
            is presence throughout. After a disconnect, time counts as away until the first break in any monitored
            router&apos;s log; a fresh client event is needed after that. A log the controller could not read (the router
            was unreachable, its log ring overflowed between reads, or it restarted) is a gap, not absence. A client with no
            Wi-Fi association line (wired, or behind a router whose log carries none) reads Unknown. Association history is
            kept for 30 days, at most 200,000 events, oldest removed first; a period reaching past what was removed says so.
          </p>
          <p>
            <strong>Traffic stays attached to its source.</strong> Download and upload use the current gateway&apos;s verified
            interface key, including for the prior period. Route or gateway changes can reduce coverage. These are observed
            rates, not billed usage or per-client totals.
          </p>
          <p>
            Only completed intervals count: the current, unfinished hour is left out of both periods. Change compares the
            two averages as they are displayed, so &ldquo;No change&rdquo; means the readings print the same. No router is
            contacted by this page.
          </p>
        </DetailsPopover>
      </div>
    </div>

    <DataGrid
      tableLabel="Report metrics"
      noun="report metrics"
      rows={rows}
      columns={columns}
      rowKey={(row) => row.metric.id}
      status={{ loading: loading || (!report && !error), error: error || undefined, onRetry: () => setRevision((n) => n + 1) }}
      empty={<>No gateway WAN data yet; check Devices and Statistics.</>}
      list={{ state: 'current', facts: ['change', coverageFacts] }}
    />

    {unmeasured.length > 0 && <p className="insights-state">
      <span className="insights-dot" aria-hidden="true" />
      <span>{unmeasured.map((row) => row.metric.label).join(' and ')}: no verified WAN interface series, so traffic is not measured.</span>
    </p>}
    {failures.map(([message, labels]) => (
      <StateLine key={`current:${message}`} tone="critical" onRetry={() => setRevision((n) => n + 1)}>
        {list(labels)} could not load: {message}.
      </StateLine>
    ))}
    {priorFailures.map(([message, labels]) => (
      <StateLine key={`prior:${message}`} tone="warning">
        Prior period unavailable for {list(labels).toLocaleLowerCase()}: {message}.
      </StateLine>
    ))}

    <section className="reports-routers" aria-labelledby="reports-routers-title">
      <h2 id="reports-routers-title">Routers</h2>
      {routers?.report && <div className="reports-router-notes">
        <p className="insights-caveat">
          <span>Availability is the answered share of the five-minute windows the controller polled; unpolled time is a
            gap, never downtime.</span>
        </p>
        <p className="insights-caveat">
          {history == null
            ? <span>Availability and poll round trip have no history yet: they are recorded from this controller&apos;s first poll after the upgrade that added them.</span>
            : <span>Availability and poll round trip count from the earliest poll record kept, <time dateTime={new Date(history * 1000).toISOString()}>{dateTime(history)}</time>;
              earlier time is not counted.</span>}
        </p>
      </div>}
      <label className="reports-select-control">
        <span>Router</span>
        <select aria-label="Router" value={picked ? String(picked.device_id) : ''} disabled={pickable.length < 2}
          onChange={(event) => setRouterQuery({ router: event.target.value })}>
          <option value="">All routers</option>
          {pickable.map((router) => <option key={router.device_id} value={String(router.device_id)}>{router.name}</option>)}
        </select>
      </label>
      <DataGrid
        tableLabel="Router figures"
        noun="router figures"
        rows={routerRows}
        columns={routerColumns}
        rowKey={(row) => row.id}
        group={{ of: (row) => String(row.deviceID), label: (row) => row.router }}
        status={{ loading: !routers, error: routers?.error, onRetry: () => setRevision((n) => n + 1) }}
        empty={<>No adopted routers yet. Adopt a router on Devices; its figures start with its first poll.</>}
        list={{ state: 'current', facts: ['detail', routerCoverage] }}
        rowsWrap={(row) => `${row.router}|${row.label}|${row.shown}|${row.detail}|${row.observed}|${row.expected}|${row.intervalSeconds}`}
      />
    </section>

    <ClientAvailabilitySection state={clients} from={end - days * 86400} onRetry={() => setRevision((n) => n + 1)} />
    <RoamingSection from={end - days * 86400} to={end} revision={revision} clients={clients?.report?.clients ?? []}
      onRetry={() => setRevision((n) => n + 1)} />
  </div>
}

function CurrentValue({ row }: { row: Row }) {
  if (row.unmeasured) return <span className="reports-muted">Not measured</span>
  if (row.result?.error) {
    return <span className="reports-failed"><span className="insights-dot" data-tone="critical" aria-hidden="true" />Not loaded</span>
  }
  const average = row.result?.current?.average
  return <span className="reports-value">{average == null ? '—' : <Quantity text={row.metric.format(average)} />}</span>
}

function RouterCoverage({ row }: { row: RouterFigureRow }) {
  return <span className="reports-coverage">
    <span className="reports-nowrap">{decimal(row.observed)} / {decimal(row.expected)}</span>
    {' '}<span className="reports-nowrap reports-interval">× {intervalLength(row.intervalSeconds)}</span>
  </span>
}

/** One line per distinct failure, naming every metric it hit, rather than five copies of the same sentence. */
function groupErrors(rows: Row[], pick: (row: Row) => string | undefined): Array<[string, string[]]> {
  const groups = new Map<string, string[]>()
  for (const row of rows) {
    const message = pick(row)
    if (message) groups.set(message, [...(groups.get(message) ?? []), row.metric.label])
  }
  return [...groups]
}

function list(labels: string[]): string {
  if (labels.length === reportMetrics.length) return 'All five metrics'
  return labels.length <= 1 ? labels.join('') : `${labels.slice(0, -1).join(', ')} and ${labels.at(-1)}`
}
