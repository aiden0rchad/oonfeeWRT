import { useCallback, useEffect, useId, useRef, useState } from 'react'
import type React from 'react'
import { ApiError, api } from '../lib/api'
import type { SignalCell, SignalMatrix, StickySetting, StickyState, StickyView } from '../lib/api'
import { Button, Explained, Field, Status, Unknown } from '../components/ui'
import type { StatusTone } from '../components/ui'
import { DataGrid } from '../components/DataGrid'
import type { Column } from '../components/DataGrid'
import { Group } from '../components/SettingsParts'
import { PanelSection, PropList, PropRow } from '../components/PropertyPanel'
import { Age } from '../components/Quantity'
import { dateTime, dateTimeMs, dbm, decimal } from '../lib/format'
import { isDemo } from '../lib/mode'
import './SignalMatrix.css'

/**
 * Phase 31: sticky-client inference and the signal matrix. Everything here is read from what the controller already
 * holds (hostapd's associations at the last poll, iwinfo's stored per-client signal from focused polls, the 802.11k
 * neighbour lists it computed); nothing asks a router anything, and
 * every verdict says "inferred" because none of it is a measurement of what the client would have had elsewhere.
 */

/** The word and tone of each verdict. Only "sticky" is a warning; a state that was not judged is unknown, never fine. */
export const STICKY_WORD: Record<StickyState, { word: string; tone: StatusTone }> = {
  sticky: { word: 'Sticky (inferred)', tone: 'warning' },
  weak_no_alternative: { word: 'Weak · no qualifying alternative (inferred)', tone: 'neutral' },
  weak_short: { word: 'Weak briefly (inferred)', tone: 'neutral' },
  not_weak: { word: 'Not weak (inferred)', tone: 'neutral' },
  no_recent_reading: { word: 'Not judged: no recent signal', tone: 'unknown' },
  off: { word: 'Detection off', tone: 'unknown' },
  not_associated: { word: 'Not judged: no association report', tone: 'unknown' },
  ambiguous: { word: 'Not judged: on more than one access point', tone: 'unknown' },
  incomplete_read: { word: 'Not judged: partial poll', tone: 'unknown' },
  no_neighbour_list: { word: 'Not judged: no neighbour list', tone: 'unknown' },
  bss_not_listed: { word: 'Not judged: network not in the neighbour lists', tone: 'unknown' },
}

const wordOf = (v: StickyView) => STICKY_WORD[v.state] ?? { word: v.state, tone: 'unknown' as const }

/** The short form for the client list: the three weak verdicts with their reason a tap away, the rest quiet. */
export function StickyCell({ view }: { view: StickyView | undefined }) {
  if (!view) return <Unknown why="The sticky-client inference could not be read." />
  const w = wordOf(view)
  if (view.state === 'sticky' || view.state === 'weak_no_alternative' || view.state === 'weak_short') {
    return (
      <span className="sticky-cell" data-sticky={view.state}>
        <Explained label={w.word} why={view.reason} inferred>
          {view.state === 'sticky' ? <Status value="sticky" word="Sticky (inferred)" tone="warning" /> : w.word}
        </Explained>
      </span>
    )
  }
  if (view.state === 'not_weak') return <span className="settings-muted">Not weak (inferred)</span>
  return <Unknown label="Not judged" why={view.reason} />
}

/** "-75 dBm for 20 minutes": the owner's threshold as one phrase. */
function thresholdText(dBm: number | null, dwellS: number) {
  return dBm == null ? 'Off' : `Below ${dbm(dBm)} for ${Math.round(dwellS / 60)} minutes`
}

/** The verdict with every input it was made from, for the client's panel. */
export function StickyEvidence({ view }: { view: StickyView | undefined | null }) {
  // Off is the owner's choice, said once in Settings, not in every client's panel.
  if (view === null || view?.state === 'off') return null
  if (view === undefined) {
    return (
      <PanelSection title="Sticky client (inferred)">
        <Unknown inline why="The sticky-client inference could not be read." />
      </PanelSection>
    )
  }
  const w = wordOf(view)
  const i = view.inputs
  const judged = view.state === 'sticky' || view.state === 'weak_no_alternative' || view.state === 'weak_short' || view.state === 'not_weak'
  return (
    <PanelSection title="Sticky client (inferred)" className="sticky-evidence">
      <div className="sticky-evidence-verdict" data-sticky={view.state}>
        <Status value={view.state} word={w.word} tone={w.tone} />
        <p className="sticky-evidence-reason">{view.reason}</p>
      </div>
      <PropList>
          <PropRow label="Threshold">{thresholdText(i.threshold_dbm, i.min_dwell_s)}</PropRow>
          {i.device_name && (
            <PropRow label="Access point">
              {i.device_name}{i.ssid && <> · {i.ssid}</>}{i.bssid && <span className="sticky-mono"> ({i.bssid})</span>}
            </PropRow>
          )}
          {(judged || view.state === 'no_recent_reading') && (
            <PropRow label="Latest stored signal">
              {i.latest_dbm == null
                ? <Unknown inline why="No stored five-minute reading from this access point recently. A gap is unknown, not weak." />
                : <>{dbm(i.latest_dbm)} · five minutes from {dateTimeMs(i.latest_at)}</>}
            </PropRow>
          )}
          {judged && (
            <PropRow label="Below threshold">
              {i.weak_since == null
                ? 'No'
                : <>Since {dateTimeMs(i.weak_since)} ({i.dwell_capped ? 'at least ' : ''}{Math.round(i.dwell_s / 60)} min of stored five-minute averages)</>}
            </PropRow>
          )}
          {judged && i.elsewhere_at != null && (
            <PropRow label="Last stored elsewhere">Five minutes from {dateTimeMs(i.elsewhere_at)}; the time below the threshold is counted only after it</PropRow>
          )}
          {(view.state === 'sticky' || view.state === 'weak_no_alternative' || view.state === 'no_neighbour_list' || view.state === 'bss_not_listed') && (
            <PropRow label="Neighbour lists">
              {i.neighbour_run_at == null ? <Unknown inline why="No 802.11k neighbour cycle has finished since the controller started." /> : <>Computed {dateTime(i.neighbour_run_at)}</>}
            </PropRow>
          )}
      </PropList>
      {i.candidates.length > 0 && (
        <div className="sticky-candidates">
          <h4>802.11k candidates</h4>
          <ul>
            {i.candidates.map((c) => (
              <li key={c.bssid} data-ruled-out={c.ruled_out || undefined} data-counted={c.counted}>
                <span className="sticky-candidate-name">{c.device_name || 'An access point this controller does not manage'}{c.ssid && <> · {c.ssid}</>}</span>
                <span className="sticky-mono"> {c.bssid}</span>
                <span className="sticky-candidate-reading">
                  {!c.counted
                    ? <>not counted{c.not_counted_why ? `: ${c.not_counted_why}` : ''}</>
                    : c.reading_dbm != null
                      ? <>last heard it at {dbm(c.reading_dbm)}, five minutes from {dateTimeMs(c.reading_at)}, on an earlier stay{c.ruled_out ? ' — below the threshold on that earlier stay' : ''}</>
                      : <>signal there unknown{c.reading_why ? `: ${c.reading_why}` : ''}</>}
                </span>
              </li>
            ))}
          </ul>
        </div>
      )}
      <p className="client-prop-note">
        Inferred from the signal this client's own access point stored (only while a screen was watching it) and the
        neighbour lists the controller computed. An access point a client is not associated to reports nothing about it, so a
        better signal elsewhere is never measured, only possible.
      </p>
    </PanelSection>
  )
}

/**
 * The matrix and the sticky verdicts, read together: the client list and the panel take the same answer. Refreshed
 * every minute; reads no router. A failure keeps the last answer and reports itself.
 */
export function useSignalMatrix(refreshMs = 60_000) {
  const [matrix, setMatrix] = useState<SignalMatrix | null>(null)
  const [err, setErr] = useState('')
  const [loadedAt, setLoadedAt] = useState<number>()
  const live = useRef(true)
  const load = useCallback(async () => {
    try {
      const m = await api.signalMatrix()
      if (!live.current) return
      setMatrix(m)
      setLoadedAt(Math.floor(Date.now() / 1000))
      setErr('')
    } catch (e) {
      if (live.current) setErr(e instanceof Error ? e.message : String(e))
    }
  }, [])
  useEffect(() => {
    live.current = true
    void load()
    const t = setInterval(() => void load(), refreshMs)
    return () => {
      live.current = false
      clearInterval(t)
    }
  }, [load, refreshMs])
  return { matrix, err, loadedAt, reload: load, setMatrix }
}

interface MatrixRow {
  mac: string
  name: string
  cells: Map<number, SignalCell>
  sticky: StickyView
}

/** One reading: a live one in the text colour, an older stored one muted with its age. An association at the last poll
 *  with no signal also shows the stored reading, which the coverage line counts. */
function CellValue({ cell }: { cell: SignalCell }) {
  const stored = cell.last_dbm != null && (
    <span className="signal-cell" data-live="false">
      {dbm(cell.last_dbm)}
      {cell.last_at != null && <span className="signal-cell-when"> · <Age ms={cell.last_at} /></span>}
    </span>
  )
  if (cell.live) {
    return (
      <>
        <span className="signal-cell" data-live="true">
          {cell.live_dbm != null ? dbm(cell.live_dbm) : 'associated, no signal'}
          <span className="signal-cell-when"> at last poll{cell.live_partial ? ' (partial)' : ''}</span>
        </span>
        {cell.live_dbm == null && stored && <> · stored {stored}</>}
      </>
    )
  }
  return stored || <span className="signal-cell" data-live="false">no signal</span>
}

/** The access points that reported this client, each with its reading, then how many said nothing: unknown, not weak. */
function ReportedBy({ row, aps }: { row: MatrixRow; aps: SignalMatrix['access_points'] }) {
  const known = aps.filter((a) => row.cells.has(a.device_id))
  const silent = aps.filter((a) => !row.cells.has(a.device_id))
  const unknown = silent.length
  const unread = silent.filter((a) => !a.live_read).map((a) => a.name)
  return (
    <span className="signal-reported">
      {known.map((a) => (
        <span key={a.device_id} className="signal-reported-ap">
          <span className="signal-reported-name">{a.name}</span> <CellValue cell={row.cells.get(a.device_id)!} />
        </span>
      ))}
      {unknown > 0 && (
        <span className="signal-cell-unknown">
          <Unknown label={`No report from ${unknown} other${unknown === 1 ? '' : 's'}`}
            why={`No report of this client in the last 24 hours from ${silent.map((a) => a.name).join(', ')}. No report is unknown: not a weak signal, and not proof it was out of range.${unread.length ? ` ${unread.join(', ')} ${unread.length === 1 ? 'was' : 'were'} not read whole at the last poll.` : ''}`} />
        </span>
      )}
    </span>
  )
}

/** The owner's threshold, behind a step-up password like the other Owner settings. */
function StickyThresholdForm({ setting, owner, onSaved }: {
  setting: StickySetting
  owner: boolean
  onSaved: (s: StickySetting) => void
}) {
  const formID = useId()
  const [open, setOpen] = useState(false)
  const [enabled, setEnabled] = useState(setting.rssi_dbm != null)
  const [rssi, setRSSI] = useState(String(setting.rssi_dbm ?? -75))
  const [dwell, setDwell] = useState(String(setting.dwell_min))
  const [revision, setRevision] = useState(setting.revision)
  const [password, setPassword] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const trigger = useRef<HTMLButtonElement>(null)

  const begin = () => {
    setEnabled(setting.rssi_dbm != null)
    setRSSI(String(setting.rssi_dbm ?? -75))
    setDwell(String(setting.dwell_min))
    setRevision(setting.revision)
    setPassword(''); setError(''); setNotice('')
    setOpen(true)
  }
  const close = () => {
    setOpen(false); setPassword(''); setError('')
    requestAnimationFrame(() => trigger.current?.focus())
  }
  const submit = async (event: React.FormEvent) => {
    event.preventDefault()
    const r = Number(rssi)
    const d = Number(dwell)
    if (enabled && (!Number.isInteger(r) || r < -95 || r > -50)) { setError('The threshold must be a whole number from -95 to -50 dBm.'); return }
    if (!Number.isInteger(d) || d < 5 || d > 240 || d % 5 !== 0) { setError('The time below it must be 5 to 240 minutes, in steps of 5.'); return }
    setBusy(true); setError('')
    try {
      await api.reauthenticate(password)
      const { changed, ...saved } = await api.setStickyThreshold(enabled ? r : null, d, revision)
      onSaved(saved)
      setNotice(changed ? 'Saved. Nothing was sent to any router; the change is in the audit log.' : 'That was already the setting; nothing changed.')
      setOpen(false); setPassword('')
      requestAnimationFrame(() => trigger.current?.focus())
    } catch (e) {
      setError(e instanceof ApiError && e.status === 409
        ? `${e.message}.`
        : e instanceof Error ? e.message : String(e))
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="sticky-threshold">
      <div className="sticky-threshold-line">
        <span>
          Flag a client as sticky when its signal stays: <strong>{thresholdText(setting.rssi_dbm, setting.dwell_min * 60)}</strong>
          {setting.changed_at == null ? ' (not set yet)' : ` · set by ${setting.changed_by || 'an Owner'} ${dateTime(setting.changed_at)}`}
        </span>
        {owner && !open && <Button ref={trigger} onClick={begin}>Change threshold</Button>}
        {!owner && <span className="settings-muted">{isDemo ? 'Read-only demo.' : 'Only the Owner can change it.'}</span>}
      </div>
      <p className="settings-note">
        Applies to this controller only; changes are recorded in the audit log and send nothing to any router. RSSI differs by
        Wi-Fi driver, so tune it on your own radios.
      </p>
      <div role="status">{notice && <p className="settings-note">{notice}</p>}</div>
      {owner && open && (
        <form id={formID} className="sticky-threshold-form" aria-label="Change the sticky-client threshold"
          onSubmit={(event) => void submit(event)}
          onKeyDown={(event) => { if (event.key === 'Escape' && !busy) { event.stopPropagation(); close() } }}>
          <label className="sticky-threshold-toggle">
            <input type="checkbox" checked={enabled} onChange={(event) => setEnabled(event.target.checked)} disabled={busy} />
            <span>Detect sticky clients</span>
          </label>
          <div className="sticky-threshold-fields">
            <Field label="Signal below (dBm)" type="number" inputMode="numeric" min={-95} max={-50} step={1}
              value={rssi} disabled={!enabled || busy} required={enabled} onChange={(event) => setRSSI(event.target.value)} />
            <Field label="For at least (minutes)" type="number" inputMode="numeric" min={5} max={240} step={5}
              value={dwell} disabled={busy} required onChange={(event) => setDwell(event.target.value)} />
          </div>
          <p className="settings-note">
            A level that is weak on one access point's driver may be ordinary on another's. Start near -75 dBm and adjust.
          </p>
          <Field label="Your controller password" type="password" required disabled={busy} value={password}
            autoComplete="current-password" onChange={(event) => setPassword(event.target.value)} />
          <p className="settings-note">Saving changes only this controller's setting; nothing is sent to any router. The change is recorded in the audit log.</p>
          {error && <p role="alert" className="settings-warning-line">{error}</p>}
          <div className="sticky-threshold-actions">
            <Button type="submit" kind="primary" disabled={busy}>{busy ? 'Saving…' : 'Save threshold'}</Button>
            <Button disabled={busy} onClick={close}>Cancel</Button>
          </div>
        </form>
      )}
    </div>
  )
}

/**
 * Settings → Wireless: the threshold, and the matrix of which access point reported which client. A blank cell is
 * unknown: hostapd reports a client only to the access point it is associated with, so most cells are blank by nature.
 */
export function SignalMatrixSection({ owner }: { owner: boolean }) {
  const { matrix, err, loadedAt, reload, setMatrix } = useSignalMatrix()
  const [names, setNames] = useState<Map<string, string>>(new Map())
  // Most clients are reported by their own access point only, so the matrix opens on the ones reported by more.
  const [multiOnly, setMultiOnly] = useState(true)
  useEffect(() => {
    // Names only: a failure leaves the MACs, which identify the rows by themselves.
    api.clients({ all: true, limit: 5000, scope: '' })
      .then((page) => setNames(new Map((page.clients ?? []).map((c) => [c.mac.toLowerCase(), c.name]))))
      .catch(() => {})
  }, [])

  const aps = matrix?.access_points ?? []
  const all: MatrixRow[] = (matrix?.clients ?? []).map((c) => ({
    mac: c.mac, name: names.get(c.mac) ?? '', cells: new Map(c.cells.map((cell) => [cell.device_id, cell])), sticky: c.sticky,
  }))
  const reported = all.reduce((n, r) => n + r.cells.size, 0)
  const withSignal = all.reduce((n, r) => n + [...r.cells.values()].filter((c) => c.live_dbm != null || c.last_dbm != null).length, 0)
  const total = all.length * aps.length
  const multi = all.filter((r) => r.cells.size > 1).length
  const rows = multiOnly ? all.filter((r) => r.cells.size > 1) : all
  const unread = aps.filter((a) => !a.live_read)

  const columns: Column<MatrixRow>[] = [
    {
      key: 'client', header: 'Client', width: 200, minWidth: 150, required: true,
      render: (r) => (
        <span className="signal-client" data-signal-client={r.mac}>
          <a href={`/clients?open=${encodeURIComponent(r.mac)}`}>{r.name || <span className="sticky-mono">{r.mac}</span>}</a>
          {r.name && <span className="signal-client-mac sticky-mono">{r.mac}</span>}
        </span>
      ),
      sortBy: (r) => (r.name || r.mac).toLocaleLowerCase(),
    },
    {
      // One column, not one per access point: the Settings column is about 720 px, so eight access point columns would
      // never draw. The cells an access point did report are listed with their readings; the rest are counted as unknown.
      key: 'heard', header: 'Reported by', width: 300, minWidth: 220,
      render: (r) => <ReportedBy row={r} aps={aps} />,
      sortBy: (r) => r.cells.size,
    },
    {
      key: 'sticky', header: 'Sticky (inferred)', width: 170,
      render: (r) => <StickyCell view={r.sticky} />,
      sortBy: (r) => (r.sticky.state === 'sticky' ? 0 : r.sticky.state === 'weak_no_alternative' ? 1 : r.sticky.state === 'weak_short' ? 2 : 3),
    },
  ]

  return (
    <>
      <Group
        title="Sticky clients (inferred)"
        anchor="sticky-threshold"
        description="A client is flagged when its own access point reports it below this signal for this long while the 802.11k neighbour lists name another access point of the same network it could have moved to. It is an inference: no access point measures what the client would have had elsewhere."
      >
        {matrix
          ? <StickyThresholdForm setting={matrix.setting} owner={owner && !isDemo} onSaved={(s) => { setMatrix({ ...matrix, setting: s }); void reload() }} />
          : err ? <p role="alert" className="settings-warning-line">Could not read the threshold: {err}</p> : <p className="settings-note">Loading…</p>}
      </Group>
      <Group
        title="Signal matrix (inferred)"
        anchor="signal-matrix"
        description="Which access point reported which client in the last 24 hours, from what the controller already reads. An access point reports only the clients associated to it, so the access points not listed for a client are unknown, not a weak signal."
      >
        {matrix && (
          <div className="signal-summary">
            <p className="signal-coverage" data-coverage={total ? Math.round((withSignal / total) * 100) : 0}>
              <strong>{decimal(withSignal)} of {decimal(total)}</strong> client and access point pairs have a signal reading
              {total > 0 && <> ({decimal((withSignal / total) * 100)}%)</>}
              {reported > withSignal && <>; {decimal(reported - withSignal)} more have an association report without a signal</>}
              ; the other {decimal(total - reported)} have no report and are unknown.
              {' '}{decimal(multi)} of {decimal(all.length)} {all.length === 1 ? 'client was' : 'clients were'} reported by more than one access point.
            </p>
            <ul className="signal-sources">
              {matrix.sources.map((s) => (
                <li key={s.name}><strong>{s.name}</strong> · {s.used ? 'used' : 'not used'}: {s.covers}</li>
              ))}
            </ul>
            {unread.length > 0 && (
              <p className="settings-warning-line">
                Not read whole at the last poll: {unread.map((a) => a.name).join(', ')}. Clients they did not list are unknown there, not absent.
              </p>
            )}
            <label className="signal-filter">
              <input type="checkbox" checked={multiOnly} onChange={(event) => setMultiOnly(event.target.checked)} />
              <span>Only clients reported by more than one access point</span>
            </label>
          </div>
        )}
        <DataGrid
          tableLabel="Signal matrix"
          noun="clients"
          rows={rows}
          rowKey={(r) => r.mac}
          columns={columns}
          list={{ state: 'sticky', facts: [{ header: 'Reported by', wide: true, render: (r) => <ReportedBy row={r} aps={aps} /> }] }}
          listWhenCramped
          rowsWrap={(r) => String(r.cells.size)}
          status={{ loading: !matrix && !err, error: err || undefined, onRetry: () => void reload(), loadedAt, staleAfter: 120 }}
          empty={multiOnly ? 'No client was reported by more than one access point in the last 24 hours.' : 'No access point has reported a client in the last 24 hours.'}
        />
      </Group>
    </>
  )
}
