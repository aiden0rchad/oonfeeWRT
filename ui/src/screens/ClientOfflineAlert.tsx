import { useEffect, useRef, useState } from 'react'
import { api } from '../lib/api'
import { canonicalMac, CLIENT_OFFLINE_HOLD_SECONDS, clientOfflineRefusal, DEFAULT_URGENCY, EVALUATION_OLD, evaluationStale, nextAlertsRequest, RULE_STATE } from '../lib/alerts'
import type { AlertResponse, AlertRule } from '../lib/alerts'
import { Button, Status } from '../components/ui'
import { Age } from '../components/Quantity'
import { PanelSection, PropList, PropRow } from '../components/PropertyPanel'
import { duration } from '../lib/format'

const errorText = (cause: unknown) => cause instanceof Error ? cause.message : String(cause)

/** The shell's newest alert result and its place in `nextAlertsRequest`: refreshed every minute while signed in. */
export interface AlertFeed { result: AlertResponse; order: number }

/** Rules as of a request that started in place `order` of `nextAlertsRequest`, with the controller's last
 *  evaluation then (Unix seconds, null before the first). */
interface Reading { rules: AlertRule[]; evaluatedAt: number | null; order: number }

const COOLDOWN_SECONDS = 3600

/**
 * The client panel's offline alert (Phase 12). Nothing follows a client until the owner opts it in here: the rule
 * follows this MAC, alerts after the default hold with no current sighting, and is unknown, never offline, while a
 * device that last saw the client cannot be read. A randomised MAC is refused, with the reason, for everyone.
 *
 * The caller keys it by MAC, so an answer for one client never lands in another's panel. While open it shows the
 * reading that started last among its own read, its save and the shell's refreshes, so a read that started before a
 * save never replaces it, and says how old the controller's evaluation is, not when an answer arrived.
 */
export function ClientOfflineAlert({ mac, name, owner, feed, onOpenRule }: {
  mac: string
  /** The client's stored name, or "" for an unnamed client. */
  name: string
  owner: boolean
  feed?: AlertFeed | null
  /** Opens the rule on Insights → Alerts → Rules. */
  onOpenRule?: (id: number) => void
}) {
  const refusal = clientOfflineRefusal(mac)
  const canonical = canonicalMac(mac)
  const [own, setOwn] = useState<Reading | null>(null)
  /** The panel's latest failed read and its place in `nextAlertsRequest`: it stands until a reading started later. */
  const [readError, setReadError] = useState<{ text: string; order: number } | null>(null)
  const [attempt, setAttempt] = useState(0)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [created, setCreated] = useState(false)
  const [nowSeconds, setNowSeconds] = useState(() => Math.floor(Date.now() / 1000))
  const action = useRef<HTMLButtonElement>(null)
  const retryButton = useRef<HTMLButtonElement>(null)
  /** Where focus lands when a reading offers no action (a viewer, with no rule to open). */
  const landing = useRef<HTMLParagraphElement>(null)
  /** Set by Retry: focus goes to what the next answer shows, as the Retry button goes away while it is asked. */
  const retried = useRef(false)

  useEffect(() => {
    if (refusal) return
    const controller = new AbortController()
    const order = nextAlertsRequest()
    api.alerts(controller.signal).then((data) => {
      setOwn((held) => held && held.order > order ? held : { rules: data.rules, evaluatedAt: data.evaluated_at, order })
      setReadError((held) => held && held.order > order ? held : null)
    }, (cause) => { if (!controller.signal.aborted) setReadError({ text: errorText(cause), order }) })
    return () => controller.abort()
  }, [refusal, attempt])

  // The evaluation's age grows while no new answer arrives.
  useEffect(() => {
    const timer = setInterval(() => setNowSeconds(Math.floor(Date.now() / 1000)), 30_000)
    return () => clearInterval(timer)
  }, [])

  const reading: Reading | null = feed && (!own || feed.order > own.order)
    ? { rules: feed.result.rules, evaluatedAt: feed.result.evaluated_at, order: feed.order }
    : own
  const rule = reading?.rules.find((r) => r.condition === 'client_offline' && r.mac != null && canonicalMac(r.mac) === canonical) ?? null
  const label = name || mac
  // A failed read stands over an older reading (one the shell had, say), never over one that started after it.
  const failure = readError && (!reading || reading.order < readError.order) ? readError.text : ''
  const retry = () => { retried.current = true; setReadError(null); setAttempt((n) => n + 1) }

  // After an opt-in, focus moves to the rule's button and the status line says what happened; after a retry, to
  // whichever action the answer shows (or its words, when it offers none), or back to Retry if it failed again.
  useEffect(() => { if (created) action.current?.focus() }, [created])
  useEffect(() => {
    if (!retried.current || !readError) return
    retried.current = false
    retryButton.current?.focus()
  }, [readError])
  useEffect(() => {
    if (!retried.current || !own) return
    retried.current = false
    ;(action.current ?? landing.current)?.focus()
  }, [own])

  const optIn = async () => {
    setBusy(true)
    setError('')
    try {
      // The name is at most 80 characters, counted as the controller counts them.
      const named = Array.from(`${label} offline`).slice(0, 80).join('')
      const saved = await api.saveAlertRule({ name: named, condition: 'client_offline', device_id: 0, mac: canonical, threshold: 0,
        hold_seconds: CLIENT_OFFLINE_HOLD_SECONDS, cooldown_seconds: COOLDOWN_SECONDS, urgency: DEFAULT_URGENCY.client_offline, enabled: true })
      // Placed after every read already started: none of them can know this rule.
      setOwn({ rules: [saved], evaluatedAt: reading?.evaluatedAt ?? null, order: nextAlertsRequest() })
      setCreated(true)
    } catch (cause) {
      setError(errorText(cause))
    } finally {
      setBusy(false)
    }
  }

  let body
  // Shown above what an older reading still says, so a failed read is never hidden behind it.
  const failed = failure && reading && <div role="alert" className="panel-vitals-note">
    Couldn’t refresh the alert rules: {failure}. What follows is from an earlier read. <Button ref={retryButton} onClick={retry}>Retry</Button>
  </div>
  if (refusal) {
    body = <>
      <p className="client-prop-note">{refusal.reason}</p>
      <p className="client-prop-note">
        {refusal.randomised
          ? 'If you want this alert, turn off the private address for this network on the device. After it reconnects, open its new entry in Clients and add the alert there.'
          : 'If you want this alert, open the device’s entry in Clients that shows its own MAC address and add the alert there.'}
      </p>
    </>
  } else if (!reading && !failure) {
    body = <div role="status" className="panel-vitals-note">Checking for an offline alert…</div>
  } else if (!reading) {
    body = <div role="alert" className="panel-vitals-note">
      Couldn’t read the alert rules: {failure}. <Button ref={retryButton} onClick={retry}>Retry</Button>
    </div>
  } else if (rule) {
    const word = RULE_STATE[rule.state] ?? { word: rule.state, tone: 'unknown' as const }
    const old = evaluationStale(reading.evaluatedAt, nowSeconds)
    body = <>
      {failed}
      {created && <div role="status" className="panel-vitals-note">Offline alert created for {label}.</div>}
      <PropList>
        <PropRow label="Alert state"><Status value={rule.state} word={word.word} tone={word.tone} /></PropRow>
        {rule.reason && <PropRow label="Why">{rule.reason}</PropRow>}
        {rule.open_incident_id != null && <PropRow label="Incident">{rule.enabled
          ? 'Open, until a device that can be read sees this client again'
          : 'Open. Re-enable the rule so the controller can check for recovery.'}</PropRow>}
        <PropRow label="Alert after">{duration(rule.hold_seconds)} of confirmed absence</PropRow>
        <PropRow label="Controller last evaluated">{reading.evaluatedAt == null ? 'Awaiting first evaluation' : <Age seconds={reading.evaluatedAt} />}</PropRow>
      </PropList>
      {old && <div role="status" className="panel-vitals-note">{EVALUATION_OLD}</div>}
      {onOpenRule && <Button ref={action} onClick={() => onOpenRule(rule.id)}>{owner ? 'Change or remove in Alerts' : 'Open the rule in Alerts'}</Button>}
    </>
  } else {
    body = <>
      {failed}
      <p className="client-prop-note">
        {failure ? 'At the last successful read, no alert followed this client.' : 'No alert follows this client.'} Adding one turns on a Warning rule for this client’s MAC. It alerts
        after {duration(CLIENT_OFFLINE_HOLD_SECONDS)} in which no access point or router sees the client. The delay gives a
        sleeping phone time to rejoin Wi-Fi; a longer absence still alerts. While a device that last saw the client
        can’t be reached, the controller can’t tell whether it is online: no new alert opens, and an open one stays open.
      </p>
      <p className="client-prop-note">Notification cooldown: {duration(COOLDOWN_SECONDS)}. Change or remove the rule in Alerts.</p>
      {owner
        ? <Button ref={action} disabled={busy} onClick={optIn}>{busy ? 'Adding…' : 'Alert me when it goes offline'}</Button>
        : <p ref={landing} tabIndex={-1} className="client-prop-note">Only the controller owner can add one.</p>}
      {error && <div role="alert" className="panel-vitals-note">{error}</div>}
    </>
  }
  return <PanelSection title="Offline alert">{body}</PanelSection>
}
