import { useCallback, useContext, useEffect, useRef, useState } from 'react'
import { api } from '../lib/api'
import type { Device, EventCursor, EventPage, EventRow } from '../lib/api'
import { eventLabel, ipv6RACondition } from '../lib/eventCondition'
import { Button, DetailsPopover, Notice, Status } from '../components/ui'
import { DataGrid } from '../components/DataGrid'
import { PageTabs } from '../components/PageTabs'
import { PanelSection, PropertyPanel, PropList, PropRow, usePanelMode } from '../components/PropertyPanel'
import { useColumnPrefs, useUrlFilters } from '../components/gridHooks'
import type { Column } from '../components/DataGrid'
import { calendarDay, clockTime, dateTime, dateTimeMs, decimal, duration, UNKNOWN } from '../lib/format'
import { focusSubjectRow, OpenPanelContext } from '../lib/pageHeading'
import { StateLine } from './InsightsState'
import './Insights.css'
import './Logs.css'

type EventScope = 'general' | 'audit'

/** The view, the list's filters and the open event, with their value on a bare URL (`/logs`). */
const LOG_FILTERS = { view: 'general', category: '', severity: '', event: '' }
const REFRESH_SECONDS = 10
const SCOPES: { id: EventScope; label: string; href: string }[] = [
  { id: 'general', label: 'General', href: '/logs' },
  { id: 'audit', label: 'Audit', href: '/logs?view=audit' },
]

function detailOf(event: EventRow): Record<string, unknown> | null {
  const detail = event.Detail
  return detail && typeof detail === 'object' && !Array.isArray(detail) ? detail as Record<string, unknown> : null
}

/** The human text an event carries, if any: router syslog and demo events put it in `message`. */
function messageOf(event: EventRow): string {
  const message = detailOf(event)?.message
  return typeof message === 'string' ? message.trim() : ''
}

/**
 * For an event without a message (audit and controller events): who acted, on
 * whom, what changed and how it ended, in plain words. Never a key=value dump;
 * the panel holds the stored detail in full.
 */
function summaryOf(event: EventRow): string {
  const detail = detailOf(event)
  if (!detail) return ''
  const text = (...keys: string[]) => {
    for (const key of keys) {
      const value = detail[key]
      if (typeof value === 'string' && value.trim() !== '') return value.trim()
      if (typeof value === 'number' && Number.isFinite(value)) return String(value)
    }
    return ''
  }
  const actor = text('actor', 'actor_username', 'username', 'user')
  const target = text('target_username')
  const from = text('from')
  const to = text('to')
  const known = [
    actor && `by ${actor}`,
    target && `for ${target}`,
    from && to ? `${from} → ${to}` : '',
    text('outcome', 'state', 'result', 'status'),
    text('summary', 'reason', 'error'),
  ].filter(Boolean)
  if (known.length) return known.join(' · ')
  // None of those keys: the first one or two plain values, a text as itself and a set flag as its name
  // ("lldp", "unchanged"). A bare number says nothing without its key, so it is left to the panel.
  const plain: string[] = []
  for (const [key, value] of Object.entries(detail)) {
    if (typeof value === 'string' && value.trim() !== '') plain.push(value.trim())
    else if (value === true) plain.push(key.replace(/_/g, ' '))
    if (plain.length === 2) break
  }
  return plain.join(' · ')
}

/** Info carries no mark; warning and error carry a dot and a word (design direction, Logs). */
function Severity({ value }: { value: string }) {
  if (value === 'error') return <Status value="error" word="Error" tone="critical" />
  if (value === 'warning') return <Status value="warning" word="Warning" tone="warning" />
  if (value === 'info' || value === '') return null
  return <span>{value}</span>
}

// Router clocks can exceed JavaScript's date range; keep the rest of the log readable.
const validTime = (ts: number) => Number.isFinite(new Date(ts * 1000).getTime())
const isoTime = (ts: number) => validTime(ts) ? new Date(ts * 1000).toISOString() : UNKNOWN

/**
 * Insights → Logs: General and Audit events as one table whose row is the
 * target. A row opens the event in the property panel.
 *
 * Fetches its own page rather than being handed one. Filtering and paging are
 * server-side, so a parent that pre-fetched a fixed window could only ever hand
 * this screen the wrong rows: filtering that window client-side selects from
 * the newest N events overall instead of the newest N matching, which shows an
 * empty "errors" view on a controller that has plenty of them.
 *
 * The filter counts come from an aggregate over the whole table (UI-SPEC §5),
 * never from the page on screen.
 */
export function Logs({ onConfigureIPv6 }: { onConfigureIPv6?: () => void }) {
  // The view, its applied filters and the open event live in the URL.
  const [{ view, category, severity, event: eventParam }, setFilters] = useUrlFilters(LOG_FILTERS)
  const scope: EventScope = view === 'audit' ? 'audit' : 'general'
  const [limit, setLimit] = useState(100)
  const [before, setBefore] = useState<EventCursor | null>(null)
  const [history, setHistory] = useState<(EventCursor | null)[]>([])
  const [loaded, setLoaded] = useState<{ query: string; page: EventPage; at: number } | null>(null)
  const [failure, setFailure] = useState<{ query: string; message: string } | null>(null)
  const requestGeneration = useRef(0)
  const inFlight = useRef<{ query: string; generation: number } | null>(null)
  const [colPrefs, setColPrefs] = useColumnPrefs('logs')
  // Only to turn a device id into a name. Fetched once: the log reloads every
  // 10s and the roster does not change on that timescale.
  const [devices, setDevices] = useState<Device[]>([])
  const pageRef = useRef<HTMLDivElement>(null)

  // Bind every response to the exact query that started it. A periodic refresh
  // can still be in flight when an operator changes a filter; without both the
  // generation check and the query tag, that older response can replace the
  // filtered page after the newer response has rendered.
  const query = JSON.stringify([scope, limit, before?.ts, before?.id, category, severity])
  const load = useCallback(async () => {
    // Do not start another refresh for the same query while one is unresolved.
    // Otherwise every 10s tick invalidates the previous generation, and an API
    // that consistently takes longer than 10s can never publish a response.
    if (inFlight.current?.query === query) return
    const generation = ++requestGeneration.current
    inFlight.current = { query, generation }
    try {
      const page = await api.events({ scope, limit, before, category, severity })
      if (generation !== requestGeneration.current) return
      setLoaded({ query, page, at: Math.floor(Date.now() / 1000) })
      setFailure(null)
    } catch (e) {
      if (generation !== requestGeneration.current) return
      // A same-query refresh keeps its last good page. A different query's
      // cached page is hidden below: showing it would claim those rows match
      // filters they were never fetched with.
      setFailure({ query, message: e instanceof Error ? e.message : String(e) })
    } finally {
      if (inFlight.current?.generation === generation) inFlight.current = null
    }
  }, [scope, limit, before, category, severity, query])

  useEffect(() => {
    load()
    const t = setInterval(load, REFRESH_SECONDS * 1000)
    return () => {
      clearInterval(t)
      // Invalidate a request from the previous filter even in the small window
      // before the next effect starts its replacement request.
      requestGeneration.current++
      // The request itself may still finish, but it is now obsolete. Clearing
      // this marker lets the next query start immediately and also keeps React
      // StrictMode's setup-cleanup-setup cycle from waiting for the old call.
      inFlight.current = null
    }
  }, [load])

  useEffect(() => {
    // A failure here costs the Device column its names, not its answers — the
    // row falls back to the id — so it is not surfaced as an error over the log.
    api.devices().then((r) => setDevices(r.devices)).catch(() => {})
  }, [])

  const resetPage = () => {
    setBefore(null)
    setHistory([])
  }

  // A keyset cursor belongs to one exact filter. Reusing it after a filter
  // change would skip the newer matching rows that preceded that cursor.
  const setFilter = (key: 'category' | 'severity') => (v: string) => {
    setFilters({ [key]: v, event: '' })
    resetPage()
  }

  const selectScope = (next: string) => {
    setFilters({ view: next === 'audit' ? 'audit' : '', category: '', severity: '', event: '' })
    resetPage()
  }

  // Never label rows from one query with another query's active filters. The
  // last page remains cached for a same-query refresh failure, but is not a
  // valid answer while a different filter/page is loading.
  const page = loaded?.query === query ? loaded.page : null
  const coverage = page?.coverage ?? {
    complete: false, expected_devices: 0, observed_devices: 0,
    gaps: ['router log coverage was not reported by this controller response'],
  }
  // Stored cursors count as observed even when stale. Only the API's explicit
  // retained-continuity reason proves these gaps are entirely historical.
  const historyGapsOnly = coverage.gaps.length > 0 && coverage.gaps.every((gap) =>
    gap.startsWith('router log continuity has a retained gap on '))
  const rows = page?.events ?? []
  const ipv6RAConditions = (page?.conditions ?? []).filter((condition) => condition.state === 'recent')
  const ipv6RAOccurrences = ipv6RAConditions.reduce((total, condition) => total + condition.occurrences, 0)
  const deviceLabel = (deviceID: number | null) => {
    if (deviceID == null) return 'Unidentified router'
    return devices.find((device) => device.id === deviceID)?.name ?? `Device ${deviceID}`
  }
  const deviceName = (deviceID: number | null) =>
    deviceID == null ? '' : devices.find((d) => d.id === deviceID)?.name ?? `device ${deviceID}`
  const ipv6RARouters = Array.from(new Set(ipv6RAConditions.map((condition) => deviceLabel(condition.device_id))))
  const clockSkews = scope === 'general'
    ? (page?.router_clocks ?? []).filter((clock) => Math.abs(clock.offset_seconds) >= 5 * 60)
    : []
  const clockSkewSummary = clockSkews.map((clock) =>
    `${deviceLabel(clock.device_id)} is ${clock.offset_seconds > 0 ? 'ahead' : 'behind'} by about ${duration(Math.abs(clock.offset_seconds))}`,
  ).join('; ')
  const err = failure?.query === query ? failure.message : ''
  const loading = page === null && err === ''

  // The open event: its id in the URL; the row on this page draws it at once, the exact record replaces it.
  const mode = usePanelMode()
  const openID = /^\d+$/.test(eventParam) ? Number(eventParam) : null
  const openRow = openID == null ? undefined : rows.find((row) => row.ID === openID)
  const [focusRequest, setFocusRequest] = useState(0)
  const shownEvent = useRef<number | null>(null)
  if (openID != null) shownEvent.current = openID
  const panelOpen = useRef(openID != null)
  panelOpen.current = openID != null
  const openEvent = useCallback((id: number) => setFilters({ event: String(id) }), [setFilters])
  const closeEvent = useCallback(() => setFilters({ event: '' }), [setFilters])
  const focusRow = useCallback(() => {
    const root = pageRef.current
    if (!root) return false
    const own = root.querySelector<HTMLElement>(`[data-event="${shownEvent.current}"]`)?.closest<HTMLElement>('tr[data-row]')
    return focusSubjectRow(root, own ?? null, panelOpen.current)
  }, [])
  const [order, setOrder] = useState<number[]>([])
  const onOrder = useCallback((drawn: EventRow[]) => setOrder(drawn.map((row) => row.ID)), [])
  const at = openID == null ? -1 : order.indexOf(openID)
  const step = (delta: -1 | 1) => {
    const target = order[at + delta]
    return at < 0 || target === undefined ? undefined : () => openEvent(target)
  }

  const columns: Column<EventRow>[] = [
    {
      key: 'event', header: 'Event',
      render: (e) => {
        const condition = ipv6RACondition(e)
        return <span data-event={e.ID}>
          {condition ? `${eventLabel(e)} · ${decimal(condition.occurrences)} occurrence${condition.occurrences === 1 ? '' : 's'}` : e.Event}
        </span>
      },
    },
    {
      key: 'ts', header: 'Time', width: 96, required: true,
      // The date stands in the group row above; it is repeated here, visually hidden, because that row is not read out.
      render: (e) => <span className="logs-time" title={isoTime(e.TS)}>
        {validTime(e.TS) ? <>{clockTime(e.TS)}<span className="dg-sr-only">, {calendarDay(e.TS)}</span></> : UNKNOWN}
      </span>,
      sortBy: (e) => e.TS,
    },
    { key: 'sev', header: 'Severity', kind: 'state', width: 104, render: (e) => <Severity value={e.Severity} /> },
    {
      key: 'message', header: 'Message', width: 320,
      render: (e) => {
        const message = messageOf(e)
        return message ? <span className="logs-message">{message}</span> : <span className="logs-summary">{summaryOf(e)}</span>
      },
    },
    { key: 'device', header: 'Device', kind: 'name', width: 168, render: (e) => deviceName(e.DeviceID) },
    // A chip filters by it; the column goes first when the table is narrower than 1024 px.
    { key: 'cat', header: 'Category', width: 104, priority: 3, render: (e) => e.Category },
  ]

  const openPanelRow = openRow ?? null

  return (
    <div ref={pageRef} className="logs-page">
      <PageTabs label="Event views" idPrefix="logs" current={scope} onSelect={selectScope} tabs={SCOPES} />
      <div className="logs-content" role="tabpanel" id="logs-panel" aria-labelledby={`logs-tab-${scope}`}>
        {scope === 'general' && (
          <p className="insights-caveat logs-caveat">
            <span>Controller events, router syslog and hostapd association events.</span>
            <DetailsPopover triggerLabel="What is not collected?" title="General event sources" className="insights-why" panelClassName="insights-why-panel">
              <p>Packet-flow/NFLOG, GeoIP and application identity are not collected in this phase; blank enrichment fields mean unavailable, not no traffic.</p>
            </DetailsPopover>
          </p>
        )}
        {scope === 'audit' && (
          <p className="insights-caveat logs-caveat"><span>What accounts did through the controller. Only administrators can read the audit log.</span></p>
        )}
        {scope === 'general' && page && !coverage.complete && (
          <Notice
            compact
            tone={historyGapsOnly ? 'accent' : 'warning'}
            component="Router log coverage"
            summary={(
              <div role="status">
                {historyGapsOnly
                  ? 'Current collection is up to date. Some earlier log history is unavailable.'
                  : 'Some router log coverage is missing or out of date.'}
              </div>
            )}
            details={(
              <div className="logs-notice-details">
                <p>
                  {coverage.observed_devices} of {coverage.expected_devices} expected routers
                  have stored coverage evidence. “No events” cannot be confirmed for the
                  unverified intervals below. Router logs remain bounded.
                </p>
                {coverage.gaps.length > 0
                  ? <ul>{coverage.gaps.map((gap) => <li key={gap}>{gap}</li>)}</ul>
                  : <p>The controller response did not include a per-router explanation.</p>}
                {historyGapsOnly ? (
                  <p>
                    The controller could not bridge an earlier interval in the router logs.
                    Current successful reads do not reconstruct that interval. Keep the
                    controller running and the router reachable to reduce new gaps; if gaps
                    recur, review unusually high log volume. Collection continues normally;
                    the retained-gap indicator expires 24 hours after the last discontinuity
                    if no new gap occurs.
                  </p>
                ) : (
                  <p>
                    Open the named router in Devices and review its connection and
                    “What the controller cannot read here.” Restore connectivity if it is
                    offline; review controller access only for a reported permission denial.
                    Collection retries on the normal polling cycle. Check again refreshes
                    this view, not the router. Any earlier retained gaps remain historical
                    limits even after collection recovers.
                  </p>
                )}
              </div>
            )}
            actions={!historyGapsOnly ? <Button onClick={() => void load()}>Check again</Button> : undefined}
            closedLabel="More information about log coverage"
            openLabel="Hide log coverage information"
          />
        )}
        {clockSkews.length > 0 && (
          <Notice
            compact
            popoverDetails
            component="Router clock"
            summary={(
              <div role="status">
                <strong>{decimal(clockSkews.length)} router clock{clockSkews.length === 1 ? ' differs' : 's differ'} from the controller.</strong>{' '}
                {clockSkewSummary}. General events remain ordered by router source time.
              </div>
            )}
            details={(
              <div>
                This warning comes from a fresh UTC clock measurement, not from how long
                a log entry took to reach the controller. In the router’s LuCI interface,
                open System → System → Time Synchronization, enable the NTP client and
                confirm it has reachable time servers. Then wait for the next device poll.
                Existing event timestamps are retained and are not rewritten.
              </div>
            )}
            closedLabel="More information about event time"
            openLabel="Hide event time information"
          />
        )}
        {scope === 'general' && ipv6RAConditions.length > 0 && (
          <Notice
            tone="warning"
            compact
            popoverDetails
            component="IPv6 router advertisements"
            summary={(
              <div role="status">
                <strong>Affected: {ipv6RARouters.join(', ')}</strong>.{' '}
                LAN IPv6 advertisements have no usable upstream route. IPv4 is unaffected.
              </div>
            )}
            details={(
              <div className="ipv6-warning-details">
                <p>
                  <strong>{decimal(ipv6RAOccurrences)} reported occurrence{ipv6RAOccurrences === 1 ? '' : 's'}</strong>{' '}
                  {ipv6RAOccurrences === 1 ? 'is' : 'are'} condensed into{' '}
                  {decimal(ipv6RAConditions.length)} current condition record{ipv6RAConditions.length === 1 ? '' : 's'}.
                  {' '}This status is independent of the selected filters and page. Repeats
                  increment the occurrence count instead of creating a full event row.
                  Once current router-log collection stays quiet, this banner clears while
                  the retained event remains available as history.
                </p>
                <div className="ipv6-warning-solutions">
                  <section>
                    <strong>Keep IPv6</strong>
                    <span>
                      Edit the primary management network (usually <code>lan</code>),
                      choose Prefix delegation, then Preview and Apply. oonfeeWRT updates
                      conventional upstream IPv6 sections and serves the delegated prefix
                      on that LAN.
                    </span>
                  </section>
                  <section>
                    <strong>Do not use IPv6 on this LAN</strong>
                    <span>
                      Edit the primary management network (usually <code>lan</code>),
                      choose Disabled, then Preview and Apply. oonfeeWRT disables IPv6 on
                      conventional upstream sections plus LAN router advertisements,
                      DHCPv6 and NDP while leaving IPv4 active.
                    </span>
                  </section>
                </div>
                <p>
                  Router managed leaves current IPv6 option values and supporting rules
                  already owned by oonfeeWRT in place, then stops changing those values.
                  It will not clear this condition by itself or restore values from before
                  an earlier Apply. IPv6 modes on other managed VLANs are LAN-only.
                  {' '}Custom and multi-WAN policy remains router-managed.
                </p>
              </div>
            )}
            actions={onConfigureIPv6 && <Button kind="primary" onClick={onConfigureIPv6}>Review IPv6 and Apply</Button>}
            closedLabel="More information about this IPv6 warning"
            openLabel="Hide IPv6 warning information"
          />
        )}
        <DataGrid
          tableLabel={`${scope === 'audit' ? 'Audit' : 'General'} events`}
          noun="events"
          count={page && page.total > 0 ? `${decimal(page.total)} ${page.total === 1 ? 'event' : 'events'}` : undefined}
          totalRows={page?.total}
          rowOffset={history.length * limit}
          rows={rows}
          columns={columns}
          prefs={colPrefs}
          onPrefsChange={setColPrefs}
          rowKey={(e) => `event-${e.ID}`}
          onRowClick={(e) => { openEvent(e.ID); setFocusRequest((n) => n + 1) }}
          group={{ of: (e) => validTime(e.TS) ? calendarDay(e.TS) : UNKNOWN, label: (e) => validTime(e.TS) ? calendarDay(e.TS) : UNKNOWN, column: 'ts' }}
          filters={{
            counted: 'all',
            fields: [
              { key: 'severity', label: 'Severity', options: page?.facets.severity ?? [], selected: severity, onChange: setFilter('severity') },
              { key: 'category', label: 'Category', options: page?.facets.category ?? [], selected: category, onChange: setFilter('category') },
            ],
          }}
          status={{
            loading,
            error: err,
            onRetry: () => void load(),
            loadedAt: page ? loaded?.at : undefined,
            staleAfter: 2 * REFRESH_SECONDS,
          }}
          paging={page ? {
            total: page.total,
            limit,
            offset: history.length * limit,
            onLimit: (next) => {
              setLimit(next)
              resetPage()
            },
            onPrevious: history.length > 0 ? () => {
              setBefore(history[history.length - 1] ?? null)
              setHistory((current) => current.slice(0, -1))
            } : undefined,
            onNext: page.next_before ? () => {
              setHistory((current) => [...current, before])
              setBefore(page.next_before ?? null)
            } : undefined,
          } : undefined}
          list={{ state: 'sev', facts: ['ts', 'device'] }}
          panel={{
            key: openID == null ? null : `event-${openID}`,
            docked: mode === 'docked',
            onFollow: (e) => openEvent(e.ID),
            onClose: closeEvent,
            onOrder,
          }}
          empty={scope === 'audit'
            ? 'No audit events yet.'
            : coverage.complete
              ? 'No general events were observed.'
              : 'General event coverage is incomplete; an empty result is not proven.'}
        />
      </div>
      {openID != null && (
        <EventPanel
          id={openID}
          row={openPanelRow}
          deviceName={deviceName}
          onPrevious={step(-1)}
          onNext={step(1)}
          onClose={closeEvent}
          focusRow={focusRow}
          focusRequest={focusRequest}
        />
      )}
    </div>
  )
}

/**
 * One event in the property panel: its message, every fact the controller
 * holds for it, and the stored detail in full. The row on the page draws it
 * at once; the exact record (`GET /events/{id}`) replaces it when it arrives.
 */
function EventPanel({
  id, row, deviceName, onPrevious, onNext, onClose, focusRow, focusRequest,
}: {
  id: number
  row: EventRow | null
  deviceName: (deviceID: number | null) => string
  onPrevious?: () => void
  onNext?: () => void
  onClose: () => void
  focusRow: () => boolean
  focusRequest: number
}) {
  const [exact, setExact] = useState<{ id: number; event: EventRow } | null>(null)
  const [error, setError] = useState<{ id: number; message: string } | null>(null)
  useEffect(() => {
    let current = true
    api.eventDetail(id)
      .then((event) => { if (current) { setExact({ id, event }); setError(null) } })
      .catch((cause) => { if (current) setError({ id, message: cause instanceof Error ? cause.message : String(cause) }) })
    return () => { current = false }
  }, [id])
  const event = exact?.id === id ? exact.event : row
  const failed = error?.id === id ? error.message : ''

  const name = event ? `${eventLabel(event)} · event ${event.ID}` : `Event ${id}`
  const reportOpen = useContext(OpenPanelContext)
  const close = useRef(onClose)
  close.current = onClose
  useEffect(() => { reportOpen({ name, close: () => close.current() }) }, [name, reportOpen])
  useEffect(() => () => reportOpen(null), [reportOpen])

  const endpoint = (ip: string, port: number | null) => ip && port != null ? `${ip}:${port}` : ip
  const facts: [string, string][] = event == null ? [] : ([
    ['Time', validTime(event.TS) ? dateTime(event.TS, { seconds: true }) : UNKNOWN],
    ['ISO 8601 (UTC)', isoTime(event.TS)],
    ['Ingested', dateTimeMs(event.IngestedAt, { seconds: true })],
    ['Severity', event.Severity],
    ['Category', event.Category],
    ['Device', deviceName(event.DeviceID)],
    ['Source', event.Source],
    ['Source identity', [event.SourceBoot, event.SourceID].filter(Boolean).join(' · ')],
    ['Client', event.ClientMAC],
    ['Action', event.Action],
    ['Direction', event.Direction],
    ['Interfaces', [event.InIface, event.OutIface].filter(Boolean).join(' → ')],
    ['Endpoints', [endpoint(event.SrcIP, event.SrcPort), endpoint(event.DstIP, event.DstPort)].filter(Boolean).join(' → ')],
    ['Zones', [event.ZoneIn, event.ZoneOut].filter(Boolean).join(' → ')],
    ['Policy', event.PolicyID == null ? '' : String(event.PolicyID)],
  ] as [string, string][]).filter(([, value]) => value !== '')
  const message = event ? messageOf(event) : ''
  const explanation = event ? detailOf(event)?.explanation : undefined

  return (
    <PropertyPanel
      name={name}
      meta={event && (event.Severity === 'warning' || event.Severity === 'error') ? <Severity value={event.Severity} /> : undefined}
      stepper={{ noun: 'event', onPrevious, onNext }}
      onClose={onClose}
      focusRow={focusRow}
      focusRequest={focusRequest}
    >
      {!event && !failed && <p className="panel-vitals-note" role="status">Loading event detail…</p>}
      {failed && <StateLine tone="critical">{failed}</StateLine>}
      {message && <PanelSection title="Message"><p className="logs-panel-message">{message}</p></PanelSection>}
      {typeof explanation === 'string' && <PanelSection title="What this means"><p className="logs-panel-message">{explanation}</p></PanelSection>}
      {event && <PanelSection title="Event">
        <PropList>
          {facts.map(([label, value]) => <PropRow key={label} label={label} copy={label === 'Client'}>{value}</PropRow>)}
        </PropList>
      </PanelSection>}
      {event && <PanelSection title="Stored detail">
        <pre className="logs-panel-detail">{JSON.stringify(event.Detail ?? {}, null, 2)}</pre>
      </PanelSection>}
    </PropertyPanel>
  )
}
