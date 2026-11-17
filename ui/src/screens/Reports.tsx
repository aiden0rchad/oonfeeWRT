import { useEffect, useState } from 'react'
import { api } from '../lib/api'
import type { Dashboard, Series } from '../lib/api'
import { describeChange, reportCSV, reportMetrics, summarizeSeries } from '../lib/reports'
import type { ReportMetric, ReportSummary } from '../lib/reports'
import { Button, DetailsPopover } from '../components/ui'
import { DataGrid } from '../components/DataGrid'
import type { Column, ListCell } from '../components/DataGrid'
import { Quantity } from '../components/Quantity'
import { RangeControl, useRangeParam } from '../components/RangeControl'
import type { RangeOption } from '../components/RangeControl'
import { dateTime, decimal } from '../lib/format'
import { StateLine } from './InsightsState'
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

export function Reports() {
  const [period, setPeriod] = useRangeParam(periods, '7d')
  const days = periods.find((option) => option.id === period)!.days
  const [revision, setRevision] = useState(0)
  const [loadedReport, setReport] = useState<Report | null>(null)
  // A report belongs to the period and refresh that asked for it; any other is withheld at once.
  const report = loadedReport?.period === period && loadedReport.revision === revision ? loadedReport : null
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')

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
        const to = Math.floor(Date.now() / 3_600_000) * 3600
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
  }, [period, days, revision])

  function exportReport() {
    if (!report) return
    const rows: Array<Array<string | number | null>> = [[
      'metric', 'unit', 'gateway', 'from_utc', 'to_utc', 'sample_weighted_average',
      'observed_buckets', 'expected_buckets', 'samples', 'previous_average', 'previous_observed_buckets', 'previous_expected_buckets',
    ]]
    for (const metric of reportMetrics) {
      const result = report.results[metric.id]
      if (!result?.current) continue
      rows.push([metric.label, metric.unit, report.gateway?.name ?? '', new Date(report.from * 1000).toISOString(),
        new Date(report.to * 1000).toISOString(), result.current.average == null ? null : result.current.average * metric.scale,
        result.current.observed, result.current.expected, result.current.samples,
        result.previous?.average == null ? null : result.previous.average * metric.scale,
        result.previous?.observed ?? null, result.previous?.expected ?? null])
    }
    const url = URL.createObjectURL(new Blob([reportCSV(rows)], { type: 'text/csv;charset=utf-8' }))
    const link = document.createElement('a')
    link.href = url
    link.download = `oonfeewrt-report-${new Date(report.to * 1000).toISOString().slice(0, 10)}.csv`
    link.click()
    window.setTimeout(() => URL.revokeObjectURL(url), 1000)
  }

  const gateway = report?.gateway
  const rows: Row[] = gateway
    ? reportMetrics.map((metric) => ({ metric, result: report.results[metric.id], unmeasured: metric.traffic && !gateway.series_key }))
    : []
  const canExport = !loading && !!gateway && Object.values(report?.results ?? {}).some((result) => result.current?.observed)
  const periodLabel = periods.find((option) => option.id === period)!.label
  const unmeasured = rows.filter((row) => row.unmeasured)
  const failures = groupErrors(rows, (row) => row.result?.error)
  const priorFailures = groupErrors(rows, (row) => row.result?.previousError)

  const coverage = (summary?: ReportSummary) => summary ? `${decimal(summary.observed)} / ${decimal(summary.expected)} intervals` : '—'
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
        <span className="reports-nowrap">Coverage {row.result.current ? coverage(row.result.current) : '—'}</span>
        {row.result.previous && <> · <span className="reports-nowrap">prior {coverage(row.result.previous)}</span></>}
      </>
      : '—',
  }

  return <div className="insights-page reports-page">
    <div className="insights-toolbar" role="group" aria-label="Report controls">
      <RangeControl label="Report period" options={periods} value={period} onChange={setPeriod} />
      <div className="insights-toolbar-end">
        <Button onClick={() => setRevision((n) => n + 1)} disabled={loading}>{loading ? 'Refreshing…' : 'Refresh'}</Button>
        <Button onClick={exportReport} disabled={!canExport}>Export CSV</Button>
      </div>
    </div>

    <div className="reports-context">
      <p className="reports-period">
        {gateway
          ? <>{gateway.name || 'Gateway'} · <time dateTime={new Date(report.from * 1000).toISOString()}>{dateTime(report.from)}</time>
            {' – '}<time dateTime={new Date(report.to * 1000).toISOString()}>{dateTime(report.to)}</time> · compared with the preceding {periodLabel}</>
          : `The last ${periodLabel}, compared with the preceding ${periodLabel}`}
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
      empty={<>No gateway evidence yet. A report needs a selected gateway with observed WAN data; check Devices and Statistics.</>}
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
