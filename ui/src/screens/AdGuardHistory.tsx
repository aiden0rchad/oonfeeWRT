import { useEffect, useMemo, useRef, useState } from 'react'
import { ApiError, api } from '../lib/api'
import { isDemo } from '../lib/mode'
import type { SessionInfo } from '../lib/api'
import type { AdGuardHistory as History, AdGuardHistoryOutcome, AdGuardHistoryRange, AdGuardHour } from '../lib/integrations'
import { Banner, Button, Field } from '../components/ui'
import { TimeChart, type TimeChartPoint } from '../components/Chart'
import { RangeControl, type RangeOption } from '../components/RangeControl'
import { dateTime, dateTimeMs, decimal, duration, percent } from '../lib/format'

const ranges: readonly RangeOption<AdGuardHistoryRange>[] = [
  { id: '24h', short: '24 h', label: 'Last 24 hours' },
  { id: '7d', short: '7 d', label: 'Last 7 days' },
  { id: '30d', short: '30 d', label: 'Last 30 days' },
  { id: '90d', short: '90 d', label: 'Last 90 days' },
]
const rangeName = (id: AdGuardHistoryRange) => (ranges.find((option) => option.id === id)?.label ?? id).toLowerCase()
const intervals = [{ seconds: 900, label: 'Every 15 minutes' }, { seconds: 3600, label: 'Every hour' }, { seconds: 21600, label: 'Every 6 hours' }]
const within: Record<number, string> = { 900: '15 minutes', 3600: 'an hour', 21600: '6 hours' }
const every = (seconds: number) => intervals.find((option) => option.seconds === seconds)?.label.toLowerCase() ?? `every ${duration(seconds)}`

type Failure = Exclude<AdGuardHistoryOutcome, '' | 'ok' | 'deferred'>
/** The next step of a failed connection, by who is reading: only an Admin or Owner has Check AdGuard, and it is there only while the saved connection can be read. */
const checkStep = (canCheck: boolean, unreadable: boolean) => (unreadable ? 'The saved connection cannot be read right now: use Retry loading settings above first, then ' : '')
  + (canCheck ? `${unreadable ? 'Check AdGuard' : 'Check AdGuard above'} tests the saved connection; only the Owner can change it.` : `${unreadable ? 'ask' : 'Ask'} an Admin or Owner to run Check AdGuard; only the Owner can change the connection.`)
/** What each failed poll means, and the next step. */
const outcomes = (canCheck: boolean, unreadable: boolean): Record<Failure, string> => ({
  unreachable: `AdGuard Home could not be reached, refused the saved credentials, or did not answer with its statistics. ${checkStep(canCheck, unreadable)}`,
  invalid: `AdGuard Home answered, but not with the documented statistics shape. ${checkStep(canCheck, unreadable)}`,
  statistics_off: 'AdGuard Home has its statistics turned off, so it has no hours to report. Turn statistics on in AdGuard Home’s settings.',
  daily_only: 'This AdGuard Home reported per-day figures only, which versions before v0.107.72 do when their statistics window is over seven days. Days are not stored: update AdGuard Home, or set its statistics window to seven days or less.',
  no_server_time: 'AdGuard Home’s answer did not say what time it was, so its hours could not be placed. If a proxy sits in front of AdGuard Home, let it pass the Date header.',
  clock_skew: 'AdGuard Home’s clock and the controller’s differ by more than 5 minutes, so its hours could not be placed. Set both clocks by NTP.',
  window_too_short: 'AdGuard Home’s statistics window holds only the hour in progress, so there is no completed hour to store. Set its statistics window to 24 hours or more.',
})
const deferredNote = 'The last poll reached AdGuard Home in the first minute of an hour, when its figures may still belong to the hour before. Nothing was stored; the poll is tried again two minutes later.'

const count = (value: number) => decimal(value)
const pad = (value: number) => String(value).padStart(2, '0')
const clock = (date: Date) => `${pad(date.getHours())}:${pad(date.getMinutes())}`
const utcOffset = (date: Date) => {
  const minutes = -date.getTimezoneOffset()
  return `UTC${minutes < 0 ? '−' : '+'}${pad(Math.floor(Math.abs(minutes) / 60))}:${pad(Math.abs(minutes) % 60)}`
}
/** A span of whole hours: "24 Nov, 13:00–14:00", or "23 Nov, 22:00–24 Nov, 01:00" across midnight. Across a daylight-saving change both ends carry their UTC offset, so an hour never reads as 01:00–01:00. */
const span = (startMs: number, endMs: number) => {
  const start = new Date(startMs)
  const end = new Date(endMs)
  const sameDay = start.toDateString() === end.toDateString() || endMs - startMs <= 3_600_000
  const endLabel = sameDay ? clock(end) : dateTime(endMs / 1000)
  return start.getTimezoneOffset() === end.getTimezoneOffset()
    ? `${dateTime(startMs / 1000)}–${endLabel}`
    : `${dateTime(startMs / 1000)} ${utcOffset(start)}–${endLabel} ${utcOffset(end)}`
}
/** The one hour a figure covers. */
export const hourSpan = (startMs: number) => span(startMs, startMs + 3_600_000)

function chartPoints(hours: AdGuardHour[], from: number, to: number, pick: (hour: AdGuardHour) => number): TimeChartPoint[] {
  const byHour = new Map(hours.map((hour) => [hour.hour, hour]))
  const points: TimeChartPoint[] = []
  for (let ms = from; ms < to; ms += 3_600_000) {
    const hour = byHour.get(ms)
    const value = hour ? pick(hour) : null
    points.push({ ts: ms / 1000, avg: value, min: value, max: value, cnt: hour ? 1 : 0 })
  }
  return points
}

/** The short text alternative of one hourly chart; every hour is in the table under it. */
function describe(label: string, noun: string, history: History, pick: (hour: AdGuardHour) => number): string {
  const hours = history.points
  const latest = hours.at(-1)!
  const where = `${label}, ${rangeName(history.range)}`
  if (hours.length === 1) return `${where}: one stored hour, ${hourSpan(latest.hour)}: ${count(pick(latest))} ${noun}.`
  return `${where}: ${decimal(hours.length)} stored hours, each the count for one hour. Latest hour, ${hourSpan(latest.hour)}: ${count(pick(latest))} ${noun}. Every hour is listed under View hourly data.`
}

type Row = { kind: 'hour'; hour: AdGuardHour } | { kind: 'gap'; from: number; hours: number }
/** Every hour of the range, newest first; a run of hours with nothing stored is one row that says so. */
function hourlyRows(history: History): Row[] {
  const byHour = new Map(history.points.map((hour) => [hour.hour, hour]))
  const rows: Row[] = []
  for (let ms = history.to - 3_600_000; ms >= history.from; ms -= 3_600_000) {
    const hour = byHour.get(ms)
    const last = rows.at(-1)
    if (hour) rows.push({ kind: 'hour', hour })
    else if (last?.kind === 'gap') { last.from = ms; last.hours++ }
    else rows.push({ kind: 'gap', from: ms, hours: 1 })
  }
  return rows
}

function HourlyTable({ history }: { history: History }) {
  const rows = useMemo(() => hourlyRows(history), [history])
  return <table className="adguard-history-table">
    <caption>Hourly figures, {rangeName(history.range)}, newest first. Each count covers one hour; consecutive hours with nothing stored are grouped.</caption>
    <thead><tr><th scope="col">Hour</th><th scope="col">DNS queries</th><th scope="col">Blocked by filtering rules</th></tr></thead>
    <tbody>{rows.map((row) => row.kind === 'hour'
      ? <tr key={row.hour.hour}><th scope="row">{hourSpan(row.hour.hour)}</th><td>{count(row.hour.queries)}</td><td>{count(row.hour.blocked)}</td></tr>
      : <tr key={`gap-${row.from}`} className="adguard-history-gap"><th scope="row">{span(row.from, row.from + row.hours * 3_600_000)}</th>
        <td colSpan={2}>Nothing stored ({row.hours === 1 ? '1 hour' : `${decimal(row.hours)} hours`})</td></tr>)}
    </tbody>
  </table>
}

type Mode = { action: 'on' | 'off' | 'interval'; revision: number; endpoint?: string } | null
/** The saved connection as the Integrations screen read it. 'unreadable': it exists but could not be read or decrypted. */
export type ConnectionState = 'loading' | 'none' | 'configured' | 'unreadable'

/** Rendered from its own read, whatever the connection read did: turning history off never depends on the connection. `refresh` changes after a connection save or removal.
 *  `endpoint` and `connectionRevision` are the connection shown above: turning history on is sent with that revision, so it is refused if the connection changed since it was shown. */
export function AdGuardHistory({ session, connection, endpoint, connectionRevision, onScheduleSaved, onConflict, refresh = 0 }: {
  session: SessionInfo; connection: ConnectionState; endpoint?: string; connectionRevision?: number
  onScheduleSaved?: (from: number, to: number) => void; onConflict?: () => void; refresh?: number
}) {
  const owner = session.role === 'owner' && !isDemo
  const canCheck = !isDemo && (session.role === 'owner' || session.role === 'admin')
  const [requested, setRequested] = useState<AdGuardHistoryRange>('24h')
  const [history, setHistory] = useState<History | null>(null)
  const [loading, setLoading] = useState(true)
  const [loadError, setLoadError] = useState('')
  const [reload, setReload] = useState(0)
  const [mode, setMode] = useState<Mode>(null)
  const [pollInterval, setPollInterval] = useState(3600)
  const [password, setPassword] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [conflict, setConflict] = useState('')
  const [notice, setNotice] = useState('')
  const [tableOpen, setTableOpen] = useState(false)
  const generation = useRef(0)
  const firstPollChecks = useRef(0)
  const firstField = useRef<HTMLDivElement>(null)
  const actions = useRef<HTMLDivElement>(null)
  const head = useRef<HTMLDivElement>(null)
  /** The schedule action to focus when the form closes, by its label; the first action when it is gone. */
  const restoreFocus = useRef<string | null>(null)
  const retryFocus = useRef(false)

  useEffect(() => {
    const current = ++generation.current
    // A failed read stays on screen, with its Retry button, until a read succeeds.
    setLoading(true)
    api.adguardHistory(requested).then((value) => { if (current === generation.current) { setHistory(value); setLoadError(''); setLoading(false) } })
      .catch((cause) => { if (current === generation.current) { setLoadError(cause instanceof Error ? cause.message : String(cause)); setLoading(false) } })
    return () => { generation.current++ }
  }, [requested, reload, refresh])

  // After Retry: focus the range now shown when it loaded; when it failed again, Retry keeps focus.
  useEffect(() => {
    if (loading || !retryFocus.current) return
    retryFocus.current = false
    if (!loadError) head.current?.querySelector<HTMLElement>('button[aria-pressed="true"]')?.focus()
  }, [loading, loadError])

  // Turned on and not polled yet: look again shortly, so the first poll's hours appear without a manual refresh.
  const firstPollPending = !!history?.enabled && history.last_attempt_at == null
  useEffect(() => {
    if (!firstPollPending) { firstPollChecks.current = 0; return }
    if (loading || firstPollChecks.current >= 20) return
    const timer = setTimeout(() => { firstPollChecks.current++; setReload((value) => value + 1) }, 3000)
    return () => clearTimeout(timer)
  }, [firstPollPending, loading, history])

  // Into the form when it opens; back to the action that opened it (or the one that replaced it) when it closes.
  useEffect(() => {
    if (mode) { firstField.current?.querySelector<HTMLElement>('select, input')?.focus(); return }
    const label = restoreFocus.current
    if (label === null) return
    restoreFocus.current = null
    const buttons = [...(actions.current?.querySelectorAll<HTMLElement>('button') ?? [])]
    ;(buttons.find((button) => button.textContent === label) ?? buttons[0])?.focus()
  }, [mode])

  const queries = useMemo(() => history ? chartPoints(history.points, history.from, history.to, (hour) => hour.queries) : [], [history])
  const blocked = useMemo(() => history ? chartPoints(history.points, history.from, history.to, (hour) => hour.blocked) : [], [history])
  const chartWindow = useMemo<[number, number] | undefined>(() => history ? [history.from / 1000, history.to / 1000] : undefined, [history])

  function chooseRange(range: AdGuardHistoryRange) { setLoadError(''); setRequested(range); setReload((value) => value + 1) }
  function retry() { retryFocus.current = true; setReload((value) => value + 1) }
  function begin(action: 'on' | 'off' | 'interval') {
    if (!history) return
    const revision = action === 'on' ? connectionRevision : history.revision
    if (revision == null) return
    setMode({ action, revision, endpoint: action === 'on' ? endpoint : undefined }); setPollInterval(history.interval_s); setPassword(''); setError(''); setConflict(''); setNotice('')
  }
  const trigger = { on: 'Turn history on', off: 'Turn history off', interval: 'Change interval' } as const
  /** Closes the form; focus goes to the action labelled `focus`, by default the one that opened it. */
  function close(focus: string | undefined = mode ? trigger[mode.action] : undefined) { restoreFocus.current = focus ?? ''; setMode(null); setError(''); setPassword('') }
  async function submit(event: React.FormEvent) {
    event.preventDefault()
    if (!mode || !history) return
    setBusy(true); setError('')
    const enabled = mode.action === 'on' ? true : mode.action === 'off' ? false : history.enabled
    const interval = mode.action === 'off' ? history.interval_s : pollInterval
    try {
      await api.reauthenticate(password)
      const saved = await api.setAdguardHistory(enabled, interval, mode.revision)
      // The schedule as saved, at once, so focus returns to the actions that stay.
      setHistory((value) => value && { ...value, enabled: saved.enabled, interval_s: saved.interval_s, revision: saved.revision,
        changed_at: saved.changed_at, changed_by: saved.changed_by, last_attempt_at: saved.last_attempt_at,
        last_success_at: saved.last_success_at, last_outcome: saved.last_outcome })
      // On and off swap the actions: focus the one that is there now.
      close(mode.action === 'interval' ? trigger.interval : saved.enabled ? trigger.off : trigger.on)
      if (saved.changed) onScheduleSaved?.(mode.revision, saved.revision)
      setNotice(!saved.changed ? 'Nothing changed.'
        : mode.action === 'on' ? (saved.last_attempt_at == null ? 'History turned on. The first poll runs shortly.' : `History turned on. The next poll runs within ${within[saved.interval_s] ?? duration(saved.interval_s)}.`)
        : mode.action === 'off' ? 'History turned off. Stored hours are kept until they age out.' : `Poll interval changed: ${every(saved.interval_s)}. Stored hours are kept.`)
      setReload((value) => value + 1)
    } catch (cause) {
      const message = cause instanceof Error ? cause.message : String(cause)
      // Someone else changed the schedule or the connection since the form opened: nothing was changed. Show what is true now.
      if (cause instanceof ApiError && cause.status === 409) { close(''); setConflict(message); setReload((value) => value + 1); onConflict?.() }
      else setError(message)
    } finally { setPassword(''); setBusy(false) }
  }

  const failed: Failure | null = history?.last_outcome && history.last_outcome !== 'ok' && history.last_outcome !== 'deferred' ? history.last_outcome : null
  const latest = history?.points.at(-1)
  const stored = history?.points.length ?? 0
  const shown = history?.range ?? requested
  const emptyNote = !history ? ''
    : !history.enabled ? (stored === 0 ? 'History is off. Nothing is polled until the Owner turns it on.' : '')
    : stored > 0 ? ''
    : history.last_attempt_at == null ? 'Waiting for the first poll from the saved server. It stores the completed hours of the last 24 hours; an AdGuard Home older than v0.107.27 gives its whole statistics window instead, up to 7 days of hours.'
    : `No hours stored in the ${rangeName(history.range)}.`

  return <section className="adguard-history" aria-labelledby="adguard-history-title">
    <div className="adguard-history-head" ref={head}>
      <h3 id="adguard-history-title">History</h3>
      {/* The range shown, not the one being loaded: the plots below are always the pressed range. */}
      <RangeControl label="History range" options={ranges} value={history ? history.range : requested} onChange={chooseRange} />
    </div>
    <p className="settings-note">
      {history && <>{isDemo && 'Sample values: '}{history.enabled ? <>Scheduled polling is <strong>on</strong>, {every(history.interval_s)}.</>
        : <>Scheduled polling is <strong>off</strong>{history.changed_at == null ? ' (the default)' : ''}.</>}
      {history.last_attempt_at != null && <> Last poll {dateTimeMs(history.last_attempt_at)}: {history.last_outcome === 'ok' ? 'stored the completed hours it read' : failed ? 'failed' : 'nothing stored'}.</>}{' '}</>}
      Only hourly totals of DNS queries and of queries blocked by filtering rules are stored, for {history?.retention_days ?? 90} days; never domains or clients.
    </p>
    <div role="status">
      {loading && <p className="settings-note">{history && history.range !== requested ? `Loading the ${rangeName(requested)}… Showing the ${rangeName(history.range)} until then.` : `Loading the ${rangeName(requested)}…`}</p>}
      {notice && <p className="settings-note">{notice}</p>}
    </div>
    {loadError && <div role="alert" className="adguard-history-error">
      <Banner tone="critical">The {rangeName(requested)} could not be loaded: {/[.!?]$/.test(loadError) ? loadError : `${loadError}.`}{history ? ` Showing the ${rangeName(history.range)}.` : ''}</Banner>
      <div className="settings-actions"><Button onClick={retry}>Retry loading history</Button></div>
    </div>}
    {conflict && <div role="alert"><Banner>Nothing was changed: {conflict}</Banner></div>}
    {failed && <div role="alert"><Banner>Last poll failed{history?.last_success_at != null ? ` (last success ${dateTimeMs(history.last_success_at)})` : ''}: {outcomes(canCheck, connection === 'unreadable')[failed]} Stored hours are kept.</Banner></div>}
    {history?.last_outcome === 'deferred' && <p className="settings-note">{deferredNote}</p>}
    {history && stored > 0 && <>
      <div className="adguard-history-chart">
        <h4>DNS queries per hour</h4>
        <TimeChart points={queries} window={chartWindow} label="DNS queries per hour" format={(value) => count(value)} floor="zero" height={160}
          colour="var(--accent)" summary={describe('DNS queries per hour', 'queries', history, (hour) => hour.queries)} />
      </div>
      <div className="adguard-history-chart">
        <h4>Blocked by filtering rules per hour</h4>
        <TimeChart points={blocked} window={chartWindow} label="Queries blocked by filtering rules per hour" format={(value) => count(value)} floor="zero" height={160}
          colour="var(--accent)" summary={describe('Queries blocked by filtering rules per hour', 'blocked', history, (hour) => hour.blocked)} />
      </div>
      <p className="settings-note adguard-history-footnote">Each point is one hour’s count, as AdGuard Home reported it; a gap is an hour with nothing stored.</p>
      {latest && <p className="settings-note">Latest stored hour, {hourSpan(latest.hour)}: {count(latest.queries)} queries, {count(latest.blocked)} blocked by filtering rules{latest.queries > 0 ? ` (${percent((latest.blocked / latest.queries) * 100, 1)} of that hour’s queries)` : ''}. {stored === 1 ? '1 stored hour' : `${decimal(stored)} stored hours`} in the {rangeName(shown)}.</p>}
      <details className="settings-disclosure adguard-history-data" onToggle={(event) => setTableOpen(event.currentTarget.open)}>
        <summary>View hourly data</summary>
        {tableOpen && <HourlyTable history={history} />}
      </details>
    </>}
    {emptyNote && <p className="settings-note">{emptyNote}</p>}
    {owner && history && mode === null && <div className="settings-actions" ref={actions}>
      {history.enabled
        ? <><Button disabled={busy} onClick={() => begin('off')}>Turn history off</Button><Button disabled={busy} onClick={() => begin('interval')}>Change interval</Button></>
        : <Button disabled={busy || connection !== 'configured' || connectionRevision == null} onClick={() => begin('on')}>Turn history on</Button>}
    </div>}
    {owner && history && !history.enabled && mode === null && (connection === 'none' || connection === 'unreadable') && <p className="settings-note">{connection === 'none'
      ? 'Save an AdGuard Home connection before turning history on.'
      : 'History can be turned on once the saved connection can be read.'}</p>}
    {owner && mode && <form className="integration-form" aria-label={mode.action === 'on' ? 'Turn history on' : mode.action === 'off' ? 'Turn history off' : 'Change poll interval'} onSubmit={(event) => void submit(event)}>
      {error && <div role="alert"><Banner tone="critical">{error}</Banner></div>}
      <p className="settings-note">{mode.action === 'off'
        ? `Polling stops. Hours already stored are kept until they are ${history?.retention_days ?? 90} days old.`
        : mode.action === 'on'
          ? `The controller reads the statistics of ${mode.endpoint ?? 'the saved AdGuard Home'} with the saved connection on this schedule and stores only completed hours, as hourly totals. Each poll asks for the last 24 hours. An AdGuard Home older than v0.107.72 cannot be asked for less, so each poll there reads its whole statistics window, up to 7 days of hours; a longer window answers per day, which is not stored.`
          : `Polls ${every(pollInterval)} from now on. Stored hours are kept.`}</p>
      <div ref={firstField} className="adguard-history-fields">
        {mode.action !== 'off' && <label className="adguard-history-interval">Poll interval
          <select value={pollInterval} disabled={busy} onChange={(event) => setPollInterval(Number(event.target.value))}>
            {intervals.map((option) => <option key={option.seconds} value={option.seconds}>{option.label}</option>)}
          </select>
        </label>}
        <Field label="Your controller password" type="password" required disabled={busy} value={password} autoComplete="current-password" onChange={(event) => setPassword(event.target.value)} />
      </div>
      <div className="settings-actions">
        <Button type="submit" kind="primary" disabled={busy}>{busy ? 'Saving…' : mode.action === 'on' ? 'Turn history on' : mode.action === 'off' ? 'Turn history off' : 'Save interval'}</Button>
        <Button disabled={busy} onClick={() => close()}>Cancel</Button>
      </div>
    </form>}
  </section>
}
