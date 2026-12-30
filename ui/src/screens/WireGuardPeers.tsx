import { useCallback, useEffect, useId, useMemo, useRef, useState } from 'react'
import { api, ApiError } from '../lib/api'
import type { Series, WireGuardPeer, WireGuardPeersResult } from '../lib/api'
import { dateTime, duration, rate, volume } from '../lib/format'
import { Banner, Button, CopyButton, Status, Unknown } from '../components/ui'
import type { StatusTone } from '../components/ui'
import { Age } from '../components/Quantity'
import { Trend } from '../components/Trend'
import { alignChartPoints, TimeChart } from '../components/Chart'
import type { TimeChartPoint } from '../components/Chart'
import { RangeControl } from '../components/RangeControl'
import type { RangeOption } from '../components/RangeControl'
import './WireGuardPeers.css'

/**
 * A device's WireGuard peers (Phase 33), as the polls last read them through stock rpcd with `wg show`: each peer by
 * public key, its latest handshake, its byte counters and their rate. A handshake age is not proof of connectivity,
 * and a peer is judged only against a threshold the owner opted it into. Nothing here reads a router.
 */

/** WireGuard is read about every five minutes; the view asks the controller again each minute while it is shown. */
const REFRESH_MS = 60_000
/** Seconds on a monotonic clock: a change to the system clock cannot stretch or cut a reading's life. */
const monotonic = () => performance.now() / 1000

/** Said wherever peers are shown, and never only in a tooltip: the short form right above the rows, the full one below. */
export const HANDSHAKE_NOT_PROOF_SHORT = 'A handshake age is not proof of connectivity: an idle peer stops handshaking.'
export const HANDSHAKE_NOT_PROOF = 'A handshake age is not proof of connectivity. A peer with no traffic does not handshake, so an old handshake can be an idle tunnel, and a recent one does not show traffic is getting through now.'

const JUDGEMENT: Record<WireGuardPeer['judgement'], { word: string; tone: StatusTone }> = {
  off: { word: 'Not judged', tone: 'unknown' },
  within: { word: 'Within threshold', tone: 'neutral' },
  past: { word: 'Older than threshold', tone: 'warning' },
  never: { word: 'No handshake yet', tone: 'warning' },
  unknown: { word: 'Cannot judge', tone: 'unknown' },
}

/** The first and last characters of a public key: enough to tell peers apart; the full key is in the peer's detail. */
export function shortKey(key: string) {
  return key.length > 16 ? `${key.slice(0, 8)}…${key.slice(-6)}` : key
}

function handshakeWords(peer: WireGuardPeer) {
  if (peer.handshake_state === 'never') return 'No handshake since the peer was configured or the router restarted'
  if (peer.handshake_state === 'unavailable' || peer.handshake_age_s == null) return 'Handshake time not read'
  return `Latest handshake ${duration(peer.handshake_age_s)} before the read`
}

/** A threshold in minutes as words: "15 min", "2 h", "1 d". */
function thresholdWords(minutes: number) {
  return duration(minutes * 60)
}

export function WireGuardPeersView({ deviceID, canSet = false }: {
  deviceID: number
  /** The owner: may set a peer's stale threshold (saved on the controller only). */
  canSet?: boolean
}) {
  const [result, setResult] = useState<WireGuardPeersResult | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [selected, setSelected] = useState<string | null>(null)
  // Unsaved threshold choices, by device MAC, interface and key, with the revision each was made against. They live
  // here, not in the peer's detail, so a read that is briefly unavailable (which hides the detail and its Save)
  // does not lose one: it comes back when a read lists the same peer of the same router again.
  const drafts = useRef(new Map<string, ThresholdDraft>())
  const [now, setNow] = useState(monotonic)
  const [receivedAt, setReceivedAt] = useState(monotonic)
  const generation = useRef(0)

  const load = useCallback((signal?: AbortSignal) => {
    const mine = ++generation.current
    api.wireGuardPeers(deviceID, signal).then((next) => {
      if (mine !== generation.current) return
      const at = monotonic()
      setResult(next)
      setError(null)
      setReceivedAt(at)
      setNow(at)
    }).catch((e: unknown) => {
      if (mine !== generation.current || (e instanceof DOMException && e.name === 'AbortError')) return
      setError(e instanceof Error ? e.message : String(e))
    })
  }, [deviceID])

  useEffect(() => {
    const controller = new AbortController()
    setResult(null)
    setError(null)
    setSelected(null)
    load(controller.signal)
    const timer = window.setInterval(() => { if (!document.hidden) load() }, REFRESH_MS)
    const clock = window.setInterval(() => setNow(monotonic()), 5_000)
    return () => { controller.abort(); window.clearInterval(timer); window.clearInterval(clock); generation.current++ }
  }, [load])

  if (error && !result) {
    return (
      <div role="alert" className="wg-load-error">
        <Banner tone="critical">WireGuard could not be loaded: {error}</Banner>
        <Button onClick={() => load()}>Retry</Button>
      </div>
    )
  }
  if (!result) return <div role="status" className="panel-vitals-note">Loading WireGuard…</div>

  // An answer held longer than a read may be trusted is not shown as current, whether the controller has stopped
  // answering or a request is outstanding. The controller says how much life the read had left when it answered.
  const expired = (result.state === 'peers' || result.state === 'no_peers' || result.state === 'absent') && now - receivedAt > result.fresh_for_s
  const shown: WireGuardPeersResult = expired
    ? { ...result, state: 'unavailable', reason: 'The controller has not given a newer reading, and the last one is too old to show as current', interfaces: [] }
    : result
  const peers = shown.interfaces.flatMap((iface) => iface.peers.map((peer) => ({ iface: iface.name, peer })))
  const picked = peers.find(({ iface, peer }) => `${iface} ${peer.public_key}` === selected)

  return (
    <div className="wg">
      {(error || expired) && (
        <div className="wg-load-error">
          <Banner tone="warning">
            {error ? `The last refresh failed (${error}). ` : ''}
            {expired ? 'No newer reading has arrived, so the last one is no longer shown as current.' : 'What follows is the last reading the controller gave.'}
          </Banner>
          <Button onClick={() => load()}>Retry</Button>
        </div>
      )}
      <WireGuardHeader result={shown} />
      {shown.state === 'peers' && <>
        <p className="wg-proof" id={`wg-proof-${deviceID}`}>{HANDSHAKE_NOT_PROOF_SHORT}</p>
        {shown.interfaces.filter((iface) => iface.peers.length > 0).map((iface) => (
          <section key={iface.name} className="wg-iface" aria-label={`${iface.name} peers`}>
            <h3 className="wg-iface-title">{iface.name} <span className="wg-muted">· {iface.peers.length === 1 ? '1 peer' : `${iface.peers.length} peers`}</span></h3>
            <ul className="wg-peers">
              {iface.peers.map((peer) => {
                const key = `${iface.name} ${peer.public_key}`
                const judgement = JUDGEMENT[peer.judgement] ?? JUDGEMENT.unknown
                const open = selected === key
                const detailID = `wg-detail-${deviceID}-${peers.findIndex((p) => p.peer === peer)}`
                return (
                  <li key={peer.public_key} className="wg-peer-item">
                    <button type="button" className="wg-peer" aria-expanded={open} aria-controls={open ? detailID : undefined}
                      onClick={() => setSelected(open ? null : key)}>
                      <span className="wg-peer-key"><code>{shortKey(peer.public_key)}</code></span>
                      <span className="wg-peer-state"><Status value={peer.judgement} word={judgement.word} tone={judgement.tone} /></span>
                      <span className="wg-peer-line">{handshakeWords(peer)}</span>
                      <span className="wg-peer-line wg-muted">
                        {peer.stale_after_min != null ? `Threshold ${thresholdWords(peer.stale_after_min)}` : 'No threshold'}
                        {' · '}received {peer.rx_bytes != null ? volume(peer.rx_bytes) : 'unknown'}, sent {peer.tx_bytes != null ? volume(peer.tx_bytes) : 'unknown'}
                      </span>
                      <span className="wg-peer-trend-label">24 h traffic · received + sent</span>
                      <PeerTrend deviceID={deviceID} peer={peer} />
                    </button>
                    {open && <PeerDetail id={detailID} deviceID={deviceID} iface={iface.name} peer={peer}
                      result={shown} canSet={canSet} drafts={drafts.current} onSaved={() => load()} />}
                  </li>
                )
              })}
            </ul>
          </section>
        ))}
        {!picked && <p className="wg-note">Select a peer to see its full public key, its traffic over time and its threshold.</p>}
        <p className="wg-note">{HANDSHAKE_NOT_PROOF}</p>
        {shown.read_at != null && <p className="wg-note"><ReadLine result={shown} /></p>}
        <p className="wg-note">
          {shown.rule_active
            ? 'A WireGuard stale-handshake rule is enabled on this device. An incident opens when every read across the rule’s sustained time finds at least one peer past its threshold (not necessarily the same peer), and crossings are written to the event log.'
            : 'No WireGuard stale-handshake rule is enabled on this device, so no peer opens an incident and no handshake event is written. Rules are created on Alerts.'}
        </p>
      </>}
    </div>
  )
}

/** When and how the read was taken. */
function ReadLine({ result }: { result: WireGuardPeersResult }) {
  const minutes = Math.max(1, Math.round(result.interval_s / 60))
  if (result.read_at == null) return null
  return <>Read <Age seconds={result.read_at} /> with <code>wg show</code> through the router&rsquo;s rpcd, about every {minutes} minutes.</>
}

/** The read's state in words: the three ways of having no peers to show are never one another. */
function WireGuardHeader({ result }: { result: WireGuardPeersResult }) {
  const read = result.read_at != null ? <ReadLine result={result} /> : null
  const names = result.interfaces.map((iface) => iface.name).join(', ')
  if (result.state === 'peers') return null
  return (
    <div className="wg-head">
      {result.state === 'absent' && (
        <div className="wg-state wg-state-empty" role="status">
          <p className="wg-state-title">No WireGuard interfaces on this router</p>
          <p className="wg-note">The router answered and lists no WireGuard interface. {read}</p>
        </div>
      )}
      {result.state === 'no_peers' && (
        <div className="wg-state" role="status">
          <ul className="wg-iface-rows">
            {result.interfaces.map((iface) => <li key={iface.name}><code>{iface.name}</code> · No peers configured</li>)}
          </ul>
          <p className="wg-note">WireGuard is set up ({names}), but no interface has a peer. {read}</p>
        </div>
      )}
      {result.state === 'unavailable' && (
        <div className="wg-state wg-state-unavailable" role="status">
          <p className="wg-state-title"><Status value="unavailable" word="WireGuard read unavailable" tone="unknown" /></p>
          {result.reason && <p className="wg-reason">{sentence(result.reason)}</p>}
          <p className="wg-note">
            Whether this router has WireGuard, or any peer, is not known: this is not the same as no WireGuard or no peers.
            {result.read_at != null && <> Last attempt the router answered: {dateTime(result.read_at)}.</>}
          </p>
        </div>
      )}
      {result.state === 'not_read' && (
        <div className="wg-state" role="status">
          <Status value="not_read" word="Not read" tone="unknown" />
          <p className="wg-note">{result.reason ? sentence(result.reason) : 'The controller holds no WireGuard reading for this device.'}</p>
        </div>
      )}
    </div>
  )
}

/** A reason as one sentence: the controller's own already ends with a full stop. */
function sentence(reason: string) {
  return /[.!?]$/.test(reason.trim()) ? reason.trim() : `${reason.trim()}.`
}

const TREND_STEP = 300

/** Received plus sent over 24 hours on the 5-minute grid; a bucket missing either direction is a gap, not a zero. */
function PeerTrend({ deviceID, peer }: { deviceID: number; peer: WireGuardPeer }) {
  const [series, setSeries] = useState<[Series, Series] | null>(null)
  const [failed, setFailed] = useState(false)
  useEffect(() => {
    let active = true
    const read = () => {
      const to = Math.floor(Date.now() / 1000)
      const from = to - 86_400
      Promise.all([api.stats('wg_peer_rx_bps', deviceID, peer.series_key, from, to), api.stats('wg_peer_tx_bps', deviceID, peer.series_key, from, to)])
        .then((both) => { if (active) { setSeries(both); setFailed(false) } })
        .catch(() => { if (active) setFailed(true) })
    }
    read()
    const timer = window.setInterval(() => { if (!document.hidden) read() }, 5 * 60_000)
    return () => { active = false; window.clearInterval(timer) }
  }, [deviceID, peer.series_key])
  const values = useMemo(() => {
    if (!series) return []
    const tx = new Map(series[1].points.map((p) => [Math.floor(p.ts / TREND_STEP), p.avg]))
    const rx = new Map(series[0].points.map((p) => [Math.floor(p.ts / TREND_STEP), p.avg]))
    const last = Math.floor(Date.now() / 1000 / TREND_STEP)
    const out: Array<number | null> = []
    for (let b = last - 86_400 / TREND_STEP + 1; b <= last; b++) {
      const r = rx.get(b)
      const t = tx.get(b)
      out.push(r != null && t != null ? r + t : null)
    }
    return out.some((v) => v != null) ? out : []
  }, [series])
  return (
    <span className="wg-peer-trend">
      <Trend
        values={values}
        label={({ min, max }) => `${shortKey(peer.public_key)} traffic over 24 hours, received plus sent, from ${rate(min, 'B/s')} to ${rate(max, 'B/s')}`}
        empty={<Unknown inline why={failed ? 'Traffic history could not be read' : 'No traffic rate in the last 24 hours'} />}
      />
    </span>
  )
}

type RangeID = '6h' | '24h' | '7d' | '30d'
const RANGES = [
  { id: '6h', short: '6 h', label: '6 hours', seconds: 6 * 3600 },
  { id: '24h', short: '24 h', label: '24 hours', seconds: 24 * 3600 },
  { id: '7d', short: '7 d', label: '7 days', seconds: 7 * 86_400 },
  { id: '30d', short: '30 d', label: '30 days', seconds: 30 * 86_400 },
] as const satisfies readonly (RangeOption<RangeID> & { seconds: number })[]

/** The thresholds offered, in minutes: from just above the five-minute read to a week. */
const THRESHOLDS = [15, 30, 60, 120, 360, 720, 1440, 4320, 10080]

function PeerDetail({ id, deviceID, iface, peer, result, canSet, drafts, onSaved }: {
  id: string; deviceID: number; iface: string; peer: WireGuardPeer; result: WireGuardPeersResult; canSet: boolean
  drafts: Map<string, ThresholdDraft>; onSaved: () => void
}) {
  const keyRef = useRef<HTMLElement>(null)
  const judgement = JUDGEMENT[peer.judgement] ?? JUDGEMENT.unknown
  return (
    <section id={id} className="wg-detail" aria-label={`Peer ${shortKey(peer.public_key)} on ${iface}`}>
      <h4 className="panel-section-title">Peer on {iface}</h4>
      <div className="wg-key">
        <code ref={keyRef}>{peer.public_key}</code>
        <CopyButton target={keyRef} label="Copy public key" />
      </div>
      <ul className="wg-facts">
        <li><Status value={peer.judgement} word={judgement.word} tone={judgement.tone} /> {peer.judgement_reason}.</li>
        <li>
          {handshakeWords(peer)}
          {peer.last_handshake != null && <> (router clock {dateTime(peer.last_handshake)})</>}.
        </li>
        <li>
          Counted by the router since the interface came up or the counters reset: received {peer.rx_bytes != null ? volume(peer.rx_bytes) : 'not known'},
          sent {peer.tx_bytes != null ? volume(peer.tx_bytes) : 'not known'}.
        </li>
      </ul>
      <PeerThreshold key={result.device_mac} deviceID={deviceID} iface={iface} peer={peer} result={result} canSet={canSet} drafts={drafts} onSaved={onSaved} />
      <PeerCharts deviceID={deviceID} peer={peer} />
    </section>
  )
}

/** An unsaved threshold choice, and the saved value and revision it was made against. */
type ThresholdDraft = { value: number | null; basisValue: number | null; basisRevision: number }

function PeerThreshold({ deviceID, iface, peer, result, canSet, drafts, onSaved }: {
  deviceID: number; iface: string; peer: WireGuardPeer; result: WireGuardPeersResult; canSet: boolean
  drafts: Map<string, ThresholdDraft>; onSaved: () => void
}) {
  const draftKey = `${result.device_mac} ${iface} ${peer.public_key}`
  // A choice left unsaved when the detail was last hidden comes back against the revision it was made on, so the
  // reconciliation below still tells the owner if the threshold changed meanwhile.
  const [kept] = useState(() => drafts.get(draftKey))
  const [saved, setSaved] = useState({ value: kept ? kept.basisValue : peer.stale_after_min, revision: kept ? kept.basisRevision : peer.setting_revision,
    changedAt: peer.setting_changed_at, changedBy: peer.setting_changed_by })
  const [draft, setDraft] = useState<number | null>(kept ? kept.value : peer.stale_after_min)
  // The revision and device the draft was made against: a background refresh must not move them; a save does.
  const [device] = useState(result.device_mac)
  const [saving, setSaving] = useState(false)
  const [message, setMessage] = useState<{ tone: 'critical' | 'warning'; text: string } | null>(null)
  const headingID = useId()
  const helpID = useId()
  const auditID = useId()
  useEffect(() => {
    if (draft !== saved.value) drafts.set(draftKey, { value: draft, basisValue: saved.value, basisRevision: saved.revision })
    else drafts.delete(draftKey)
  }, [drafts, draftKey, draft, saved.value, saved.revision])
  const save = () => {
    setSaving(true)
    setMessage(null)
    api.setWireGuardPeerSetting(deviceID, iface, peer.public_key, draft, saved.revision, device).then((answer) => {
      setSaved({ value: answer.setting.stale_after_min, revision: answer.setting.revision, changedAt: answer.setting.changed_at, changedBy: answer.setting.changed_by })
      setSaving(false)
      onSaved()
    }).catch((e: unknown) => {
      setSaving(false)
      if (e instanceof ApiError && e.status === 409) {
        setMessage({ tone: 'warning', text: `${e.message} The current threshold is being loaded; your choice is kept.` })
        onSaved()
        return
      }
      setMessage({ tone: 'critical', text: e instanceof Error ? e.message : String(e) })
    })
  }
  // A newer saved threshold arrives with a refresh (someone else saved, or a conflict reloaded it): the editor stays
  // mounted, shows the new value, and keeps an unsaved choice so the owner can save it again or undo it. A newer
  // value that already is the owner's choice leaves nothing to resolve.
  useEffect(() => {
    if (saving || peer.setting_revision <= saved.revision) return
    const dirty = draft !== saved.value && draft !== peer.stale_after_min
    setSaved({ value: peer.stale_after_min, revision: peer.setting_revision, changedAt: peer.setting_changed_at, changedBy: peer.setting_changed_by })
    if (!dirty) {
      setDraft(peer.stale_after_min)
      setMessage(null)
      return
    }
    const now = peer.stale_after_min == null ? 'off' : thresholdWords(peer.stale_after_min)
    setMessage({ tone: 'warning', text: `The threshold was changed to ${now} since you started editing. Your unsaved choice is kept: save again to replace it, or undo to keep ${now}.` })
  }, [saving, draft, saved.revision, saved.value, peer.setting_revision, peer.stale_after_min, peer.setting_changed_at, peer.setting_changed_by])
  const options = [...new Set([...THRESHOLDS, ...(draft != null ? [draft] : []), ...(saved.value != null ? [saved.value] : [])])].sort((a, b) => a - b)
  return (
    <div className="wg-threshold" role="group" aria-labelledby={headingID}>
      <h5 id={headingID} className="wg-subtitle">Stale threshold</h5>
      <p className="wg-note" id={helpID}>
        {saved.value == null
          ? 'Off: this peer is never judged stale. Turn it on only for a peer that should always handshake, such as one with a persistent keepalive or steady traffic; an idle peer stops handshaking and would read as stale.'
          : `This peer is judged stale once its latest handshake is older than ${thresholdWords(saved.value)}.`}
      </p>
      {saved.revision > 0 && saved.changedAt != null && (
        <p className="wg-note">
          Changed{saved.changedBy ? ` by ${saved.changedBy}` : ''}, <Age seconds={saved.changedAt} />.
        </p>
      )}
      {canSet && (
        <form className="wg-threshold-form" onSubmit={(event) => { event.preventDefault(); save() }}>
          <div className="wg-threshold-row">
            <label>
              Judge stale after
              <select value={draft ?? ''} disabled={saving} aria-describedby={`${helpID} ${auditID}`}
                onChange={(event) => setDraft(event.target.value === '' ? null : Number(event.target.value))}>
                <option value="">Off (never judged)</option>
                {options.map((m) => <option key={m} value={m}>{thresholdWords(m)}</option>)}
              </select>
            </label>
            <p className="wg-note" id={auditID}>
              Off by default. A peer with a threshold and no handshake yet counts as past it from its first read; an alert
              rule still waits its sustained time before it opens an incident. Changes are saved on this controller and
              recorded in the audit log; nothing is sent to the router.
            </p>
          </div>
          {message && <div role="alert"><Banner tone={message.tone}>{message.text}</Banner></div>}
          {result.device_mac !== device
            ? <p className="wg-note" role="status">This device was removed and another took its place; nothing can be saved here.</p>
            : <div className="wg-actions">
              <Button kind="primary" type="submit" disabled={saving || draft === saved.value}>{saving ? 'Saving…' : 'Save threshold'}</Button>
              {draft !== saved.value && <Button disabled={saving} onClick={() => { setDraft(saved.value); setMessage(null) }}>Undo change</Button>}
            </div>}
        </form>
      )}
    </div>
  )
}

/** Received and sent rate over an Insights range; 7 and 30 days read hourly points. */
function PeerCharts({ deviceID, peer }: { deviceID: number; peer: WireGuardPeer }) {
  const [range, setRange] = useState<RangeID>('24h')
  const [revision, setRevision] = useState(0)
  const [loaded, setLoaded] = useState<{ source: string; window: [number, number]; rx: Series | null; tx: Series | null } | null>(null)
  const source = `${deviceID}|${peer.series_key}|${range}|${revision}`
  useEffect(() => {
    let active = true
    const to = Math.floor(Date.now() / 1000)
    const from = to - RANGES.find((r) => r.id === range)!.seconds
    const hourly = range === '7d' || range === '30d'
    Promise.allSettled([api.stats('wg_peer_rx_bps', deviceID, peer.series_key, from, to, hourly), api.stats('wg_peer_tx_bps', deviceID, peer.series_key, from, to, hourly)])
      .then(([rx, tx]) => {
        if (!active) return
        setLoaded({ source, window: [from, to], rx: rx.status === 'fulfilled' ? rx.value : null, tx: tx.status === 'fulfilled' ? tx.value : null })
      })
    return () => { active = false }
  }, [source, deviceID, peer.series_key, range])
  const current = loaded?.source === source ? loaded : null
  const option = RANGES.find((r) => r.id === range)!
  const chart = (title: string, series: Series | null | undefined) => {
    let body
    if (!current) body = <p className="wg-note" role="status">Loading…</p>
    else if (!series) body = <p className="wg-note">This chart could not be read from the controller. <Button onClick={() => setRevision((v) => v + 1)}>Retry</Button></p>
    else {
      const plotted = alignChartPoints(series.points, current.window, series.resolution)
      const drawn = plotted.filter((p): p is TimeChartPoint & { avg: number } => p.avg != null)
      const step = series.resolution === '1h' ? 'hourly' : '5-minute'
      const empty = `No ${title.toLowerCase()} in the last ${option.label}.`
      body = drawn.length === 0 ? <p className="wg-note">{empty}</p> : (
        <TimeChart points={plotted} label={`${shortKey(peer.public_key)} ${title.toLowerCase()}`} format={(v) => rate(v, 'B/s')} height={120}
          floor="zero" window={current.window} note={`${step} points · band: lowest to highest`} emptyNote={empty}
          summary={`${title} over the last ${option.label}, ${step} points: latest ${rate(drawn.at(-1)!.avg, 'B/s')}.`} />
      )
    }
    return <div className="wg-chart-cell"><h6 className="wg-subtitle">{title}</h6>{body}</div>
  }
  return (
    <div className="wg-charts">
      <div className="wg-charts-head">
        <h5 className="wg-subtitle">Traffic: last {option.label}</h5>
        <RangeControl label="Peer traffic range" options={RANGES} value={range} onChange={setRange} />
      </div>
      <p className="wg-note">Rates come from the byte counters between two reads in a row. The first read sets a baseline and a counter reset starts a new one, so neither draws a rate; a gap means no rate was recorded, not zero.</p>
      {chart('Received rate', current?.rx)}
      {chart('Sent rate', current?.tx)}
    </div>
  )
}
