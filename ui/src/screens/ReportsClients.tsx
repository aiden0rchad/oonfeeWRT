import { useEffect, useMemo, useState } from 'react'
import { api } from '../lib/api'
import type { ClientReport, ClientReportRow, RoamPair, RoamReport, RoamRow } from '../lib/api'
import { DataGrid } from '../components/DataGrid'
import type { Column, ListCell } from '../components/DataGrid'
import { DetailsPopover, Unknown } from '../components/ui'
import { useColumnPrefs, useUrlFilters } from '../components/gridHooks'
import { dateTime, decimal, duration, percent } from '../lib/format'

/** The client report of one period and refresh, or why it failed; `key` says which request it answers. */
export interface ClientReportState { key: string; report?: ClientReport; error?: string }

const at = (ms: number) => <time dateTime={new Date(ms).toISOString()}>{dateTime(ms / 1000)}</time>
const clientLabel = (name: string, mac: string) => name || mac
const count = (n: number, one: string, many: string) => `${decimal(n)}\u00a0${n === 1 ? one : many}`

/** Where the retained history starts and whether retention reaches into the period: the same two notes both
 *  sections carry, so no figure is read without the time it could not see. The start alone never claims the
 *  period was read whole: a break inside it is unobserved time, which each client's coverage shows. */
function HistoryNotes({ historyStartMS, prunedThroughMS, truncated, from }: {
  historyStartMS: number | null; prunedThroughMS: number | null; truncated: boolean; from: number
}) {
  return <>
    <p className="insights-caveat">
      {historyStartMS == null
        ? <span>No association history yet: it is recorded from each router&apos;s log from this version on.</span>
        : historyStartMS > from * 1000
          ? <span>Counted from the earliest router log kept, {at(historyStartMS)}; earlier time is not observed.</span>
          : <span>The earliest router log kept is from {at(historyStartMS)}. Time in the period when a router&apos;s log
            was not read without a break is not observed.</span>}
    </p>
    {truncated && prunedThroughMS != null && <p className="insights-state">
      <span className="insights-dot" data-tone="warning" aria-hidden="true" />
      <span>Retention has removed association history up to {at(prunedThroughMS)} (30 days or 200,000 events, oldest
        first); time before it is a gap, not counted as present or away.</span>
    </p>}
  </>
}

/** Availability per client (Reports): presence from Wi-Fi association history, with coverage and the truncation flag. */
export function ClientAvailabilitySection({ state, from, onRetry }: { state: ClientReportState | null; from: number; onRetry: () => void }) {
  const [search, setSearch] = useState('')
  const [colPrefs, setColPrefs] = useColumnPrefs('reports-clients')
  const report = state?.report
  const needle = search.trim().toLowerCase()
  const rows = useMemo(() => (report?.clients ?? []).filter((row) =>
    !needle || row.name.toLowerCase().includes(needle) || row.mac.includes(needle)), [report, needle])
  const measured = (row: ClientReportRow) => row.state === 'measured'
  const periodMS = report ? (report.to - report.from) * 1000 : 0

  const columns: Column<ClientReportRow>[] = [
    {
      key: 'client', header: 'Client', required: true, sortBy: (row) => clientLabel(row.name, row.mac).toLowerCase(),
      render: (row) => <>{clientLabel(row.name, row.mac)}{row.name && <span className="dg-sr-only">, {row.mac}</span>}</>,
    },
    {
      key: 'availability', header: 'Availability', kind: 'number', width: 128,
      sortBy: (row) => row.availability.value ?? -1, sortLast: (row) => row.availability.value == null,
      render: (row) => <Availability row={row} />,
    },
    {
      key: 'coverage', header: 'Coverage', kind: 'number', width: 200,
      sortBy: (row) => row.availability.observed_ms, sortLast: (row) => !measured(row),
      render: (row) => <Coverage row={row} periodMS={periodMS} />,
    },
    {
      key: 'roams', header: 'Recorded roams', kind: 'number', width: 136,
      sortBy: (row) => row.roams, sortLast: (row) => !measured(row),
      render: (row) => measured(row) ? <Roams row={row} /> : <span className="reports-muted">—</span>,
    },
    {
      key: 'disconnects', header: 'Disconnects', kind: 'number', width: 112,
      sortBy: (row) => row.disconnects, sortLast: (row) => !measured(row),
      render: (row) => measured(row) ? decimal(row.disconnects) : <span className="reports-muted">—</span>,
    },
    { key: 'mac', header: 'MAC address', kind: 'mac', defaultHidden: true, render: (row) => row.mac, sortBy: (row) => row.mac },
  ]
  const coverageFact: ListCell<ClientReportRow> = { header: 'Coverage', render: (row) => measured(row) ? <>Coverage <Coverage row={row} periodMS={periodMS} /></> : <Coverage row={row} periodMS={periodMS} /> }
  // Below 720 px the Columns picker is gone, so the row says both counts and a disclosure holds the MAC address.
  const countsFact: ListCell<ClientReportRow> = {
    header: 'Recorded roams and disconnects',
    render: (row) => <span className="reports-coverage">
      {measured(row) && <>
        <span className="reports-nowrap">{count(row.roams, 'recorded roam', 'recorded roams')}{row.fast_roams > 0 && <span className="reports-interval"> ({decimal(row.fast_roams)} fast)</span>}</span>
        <span className="reports-interval"> · </span>
        <span className="reports-nowrap">{count(row.disconnects, 'disconnect', 'disconnects')}</span>{' '}
      </>}
      <DetailsPopover triggerLabel="Details" triggerAriaLabel={`Details of ${clientLabel(row.name, row.mac)}`}
        openTriggerAriaLabel={`Hide details of ${clientLabel(row.name, row.mac)}`} title={`Details · ${clientLabel(row.name, row.mac)}`}>
        <dl className="reports-client-details">
          <dt>MAC address</dt><dd>{row.mac}</dd>
          <dt>Recorded roams</dt><dd>{measured(row) ? decimal(row.roams) : '—'}</dd>
          <dt>Disconnects</dt><dd>{measured(row) ? decimal(row.disconnects) : '—'}</dd>
        </dl>
      </DetailsPopover>
    </span>,
  }

  return <section className="reports-section reports-clients" aria-labelledby="reports-clients-title">
    <h2 id="reports-clients-title">Clients</h2>
    {report && <div className="reports-router-notes">
      <p className="insights-caveat">
        <span>Availability is the share of a Wi-Fi client&apos;s coverage it was associated. Coverage is the time its
          presence could be read from the routers&apos; logs; the rest of the period is unobserved and left out, never
          counted as away. A roam from one access point to another counts as present. Wired clients read Unknown, never
          away.</span>
      </p>
      <HistoryNotes historyStartMS={report.history_start_ms} prunedThroughMS={report.pruned_through_ms} truncated={report.truncated} from={from} />
      {report.clients_truncated && <p className="insights-state">
        <span className="insights-dot" data-tone="warning" aria-hidden="true" />
        <span>More clients than one report holds: those with association history are listed first, and the rest are left out.</span>
      </p>}
    </div>}
    <DataGrid
      tableLabel="Client availability"
      noun="clients"
      rows={rows}
      columns={columns}
      rowKey={(row) => row.mac}
      prefs={colPrefs}
      onPrefsChange={setColPrefs}
      totalRows={rows.length}
      search={report && report.clients.length > 0 ? { value: search, onChange: setSearch, label: 'Filter clients' } : undefined}
      status={{ loading: !state, error: state?.error, onRetry }}
      empty={needle ? <>No client matches “{search.trim()}”.</> : <>No clients yet. Clients appear once a router has seen them.</>}
      list={{ state: 'availability', facts: [coverageFact, countsFact] }}
      rowsWrap={(row) => `${row.name}|${row.mac}|${row.state}|${row.availability.value}|${row.availability.observed_ms}|${periodMS}|${row.roams}|${row.fast_roams}|${row.disconnects}`}
    />
  </section>
}

function Availability({ row }: { row: ClientReportRow }) {
  // The trigger is the cell's own child, so a finger's 44 px target is not clipped by the cell (tokens.css).
  if (row.state !== 'measured') return <Unknown why={row.reason ?? 'No Wi-Fi association line is retained for this client'} label="Unknown" />
  if (row.availability.value == null) return <span className="reports-muted">No observed time</span>
  return <span className="reports-value">{percent(row.availability.value * 100, 2)}</span>
}

/** The time a client's presence could be read, out of the whole selected period: the balance is unobserved. */
function Coverage({ row, periodMS }: { row: ClientReportRow; periodMS: number }) {
  if (row.state !== 'measured') return <span className="reports-muted">—</span>
  const observed = row.availability.observed_ms
  return <span className="reports-coverage">
    <span className="reports-nowrap">{observed > 0 ? duration(observed / 1000) : '0 min'}</span>{' '}
    <span className="reports-nowrap reports-interval">observed of {duration(periodMS / 1000)}</span>
  </span>
}

function Roams({ row }: { row: ClientReportRow }) {
  return <span className="reports-coverage">
    <span className="reports-nowrap">{decimal(row.roams)}</span>
    {row.fast_roams > 0 && <>{' '}<span className="reports-nowrap reports-interval">({decimal(row.fast_roams)} fast)</span></>}
  </span>
}

const side = (name: string, iface: string) => <>{name}{iface && <span className="reports-interval"> · {iface}</span>}</>

/** The fleet-wide roaming timeline (Reports): roams per access-point pair, and the newest roams one by one. */
export function RoamingSection({ from, to, revision, clients, onRetry }: {
  from: number; to: number; revision: number; clients: ClientReportRow[]; onRetry: () => void
}) {
  const [{ roamer }, setQuery] = useUrlFilters({ roamer: '' })
  const key = `${from}|${to}|${revision}|${roamer}`
  const [loaded, setLoaded] = useState<{ key: string; report?: RoamReport; error?: string } | null>(null)
  const state = loaded?.key === key ? loaded : null

  useEffect(() => {
    let active = true
    Promise.resolve().then(() => api.roamReport(from, to, roamer)).then((report) => {
      if (report.from !== from || report.to !== to || !Array.isArray(report.roams) || !Array.isArray(report.pairs)) {
        throw new Error('The controller returned a different report')
      }
      if (active) setLoaded({ key, report })
    }).catch((e: unknown) => {
      if (active) setLoaded({ key, error: e instanceof Error ? e.message : String(e) })
    })
    return () => { active = false }
  }, [from, to, roamer, key])

  // The picker offers the clients this period saw roam; a client from a shared link stays selectable.
  const roamers = clients.filter((row) => row.roams > 0)
  const options = roamer && !roamers.some((row) => row.mac === roamer)
    ? [...roamers, { mac: roamer, name: '' } as ClientReportRow] : roamers
  const report = state?.report

  const pairColumns: Column<RoamPair>[] = [
    {
      key: 'pair', header: 'Access points', required: true,
      render: (pair) => <>{pair.from_name} → {pair.to_name}</>,
    },
    { key: 'roams', header: 'Roams', kind: 'number', width: 96, sortBy: (pair) => pair.roams, render: (pair) => decimal(pair.roams) },
    { key: 'fast', header: 'Fast transition', kind: 'number', width: 128, sortBy: (pair) => pair.fast, render: (pair) => decimal(pair.fast) },
  ]
  const pairFact: ListCell<RoamPair> = { header: 'Fast transition', render: (pair) => `${decimal(pair.fast)} by fast transition` }
  const pairTotal: ListCell<RoamPair> = { header: 'Roams', render: (pair) => count(pair.roams, 'roam', 'roams') }

  const roamColumns: Column<RoamRow>[] = [
    {
      key: 'client', header: 'Client', required: true,
      render: (roam) => <>{clientLabel(roam.client_name, roam.client_mac)}<span className="dg-sr-only">, {dateTime(roam.at_ms / 1000, { seconds: true })}</span></>,
    },
    { key: 'time', header: 'Time', kind: 'age', width: 152, render: (roam) => dateTime(roam.at_ms / 1000, { seconds: true }) },
    { key: 'from', header: 'From', width: 168, render: (roam) => side(roam.from_name, roam.from_iface) },
    { key: 'to', header: 'To', width: 168, render: (roam) => side(roam.to_name, roam.to_iface) },
    // A logged auth_alg=ft proves a fast transition; a line without it proves only that none was logged.
    { key: 'kind', header: 'Kind', kind: 'state', width: 200, render: (roam) => roam.fast_transition ? 'Fast transition' : 'No fast transition logged' },
  ]
  const routeFact: ListCell<RoamRow> = { header: 'Access points', wide: true, render: (roam) => <>{side(roam.from_name, roam.from_iface)} → {side(roam.to_name, roam.to_iface)}</> }
  // In a list row the kind goes on the time line, which wraps at enlarged text; the state slot does not.
  const timeFact: ListCell<RoamRow> = {
    header: 'Time and kind',
    render: (roam) => <>{dateTime(roam.at_ms / 1000, { seconds: true })}<span className="reports-interval"> · {roam.fast_transition ? 'Fast transition' : 'No fast transition logged'}</span></>,
  }

  return <section className="reports-section reports-roaming" aria-labelledby="reports-roaming-title">
    <h2 id="reports-roaming-title">Roaming</h2>
    {report && <div className="reports-router-notes">
      <p className="insights-caveat">
        <span>A roam is a client joining another access point (or another radio of the same one) while still associated
          to the last, or within 30 seconds of leaving it, read from the routers&apos; logs about once a minute. Fast
          transition is 802.11r, as hostapd logged it.</span>
      </p>
      <HistoryNotes historyStartMS={report.history_start_ms} prunedThroughMS={report.pruned_through_ms} truncated={report.truncated} from={from} />
    </div>}
    <label className="reports-select-control">
      <span>Client</span>
      <select aria-label="Client" value={roamer} disabled={options.length === 0 && !roamer}
        onChange={(event) => setQuery({ roamer: event.target.value })}>
        <option value="">All clients</option>
        {options.map((row) => <option key={row.mac} value={row.mac}>{clientLabel(row.name, row.mac)}</option>)}
      </select>
    </label>
    <h3 className="reports-subheading">Roams by access-point pair</h3>
    <DataGrid
      tableLabel="Roams by access-point pair"
      noun="access-point pairs"
      rows={report?.pairs ?? []}
      columns={pairColumns}
      rowKey={(pair) => `${pair.from_device_id}>${pair.to_device_id}`}
      count={report ? count(report.total, 'roam', 'roams') : undefined}
      status={{ loading: !state, error: state?.error, onRetry }}
      empty={<>No roams recorded in this period.</>}
      list={{ state: pairTotal, facts: [pairFact] }}
    />
    {report && report.roams.length > 0 && <h3 className="reports-subheading">Roaming timeline</h3>}
    {report && report.roams.length > 0 && <DataGrid
      tableLabel="Roaming timeline"
      noun="roams"
      rows={report.roams}
      columns={roamColumns}
      rowKey={(roam) => `${roam.at_ms}|${roam.client_mac}|${roam.to_device_id}|${roam.to_iface}`}
      count={report.total > report.roams.length ? `Newest ${decimal(report.roams.length)} of ${decimal(report.total)}` : count(report.total, 'roam', 'roams')}
      list={{ facts: [routeFact, timeFact] }}
      rowsWrap={(roam) => `${roam.client_name}|${roam.from_name}|${roam.from_iface}|${roam.to_name}|${roam.to_iface}|${roam.fast_transition}`}
    />}
  </section>
}
