import { useCallback, useContext, useEffect, useRef, useState } from 'react'
import type { FormEvent, ReactNode } from 'react'
import { api } from '../lib/api'
import type { Device, SessionInfo } from '../lib/api'
import { CATEGORIES, CATEGORY_OF, categoryLabel, DEFAULT_URGENCY, EVALUATION_OLD, EVALUATION_PENDING, evaluationStale as staleEvaluation, isPortCondition, nextAlertsRequest, openIncidentCount, PORT_HOLD_MIN_SECONDS, RULE_STATE, URGENCIES, urgencyOf, urgencyRank, WIREGUARD_HOLD_MIN_SECONDS } from '../lib/alerts'
import type { AlertChannel, AlertCondition, AlertIncident, AlertResponse, AlertRule, AlertRuleInput, AlertUrgency } from '../lib/alerts'
import { Button, Field, Status, Unknown } from '../components/ui'
import { DataGrid } from '../components/DataGrid'
import type { Column } from '../components/DataGrid'
import { PageTabs } from '../components/PageTabs'
import { PanelSection, PropertyPanel, PropList, PropRow, usePanelMode } from '../components/PropertyPanel'
import { useUrlFilters } from '../components/gridHooks'
import { dateTime, decimal, duration, latency, measure, NBSP, percent, temperature } from '../lib/format'
import { focusSubjectRow, OpenPanelContext } from '../lib/pageHeading'
import { planPercent, SPEED_VANTAGE } from '../lib/speedtest'
import { StateLine } from './InsightsState'
import { AlertChannels, KIND_WORD } from './AlertChannels'
import './Alerts.css'

const CONDITIONS: Record<AlertCondition, { label: string; unit: string; remedy: string }> = {
  device_offline: { label: 'Device offline', unit: '', remedy: 'Check power, the Ethernet uplink, management reachability, and controller credentials. A collection gap alone does not confirm recovery.' },
  wan_latency: { label: 'High WAN latency', unit: 'ms', remedy: 'Check WAN utilization and wired latency. Compare Statistics with local gateway reachability before changing your ISP or QoS settings.' },
  wan_loss: { label: 'WAN packet loss', unit: '%', remedy: 'Check the WAN cable, modem and provider status. The probe target may also limit ICMP; packet loss is not a diagnosis on its own.' },
  memory_use: { label: 'High memory use', unit: '%', remedy: 'Compare the device’s memory trend in Statistics with recent changes: added packages, large block lists and many tracked connections all use memory. A restart frees memory only until the cause returns.' },
  cpu_use: { label: 'High CPU use', unit: '%', remedy: 'Open the device on the Devices screen and look at its CPU chart on the Insights tab to see when it rose: a busy VPN, traffic shaping (SQM), a large block list reload or a package doing work in the background are common causes. Short peaks are normal; the rule only fires on a sustained average. If the device says CPU is unavailable because its access list refuses the read, open its Manage tab and use "Review or refresh controller access payload" ("Review or refresh read-only observation ACL" on a monitor-only device).' },
  temperature_high: { label: 'High temperature', unit: '°C', remedy: 'Open the device’s Temperature chart (Devices → Insights) to see when it rose and whether it follows the CPU chart. Check airflow: not in a closed cabinet, in sun or beside another hot device, vents and any fan clear. If the temperature is unavailable because the access list refuses the read, open the device’s Manage tab and use "Review or refresh controller access payload" ("Review or refresh read-only observation ACL" on a monitor-only device).' },
  roam_rate: { label: 'Frequent roaming', unit: 'roams', remedy: 'Open Reports → Roaming to see which clients and which access-point pairs the roams are between. Clients moving back and forth between two access points usually means their cells overlap at similar strength: compare channel and transmit power in Radios. A busy corridor also roams a lot, so a count is not a diagnosis on its own.' },
  speed_below_plan: { label: 'Speed below plan', unit: '%', remedy: 'Check that the controller uses the same internet connection as your network, then compare with the provider’s line status. A test run while the network is quiet is the fairest comparison. One result is not a diagnosis.' },
  client_offline: { label: 'Client offline', unit: '', remedy: 'Check the client’s power and its Wi-Fi or cable, then open it on the Clients screen to see when and where it was last seen. A client that sleeps or leaves on purpose also goes offline; raise the sustained time if that is normal for it.' },
  port_flapping: { label: 'Port flapping', unit: 'changes', remedy: 'Open the device’s Ports view and the port’s history: the link chart marks each change seen between polls. Reseat or replace the cable, try another port, and check the device at the far end for power saving or a reboot loop. Changes between two polls are not seen, so the true number may be higher.' },
  port_degraded: { label: 'Degraded link', unit: 'ports', remedy: 'A link below the speed it usually negotiates is most often a damaged cable or connector (a 1 Gb/s link that needs all four pairs falls back to 100 Mb/s on two), or a far end set to a fixed speed. Rising errors point the same way. Replace or reseat the cable; if the port now runs at a lower speed on purpose, set its expected speed on the Ports view.' },
  port_ghost: { label: 'Ghost device', unit: 'MACs', remedy: 'The switch still holds a device’s address on a port whose link is down, or on a port expected empty. Usually it ages out within minutes; one that stays may be a device behind an unmanaged switch, a misreported port, or something plugged in where nothing should be. Open the Ports view to see the port, and opt it out if it is normal there.' },
  wireguard_stale: { label: 'WireGuard handshake stale', unit: 'peers', remedy: 'Open the device’s WireGuard tab to see which peers are past their threshold. An old handshake is not proof the tunnel is down: a peer with no traffic does not handshake. Check whether the peer should be sending (a persistent keepalive, or traffic you expect), then its endpoint, its internet connection and the router’s firewall. If the peer is idle on purpose, raise or turn off its threshold.' },
}
/** A device-wide share that fires above its threshold, so 100 % could never fire. */
const shareCondition = (condition: AlertCondition) => condition === 'memory_use' || condition === 'cpu_use'

const DELIVERY: Record<AlertIncident['delivery_state'], string> = {
  not_configured: 'Not configured', pending: 'Pending', sent: 'Sent', failed: 'Failed', cooldown: 'In cooldown', cancelled: 'Cancelled',
}
const CHANNEL_STATE: Record<NonNullable<AlertIncident['channels']>[number]['state'], string> = {
  pending: 'Pending', sent: 'Sent', failed: 'Failed', cancelled: 'Cancelled',
}
/** How many ntfy or Telegram channels failed this incident's latest event. The webhook's state is `delivery_state`. */
const failedChannels = (incident: Pick<AlertIncident, 'channels'>) => incident.channels?.filter((outcome) => outcome.state === 'failed').length ?? 0
const channelsWord = (count: number, state: string) => `${decimal(count)} ${count === 1 ? 'channel' : 'channels'} ${state}`
/** The channels that took part in the latest event, other than failed ones, by state: "1 channel sent · 1 channel pending". */
const otherChannels = (incident: Pick<AlertIncident, 'channels'>) => (['pending', 'sent', 'cancelled'] as const)
  .map((state) => [state, incident.channels?.filter((outcome) => outcome.state === state).length ?? 0] as const)
  .filter(([, count]) => count > 0).map(([state, count]) => channelsWord(count, CHANNEL_STATE[state].toLocaleLowerCase())).join(' · ')

/** The tab, the open rule and the open incident, with their value on a bare URL (`/alerts`). `rule` is an id, or `new`.
 *  `category` and `urgency` filter the rule list and the open incidents. */
const ALERT_QUERY = { tab: '', rule: '', incident: '', category: '', urgency: '' }
type ClassFilter = { category: string; urgency: string }
const CATEGORY_ORDER = CATEGORIES.map((category) => category.value as string)
const categoryRank = (value: string) => { const at = CATEGORY_ORDER.indexOf(value); return at < 0 ? CATEGORY_ORDER.length : at }
const matches = (row: ClassFilter, filter: ClassFilter) =>
  (!filter.category || row.category === filter.category) && (!filter.urgency || row.urgency === filter.urgency)
/** One field's values with their counts, among the rows the other field lets through, in D23's order. */
function facet(rows: ClassFilter[], field: keyof ClassFilter, filter: ClassFilter) {
  const counts = new Map<string, number>()
  for (const row of rows) {
    if (!matches(row, { ...filter, [field]: '' })) continue
    counts.set(row[field], (counts.get(row[field]) ?? 0) + 1)
  }
  const rank = field === 'urgency' ? urgencyRank : categoryRank
  return [...counts].sort(([a], [b]) => rank(a) - rank(b)).map(([value, count]) => ({ value, count }))
}
type AlertTab = 'incidents' | 'rules' | 'delivery'
const TABS: { id: AlertTab; label: string }[] = [
  { id: 'incidents', label: 'Incidents' }, { id: 'rules', label: 'Rules' }, { id: 'delivery', label: 'Delivery' },
]
const REFRESH_SECONDS = 30
const OWNER_ONLY = 'You can review rules and incidents. Only the controller owner can change rules or notification delivery.'

// A new rule starts with its condition's default urgency; urgency never changes the sustained time or cooldown (D23).
const newRule = (): AlertRuleInput => ({ name: '', condition: 'device_offline', device_id: 0, threshold: 0, hold_seconds: 300, cooldown_seconds: 3600,
  urgency: DEFAULT_URGENCY.device_offline, enabled: false })
const inputOf = (rule: AlertRule): AlertRuleInput => ({ name: rule.name, condition: rule.condition, device_id: rule.device_id, threshold: rule.threshold,
  hold_seconds: rule.hold_seconds, cooldown_seconds: rule.cooldown_seconds, urgency: rule.urgency, enabled: rule.enabled,
  ...(rule.condition === 'client_offline' ? { mac: rule.mac } : {}) })
/** Offline conditions measure nothing: a rule has no threshold and an incident no value. */
const isOffline = (condition: AlertCondition) => condition === 'device_offline' || condition === 'client_offline'
/** A whole count, singular or plural. */
const count = (n: number, one: string, many: string) => `${decimal(n, 0)}${NBSP}${n === 1 ? one : many}`
/** The urgency select's own option for "follow the condition's default"; never sent to the controller. */
const CONDITION_DEFAULT = 'condition-default'
const when = (value: number | null) => value == null ? 'Not yet' : dateTime(value)
const errorText = (cause: unknown) => cause instanceof Error ? cause.message : String(cause)
const conditionLabel = (condition: AlertCondition) => CONDITIONS[condition]?.label ?? condition
/** A configured threshold by 4.9: "> 80 ms", "> 3%", "< 80% of plan", "> 30 roams/h". Device offline and ghost have none. */
const threshold = (rule: Pick<AlertRule, 'condition' | 'threshold'>) =>
  isOffline(rule.condition) || rule.condition === 'port_ghost' || rule.condition === 'wireguard_stale' ? ''
    : rule.condition === 'speed_below_plan' ? `<${NBSP}${measure(rule.threshold, '%')} of plan`
    : rule.condition === 'roam_rate' ? `>${NBSP}${roams(rule.threshold)}/h`
    : rule.condition === 'port_flapping' ? `>${NBSP}${decimal(rule.threshold, 0)} observed/h`
    : rule.condition === 'port_degraded' ? `Slow or >${NBSP}${count(rule.threshold, 'error', 'errors')}/h`
    : rule.condition === 'temperature_high' ? `>${NBSP}${temperature(rule.threshold)}`
    : `>${NBSP}${measure(rule.threshold, CONDITIONS[rule.condition]?.unit ?? '')}`
/** A whole count of roams; the controller accepts only whole thresholds and counts whole roams. */
const roams = (n: number) => `${decimal(n, 0)}${NBSP}${n === 1 ? 'roam' : 'roams'}`
/** How long a condition must hold. A below-plan rule has no hold: about once a minute it reads the latest completed test someone ran, since none runs on a schedule. */
const sustained = (rule: Pick<AlertRule, 'condition' | 'hold_seconds'>) =>
  rule.condition === 'speed_below_plan' ? 'Latest completed Cloudflare test, read about once a minute' : duration(rule.hold_seconds)
const sustainedLabel = (condition: AlertCondition) => condition === 'speed_below_plan' ? 'Evaluated' : 'Sustained for'
/** The Rules grid's Evaluation column: a hold for recurring evidence, or the latest completed Cloudflare test for the below-plan rule. */
const evaluation = (rule: Pick<AlertRule, 'condition' | 'hold_seconds'>) =>
  rule.condition === 'speed_below_plan' ? 'Latest completed Cloudflare test' : `Over ${duration(rule.hold_seconds)}`
/** The source beside a below-plan value or threshold, so the panel names it where it matters and nowhere else. */
const fromHost = (condition: AlertCondition) => condition === 'speed_below_plan' ? `, ${SPEED_VANTAGE.charAt(0).toLowerCase()}${SPEED_VANTAGE.slice(1)}` : ''
/** A measured value by 4.9: latency with one decimal below 100 ms, loss and memory with one decimal. A missing
 *  measurement is Unknown with its reason; device offline measures nothing, so it has no value at all. A roam count
 *  is "6 roams/h" in a grid cell and says its window in full where it has the room (`long`). */
const observed = (condition: AlertCondition, value: number | null, missing: string, long = false): ReactNode =>
  isOffline(condition) ? ''
    : value == null ? <Unknown why={missing} />
    : condition === 'wan_latency' ? latency(value) : condition === 'wan_loss' || condition === 'memory_use' || condition === 'cpu_use' ? percent(value, 1)
    : condition === 'temperature_high' ? temperature(value)
    : condition === 'roam_rate' ? (long ? `${roams(value)} in an hour` : `${roams(value)}/h`)
    : condition === 'speed_below_plan' ? `${planPercent(value)} of plan`
    // A floor: a drop and return between two polls is not seen.
    : condition === 'port_flapping' ? (long ? `at least ${count(value, 'link change', 'link changes')} seen between polls in an hour, on the port with the most` : `≥${NBSP}${count(value, 'change', 'changes')}/h`)
    : condition === 'port_degraded' ? count(value, 'port', 'ports')
    : condition === 'port_ghost' ? count(value, 'MAC', 'MACs')
    : condition === 'wireguard_stale' ? count(value, 'peer', 'peers') : ''
/** The same value in a panel row, where a missing one is said inline rather than behind a small popover target (4.12). */
const observedInline = (condition: AlertCondition, value: number | null, missing: string): ReactNode =>
  !isOffline(condition) && value == null ? missing : observed(condition, value, missing, true)
/** An open incident whose rule has no current evidence: it stays open (missing evidence never resolves it), and is
 *  said to be waiting wherever it is shown, so its value is never read as a breach measured now. */
const isAwaiting = (incident: Pick<AlertIncident, 'state'>, rule: Pick<AlertRule, 'state'> | null | undefined) =>
  incident.state === 'firing' && rule?.state === 'unknown'
/** Why an awaiting incident's rule has no evidence: the rule's reason, which names the next step. */
const awaitingEvidence = (rule: AlertRule | null) =>
  rule?.state === 'unknown' && rule.reason
    ? <p className="alerts-text"><strong>Awaiting evidence.</strong> {rule.reason}.</p> : null

/** An open incident is drawn in its urgency's colour (D23); a recovered one is a neutral word. */
function IncidentState({ incident, awaiting = false }: { incident: Pick<AlertIncident, 'state' | 'urgency'>; awaiting?: boolean }) {
  if (incident.state !== 'firing') return <Status value="resolved" word="Recovered" tone="neutral" />
  const { word, tone } = urgencyOf(incident.urgency)
  // The urgency is said in the word too, so the colour is never its only carrier.
  return <Status value="firing" word={`Firing, ${word.toLocaleLowerCase()}${awaiting ? ' · awaiting evidence' : ''}`} tone={tone} />
}

function Urgency({ urgency }: { urgency: AlertUrgency }) {
  const { word, tone } = urgencyOf(urgency)
  return <Status value={urgency} word={word} tone={tone} />
}

function DeliveryState({ incident }: { incident: Pick<AlertIncident, 'delivery_state'> }) {
  return incident.delivery_state === 'failed'
    ? <Status value="failed" word="Failed" tone="warning" />
    : <>{DELIVERY[incident.delivery_state] ?? incident.delivery_state}</>
}

/** An incident's delivery in a table cell. With no channel in the latest event it is the webhook's state alone. When
 *  channels took part, their states come first, failed ones as a warning since they need you whatever the webhook
 *  did, and the webhook's own state follows on a line of its own, named as the webhook's, so "Not configured" never
 *  reads as a verdict on all delivery. The cell wraps (a state cell, Alerts.css), so nothing is cut off. */
function DeliveryCell({ incident }: { incident: AlertIncident }) {
  const error = incident.delivery_state === 'failed' && incident.delivery_error && <span className="alerts-reason"> {incident.delivery_error}</span>
  if (!incident.channels?.length) return <><DeliveryState incident={incident} />{error}</>
  const failed = failedChannels(incident)
  const others = otherChannels(incident)
  return <span className="alerts-delivery-cell">
    <span>{failed > 0 && <Status value="failed" word={channelsWord(failed, 'failed')} tone="warning" />}{failed > 0 && others && ' · '}{others}</span>
    <span>{incident.delivery_state === 'failed'
      ? <Status value="failed" word="Webhook failed" tone="warning" />
      : <span className="alerts-reason">Webhook {(DELIVERY[incident.delivery_state] ?? incident.delivery_state).toLocaleLowerCase()}</span>}{error}</span>
  </span>
}

/** An incident's delivery on a list row, only when something failed: the failed channels and a failed webhook, each
 *  said and the webhook named as such. The row gives it a line of its own (Alerts.css) so neither is cut off on a
 *  phone or with enlarged text. */
function DeliveryFact({ incident }: { incident: AlertIncident }) {
  const failed = failedChannels(incident)
  const webhook = incident.delivery_state === 'failed'
  if (failed === 0 && !webhook) return null
  return <span className="alerts-delivery-fact">
    {failed > 0 && <Status value="failed" word={channelsWord(failed, 'failed')} tone="warning" />}
    {webhook && <Status value="failed" word="Webhook failed" tone="warning" />}
  </span>
}

/** `quiet`: beside an incident, whose urgency carries the colour, the rule's state is a neutral word. */
function RuleState({ rule, quiet = false }: { rule: Pick<AlertRule, 'state'>; quiet?: boolean }) {
  const state = RULE_STATE[rule.state] ?? { word: rule.state, tone: 'unknown' as const }
  return <Status value={rule.state} word={state.word} tone={quiet ? 'neutral' : state.tone} />
}

/**
 * Insights → Alerts: Incidents (what is wrong now), Rules, and Delivery.
 *
 * Every rule and delivery write is the owner's; a viewer reads all three tabs.
 * An incident stays open until the controller records its recovery: unknown or
 * stale evidence never closes one, and a failed load is never shown as calm.
 */
export function Alerts({ devices, session, onAlerts }: {
  devices: Device[]
  session: SessionInfo
  /** Each successful load with its place in `nextAlertsRequest`, so the shell's Insights dot follows the newest. */
  onAlerts?: (data: AlertResponse, order: number) => void
}) {
  const owner = session.role === 'owner'
  const [{ tab: tabParam, rule: ruleParam, incident: incidentParam, category: categoryParam, urgency: urgencyParam }, setQuery] = useUrlFilters(ALERT_QUERY)
  const classFilter: ClassFilter = { category: categoryParam, urgency: urgencyParam }
  const tab: AlertTab = tabParam === 'rules' || tabParam === 'delivery' ? tabParam : 'incidents'
  const [data, setData] = useState<AlertResponse | null>(null)
  const [loadedAt, setLoadedAt] = useState<number | undefined>(undefined)
  const [now, setNow] = useState(() => Date.now() / 1000)
  const [loadError, setLoadError] = useState('')
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const [busy, setBusy] = useState(false)
  const [deliveryEnabledDraft, setDeliveryEnabled] = useState<boolean | null>(null)
  const deliveryEnabled = deliveryEnabledDraft ?? data?.delivery.enabled ?? false
  const [url, setURL] = useState('')
  const [token, setToken] = useState('')
  const [clearToken, setClearToken] = useState(false)
  const [confirmClear, setConfirmClear] = useState(false)
  const generation = useRef(0)
  const request = useRef<AbortController | null>(null)
  const report = useRef(onAlerts)
  report.current = onAlerts
  const pageRef = useRef<HTMLDivElement>(null)
  // The control to focus once the webhook-removal pair has re-rendered (the pressed button is gone or was disabled).
  const focusNext = useRef<string | null>(null)
  useEffect(() => {
    const key = focusNext.current
    if (!key || busy) return
    focusNext.current = null
    pageRef.current?.querySelector<HTMLElement>(`[data-focus="${key}"]`)?.focus()
  })

  const refresh = useCallback(async () => {
    const revision = ++generation.current
    const order = nextAlertsRequest()
    request.current?.abort()
    const controller = new AbortController()
    request.current = controller
    try {
      const result = await api.alerts(controller.signal)
      if (revision !== generation.current) return
      setData(result)
      setLoadedAt(Math.floor(Date.now() / 1000))
      setLoadError('')
      report.current?.(result, order)
    } catch (cause) {
      if (revision === generation.current && !controller.signal.aborted) setLoadError(errorText(cause))
    }
  }, [])
  useEffect(() => {
    void refresh()
    const timer = window.setInterval(() => { setNow(Date.now() / 1000); void refresh() }, REFRESH_SECONDS * 1000)
    return () => { clearInterval(timer); generation.current++; request.current?.abort() }
  }, [refresh])

  /** Runs a write, then reloads. Busy lasts through the reload; returns the failure, or null. */
  async function mutate(action: () => Promise<unknown>): Promise<string | null> {
    setBusy(true)
    try { await action() } catch (cause) { setBusy(false); return errorText(cause) }
    try { await refresh() } finally { setBusy(false) }
    return null
  }
  /** A write whose outcome is one line under the tabs. */
  async function run(action: () => Promise<unknown>, message: string) {
    setError(''); setNotice('')
    const failure = await mutate(action)
    if (failure) { setError(failure); return false }
    setNotice(message)
    return true
  }

  async function saveDelivery(settings: Parameters<typeof api.saveAlertDelivery>[0]) {
    const delivery = await api.saveAlertDelivery(settings)
    // The acknowledged setting stands even if the reload that follows fails.
    generation.current++
    request.current?.abort()
    setData((current) => current ? { ...current, delivery } : current)
  }
  /** A rule write the controller acknowledged stands even if the reload that follows fails, and no older load may undo it. */
  function acknowledgeRules(change: (rules: AlertRule[]) => AlertRule[]) {
    generation.current++
    request.current?.abort()
    setData((current) => current ? { ...current, rules: change(current.rules) } : current)
  }
  /** A channel write the controller acknowledged stands even if the reload that follows fails. */
  function acknowledge(change: (current: AlertResponse) => AlertResponse) {
    generation.current++
    request.current?.abort()
    setData((current) => current ? change(current) : current)
    void refresh()
  }

  const rules = data?.rules ?? []
  const incidents = data?.incidents ?? []
  const evaluationStale = staleEvaluation(data?.evaluated_at ?? null, now)
  const deviceName = (id: number) => devices.find((device) => device.id === id)?.name || `Device ${id}`
  /** A below-plan rule has no device: its target is where the test runs. A client rule's is the client's stored
   *  name, which can change, or its MAC; the MAC it follows is in the rule's panel. */
  const target = (item: Pick<AlertRule, 'condition' | 'device_id' | 'mac' | 'client_name'>) =>
    item.condition === 'speed_below_plan' ? SPEED_VANTAGE : item.condition === 'client_offline' ? item.client_name || item.mac || '' : deviceName(item.device_id)
  const incidentTarget = (incident: AlertIncident) =>
    incident.condition === 'speed_below_plan' ? SPEED_VANTAGE : incident.device_name || deviceName(incident.device_id)
  // A grid row is one line: the below-plan source is named short in the Device column, and in full beside the plan
  // share in the Value column, so scrolling or truncation never leaves a comparison without its vantage point.
  const incidentSource = (incident: AlertIncident) => incident.condition === 'speed_below_plan' ? 'Controller host' : incidentTarget(incident)
  const incidentValue = (incident: AlertIncident): ReactNode => <>
    {observed(incident.condition, incident.value, 'No measurement was recorded for this incident')}
    {incident.value != null && fromHost(incident.condition)}
  </>
  const speedIncidents = incidents.some((incident) => incident.condition === 'speed_below_plan')
  // "≥ 10 changes/h" needs more room than a bare number.
  const flappingIncidents = incidents.some((incident) => incident.condition === 'port_flapping')
  const awaiting = (incident: AlertIncident) => isAwaiting(incident, rules.find((rule) => rule.id === incident.rule_id))

  // The open rule or incident. The URL holds its id; a rule the controller just acknowledged is already in `rules`.
  const mode = usePanelMode()
  const openID = tab === 'rules' && ruleParam !== '' ? ruleParam : ''
  const openRule = openID && openID !== 'new' ? rules.find((rule) => String(rule.id) === openID) : undefined
  const openIncidentID = tab === 'incidents' && incidentParam !== '' ? incidentParam : ''
  const openIncident = openIncidentID ? incidents.find((incident) => String(incident.id) === openIncidentID) : undefined
  const [panelNotice, setPanelNotice] = useState<{ id: string; text: string } | null>(null)
  const [focusRequest, setFocusRequest] = useState(0)
  const shownRule = useRef(openID)
  if (openID) shownRule.current = openID
  const shownIncident = useRef(openIncidentID)
  if (openIncidentID) shownIncident.current = openIncidentID
  // What the panel shows right now, for work that completes later (a save, a focus restore).
  const openNow = useRef({ rule: openID, incident: openIncidentID })
  openNow.current = { rule: openID, incident: openIncidentID }

  const selectTab = (next: string) => {
    setQuery({ tab: next === 'incidents' ? '' : next, rule: '', incident: '' })
    setError(''); setNotice('')
  }
  const openPanel = useCallback((id: string) => {
    setQuery({ tab: 'rules', rule: id, incident: '' })
  }, [setQuery])
  const openIncidentPanel = useCallback((id: string) => setQuery({ incident: id }), [setQuery])
  const closeIncident = useCallback(() => setQuery({ incident: '' }), [setQuery])
  const closePanel = useCallback(() => {
    if (!busy) setQuery({ rule: '' })
  }, [busy, setQuery])
  const focusRow = useCallback(() => {
    const page = pageRef.current
    if (!page) return false
    const own = shownRule.current ? page.querySelector<HTMLElement>(`[data-rule="${CSS.escape(shownRule.current)}"]`)?.closest<HTMLElement>('tr[data-row]') : null
    return focusSubjectRow(page, own ?? null, openNow.current.rule !== '')
  }, [])
  const focusIncidentRow = useCallback(() => {
    const page = pageRef.current
    if (!page) return false
    const own = page.querySelector<HTMLElement>(`[data-incident="${CSS.escape(shownIncident.current)}"]`)?.closest<HTMLElement>('tr[data-row]')
    return focusSubjectRow(page, own ?? null, openNow.current.incident !== '')
  }, [])
  const [order, setOrder] = useState<string[]>([])
  const onOrder = useCallback((drawn: AlertRule[]) => setOrder(drawn.map((rule) => String(rule.id))), [])
  const at = openID ? order.indexOf(openID) : -1
  const step = (delta: -1 | 1) => {
    const target = order[at + delta]
    return at < 0 || target === undefined || busy ? undefined : () => openPanel(target)
  }
  // Incidents step through the table that holds the open one: Open, or Recovered.
  const [openOrder, setOpenOrder] = useState<string[]>([])
  const [recoveredOrder, setRecoveredOrder] = useState<string[]>([])
  const onOpenOrder = useCallback((drawn: AlertIncident[]) => setOpenOrder(drawn.map((incident) => String(incident.id))), [])
  const onRecoveredOrder = useCallback((drawn: AlertIncident[]) => setRecoveredOrder(drawn.map((incident) => String(incident.id))), [])
  const incidentOrder = openIncidentID && recoveredOrder.includes(openIncidentID) ? recoveredOrder : openOrder
  const incidentAt = openIncidentID ? incidentOrder.indexOf(openIncidentID) : -1
  const incidentStep = (delta: -1 | 1) => {
    const target = incidentOrder[incidentAt + delta]
    return incidentAt < 0 || target === undefined ? undefined : () => openIncidentPanel(target)
  }

  /**
   * Saves, then returns the acknowledged rule, or the failure. The outcome belongs to the rule it saved: if the panel
   * has moved to another rule meanwhile, a failure is said on the page and a new rule does not take the panel back.
   * Enabled-only, it changes nothing else of the rule as the controller holds it then.
   */
  const saveRule = async (draft: AlertRuleInput, id: number | undefined, enabledOnly = false): Promise<AlertRule | string> => {
    const subject = id == null ? 'new' : String(id)
    setPanelNotice(null)
    let stored: AlertRule | null = null
    const failure = await mutate(async () => {
      const result = enabledOnly && id != null ? await api.setAlertRuleEnabled(id, draft.enabled) : await api.saveAlertRule(draft, id)
      stored = result
      acknowledgeRules((current) => current.some((rule) => rule.id === result.id)
        ? current.map((rule) => rule.id === result.id ? result : rule)
        : [...current, result])
    })
    const stillShown = openNow.current.rule === subject
    const outcome = failure ?? (stored as AlertRule | null) ?? 'The controller did not return the saved rule.'
    if (typeof outcome === 'string') {
      if (!stillShown) setError(`${draft.name || 'The rule'} was not saved: ${outcome}`)
      return outcome
    }
    setPanelNotice({ id: String(outcome.id), text: 'Alert rule saved.' })
    if (id == null && stillShown) openPanel(String(outcome.id))
    return outcome
  }
  const deleteRule = async (id: number) => {
    setPanelNotice(null)
    return mutate(async () => {
      await api.deleteAlertRule(id)
      acknowledgeRules((current) => current.filter((rule) => rule.id !== id))
      // Acknowledged: the panel closes now, not after the reload, so it never shows the rule as lost. Only its own
      // panel: if another rule was opened meanwhile, that one stays. The closing panel hands focus to the table.
      if (openNow.current.rule === String(id)) setQuery({ rule: '' })
      setNotice('Rule deleted.')
    })
  }

  // A rule row holds no measurement, so the source is named short; values carry the full vantage point.
  const ruleSource = (rule: AlertRule) => rule.condition === 'speed_below_plan' ? 'Controller host' : target(rule)
  const ruleColumns: Column<AlertRule>[] = [
    // Grouped, the category is the group header's, a row hidden from assistive technology, and below 720 px the
    // Category cell is not drawn: the list row says it in hidden text (table rows have the cell; Alerts.css).
    { key: 'name', header: 'Rule', render: (rule) => <span data-rule={rule.id}>{rule.name}<span className="dg-sr-only" data-list-only>, {categoryLabel(rule.category)}</span></span>, sortBy: (rule) => rule.name.toLocaleLowerCase() },
    { key: 'category', header: 'Category', width: 112, render: (rule) => categoryLabel(rule.category), sortBy: (rule) => categoryRank(rule.category) * 10 + urgencyRank(rule.urgency) },
    { key: 'urgency', header: 'Urgency', kind: 'state', width: 120, render: (rule) => <Urgency urgency={rule.urgency} />, sortBy: (rule) => urgencyRank(rule.urgency) },
    { key: 'device', header: 'Device or source', kind: 'name', width: 168, render: ruleSource, sortBy: ruleSource },
    { key: 'condition', header: 'Condition', width: 152, render: (rule) => conditionLabel(rule.condition), sortBy: (rule) => conditionLabel(rule.condition) },
    { key: 'threshold', header: 'Threshold', kind: 'number', width: 136, render: threshold },
    { key: 'hold', header: 'Evaluation', kind: 'number', width: 112, render: evaluation, sortBy: (rule) => rule.hold_seconds },
    { key: 'state', header: 'State', kind: 'state', width: 168, render: (rule) => <RuleState rule={rule} />, sortBy: (rule) => RULE_STATE[rule.state]?.word ?? rule.state },
    { key: 'enabled', header: 'Enabled', width: 88, render: (rule) => rule.enabled ? 'Yes' : 'No', sortBy: (rule) => rule.enabled ? 0 : 1 },
  ]

  const incidentColumns = (resolved: boolean): Column<AlertIncident>[] => [
    {
      key: 'rule', header: 'Rule', sortBy: (incident) => incident.rule_name.toLocaleLowerCase(),
      // In list rows the state cell already says "awaiting evidence" (Alerts.css), so the name is the rule's alone.
      render: (incident) => <><span data-incident={incident.id}>{incident.rule_name}</span>{awaiting(incident) && <span className="alerts-reason alerts-name-awaiting"> · awaiting evidence</span>}</>,
    },
    // An open incident is drawn in its urgency's colour; a recovered one names its urgency without a dot, so a past
    // problem never reads as a current one.
    { key: 'urgency', header: 'Urgency', kind: 'state', width: 120,
      render: (incident) => resolved ? urgencyOf(incident.urgency).word : <Urgency urgency={incident.urgency} />, sortBy: (incident) => urgencyRank(incident.urgency) },
    // Next to the urgency, so a failed delivery is never pushed past the table's edge; a state cell, so it wraps.
    { key: 'delivery', header: 'Delivery', kind: 'state', width: 200, render: (incident) => <DeliveryCell incident={incident} /> },
    { key: 'category', header: 'Category', width: 112, priority: 3, render: (incident) => categoryLabel(incident.category), sortBy: (incident) => categoryRank(incident.category) },
    { key: 'device', header: 'Device', kind: 'name', width: 168, render: incidentSource, sortBy: incidentSource },
    // The rule's name usually says the condition; it goes first when the table is narrower than 1024 px.
    { key: 'condition', header: 'Condition', width: 152, priority: 3, render: (incident) => conditionLabel(incident.condition) },
    // An open incident keeps the value it opened with (a below-plan one, its newest test's); a recovered one, the value
    // it recovered on: the header says which, so neither reads as a measurement taken now.
    { key: 'value', header: resolved ? 'Value at recovery' : speedIncidents ? 'Value' : 'Value when opened', kind: 'number',
      width: speedIncidents ? 336 : flappingIncidents ? 136 : 96, render: incidentValue },
    { key: 'started', header: 'Started', width: 128, render: (incident) => dateTime(incident.started_at), sortBy: (incident) => incident.started_at },
    ...(resolved ? [{ key: 'resolved', header: 'Recovered', width: 128, render: (incident: AlertIncident) => when(incident.resolved_at), sortBy: (incident: AlertIncident) => incident.resolved_at ?? 0 }] : []),
  ]
  // Below 720 px: the state word, then the device with its time, and a failed delivery (the one delivery state that
  // needs you; the row opens every fact, the error included).
  const incidentList = (resolved: boolean) => ({
    state: { header: 'State', render: (incident: AlertIncident) => <IncidentState incident={incident} awaiting={awaiting(incident)} /> },
    facts: [
      // A recovered row has no coloured state, so its urgency is said here, in words.
      { header: resolved ? 'Urgency, device and recovery' : 'Device and start', render: (incident: AlertIncident) =>
        `${resolved ? `${urgencyOf(incident.urgency).word} · ` : ''}${incidentTarget(incident)} · ${resolved ? `Recovered ${when(incident.resolved_at)}` : `Started ${dateTime(incident.started_at)}`}` },
      { header: 'Delivery', render: (incident: AlertIncident) => <DeliveryFact incident={incident} /> },
    ],
  })

  const open = incidents.filter((incident) => incident.state === 'firing')
  // Open incidents most urgent first; the sort is stable, so the server's newest-first order holds within an urgency.
  const openShown = open.filter((incident) => matches(incident, classFilter)).sort((a, b) => urgencyRank(a.urgency) - urgencyRank(b.urgency))
  const recovered = incidents.filter((incident) => incident.state === 'resolved')
  const openTotal = data ? openIncidentCount(data) : 0
  const hiddenOpen = openTotal - open.length
  // Rules by category in D23's order, most urgent first within one, so the group headers never split.
  const rulesShown = rules.filter((rule) => matches(rule, classFilter))
    .sort((a, b) => categoryRank(a.category) - categoryRank(b.category) || urgencyRank(a.urgency) - urgencyRank(b.urgency))
  /** The two filter chips. The server lists every rule, so their counts cover all of them; it lists only the newest
   *  100 incidents, so incident counts cover the rows loaded here. */
  const filterActive = classFilter.category !== '' || classFilter.urgency !== ''
  const classFilters = (rows: ClassFilter[], counted: 'all' | 'loaded') => ({
    counted,
    fields: [
      { key: 'urgency', label: 'Urgency', options: facet(rows, 'urgency', classFilter), selected: urgencyParam,
        onChange: (value: string) => setQuery({ urgency: value }), optionLabel: (value: string) => urgencyOf(value).word },
      { key: 'category', label: 'Category', options: facet(rows, 'category', classFilter), selected: categoryParam,
        onChange: (value: string) => setQuery({ category: value }), optionLabel: categoryLabel },
    ],
  })
  const enabledRules = rules.filter((rule) => rule.enabled).length
  // "Watching" only while the controller is evaluating; otherwise the rules are merely enabled.
  const evaluating = data?.evaluated_at != null && !evaluationStale
  const watching = rules.length === 0
    ? 'No alert rules exist yet.'
    : enabledRules === 0
      ? 'No rule is enabled, so nothing is being watched.'
      : `${decimal(enabledRules)} ${enabledRules === 1 ? 'rule is' : 'rules are'} ${evaluating ? 'watching' : 'enabled'}.`
  const loading = !data && !loadError
  const gridStatus = { loading, loadedAt, staleAfter: 2 * REFRESH_SECONDS }
  // Clearing the last filter while no open incident is listed removes the grid, and with it the control it handed
  // focus to: the Open heading takes focus instead of the page.
  const openHeading = useRef<HTMLHeadingElement>(null)
  const hadFilter = useRef(filterActive)
  const openListed = open.length > 0
  useEffect(() => {
    if (hadFilter.current && !filterActive && !openListed && document.activeElement === document.body) openHeading.current?.focus()
    hadFilter.current = filterActive
  }, [filterActive, openListed])

  const incidentsTab = <>
    <p className="insights-caveat alerts-caveat">
      <span>Newest 100 retained incidents. Unknown evidence is not a recovery signal.</span>
      {data && <span>Last evaluation: {when(data.evaluated_at)}.</span>}
    </p>
    <section className="alerts-section" aria-labelledby="alerts-open-heading">
      <h2 id="alerts-open-heading" ref={openHeading} tabIndex={-1} className="alerts-heading">Open</h2>
      {/* Filtered, the grid says that nothing matches; one empty sentence, never two. */}
      {data && open.length === 0 && hiddenOpen === 0 && !filterActive && <p className="alerts-empty">No open incidents. {watching}</p>}
      {data && open.length === 0 && hiddenOpen > 0 && <p className="insights-state">
        <span className="insights-dot" data-tone="critical" aria-hidden="true" />
        <span>{decimal(hiddenOpen)} {hiddenOpen === 1 ? 'incident is' : 'incidents are'} open. None is among the newest 100 retained incidents, so they cannot be listed here.</span>
      </p>}
      {/* An active filter keeps its toolbar, and so its Clear filters, after the last listed open incident recovers. */}
      {(loading || open.length > 0 || filterActive) && <DataGrid
        tableLabel="Open incidents" noun="open incidents" rows={openShown} columns={incidentColumns(false)} rowKey={(incident) => String(incident.id)}
        // Filtered, the count says how many of all the open incidents match (those beyond the newest 100 have no
        // known class, so a filter can never claim them), even when every listed one does.
        count={open.length > 0 ? (filterActive ? `${decimal(openShown.length)} of ${decimal(openTotal)} open` : `${decimal(openTotal)} open`) : undefined} status={gridStatus}
        filters={classFilters(open, 'loaded')}
        list={incidentList(false)}
        onRowClick={(incident) => { openIncidentPanel(String(incident.id)); setFocusRequest((n) => n + 1) }}
        panel={{ key: openIncident?.state === 'firing' ? String(openIncident.id) : null, docked: mode === 'docked', onFollow: (incident) => openIncidentPanel(String(incident.id)), onClose: closeIncident, onOrder: onOpenOrder }}
      />}
      {open.length > 0 && hiddenOpen > 0 && <p className="alerts-note">
        {decimal(hiddenOpen)} more open {hiddenOpen === 1 ? 'incident is' : 'incidents are'} not among the newest 100 retained incidents shown.
      </p>}
    </section>
    {recovered.length > 0 && <section className="alerts-section" aria-labelledby="alerts-recovered-heading">
      <h2 id="alerts-recovered-heading" className="alerts-heading">Recovered</h2>
      <DataGrid
        tableLabel="Recovered incidents" noun="recovered incidents" rows={recovered} columns={incidentColumns(true)} rowKey={(incident) => String(incident.id)}
        count={`${decimal(recovered.length)} recovered`} status={gridStatus} list={incidentList(true)}
        onRowClick={(incident) => { openIncidentPanel(String(incident.id)); setFocusRequest((n) => n + 1) }}
        panel={{ key: openIncident?.state === 'resolved' ? String(openIncident.id) : null, docked: mode === 'docked', onFollow: (incident) => openIncidentPanel(String(incident.id)), onClose: closeIncident, onOrder: onRecoveredOrder }}
      />
    </section>}
  </>

  const rulesTab = <>
    {!owner && <p className="alerts-note">{OWNER_ONLY}</p>}
    <DataGrid
      tableLabel="Alert rules" noun="rules" rows={rulesShown} columns={ruleColumns} rowKey={(rule) => String(rule.id)}
      count={rules.length === 0 ? undefined : filterActive ? `${decimal(rulesShown.length)} of ${decimal(rules.length)} rules`
        : `${decimal(rules.length)} ${rules.length === 1 ? 'rule' : 'rules'}`}
      filters={rules.length > 0 ? classFilters(rules, 'all') : undefined}
      group={{ of: (rule) => rule.category, label: (rule) => categoryLabel(rule.category), column: 'category' }}
      action={owner && <Button kind="primary" onClick={() => { openPanel('new'); setFocusRequest((n) => n + 1) }} disabled={busy || !data}>Create rule</Button>}
      onRowClick={(rule) => { openPanel(String(rule.id)); setFocusRequest((n) => n + 1) }}
      status={gridStatus}
      // Below 720 px the urgency is said where the colour is not, with the target on the same full-width line, so a
      // long name at 200% text is cut at the end rather than broken into letters.
      list={{ state: 'state', facts: [{ header: 'Urgency and target', wide: true, render: (rule: AlertRule) => `${urgencyOf(rule.urgency).word} · ${ruleSource(rule)}` }] }}
      empty="No alert rules yet. Start with a gateway offline rule, then add sustained latency or packet loss if those matter to you."
      panel={{
        key: openRule ? String(openRule.id) : null,
        docked: mode === 'docked',
        onFollow: (rule) => openPanel(String(rule.id)),
        onClose: closePanel,
        onOrder,
      }}
    />
  </>

  const delivery = data?.delivery
  const enabled = data?.channels.filter((channel) => channel.enabled) ?? []
  const count = (n: number, one: string, many: string) => n > 0 ? `${decimal(n)} ${n === 1 ? one : many}` : ''
  const browsers = enabled.filter((channel) => channel.kind === 'webpush').length
  const outlets = [delivery?.enabled && delivery.configured ? 'webhook' : '', count(enabled.length - browsers, 'channel', 'channels'),
    count(browsers, 'browser with push', 'browsers with push')].filter(Boolean)
  const outletText = outlets.length < 2 ? outlets.join('') : `${outlets.slice(0, -1).join(', ')} and ${outlets.at(-1)}`
  const deliveryTab = data && delivery && <>
  <section className="alerts-section alerts-delivery" aria-labelledby="alerts-webhook-heading">
    <p className="alerts-text">Rules work in app without an external service. Each place below sends on its own: one that is down or slow never holds up another. No automatic test notification is sent when you save.</p>
    <PropList>
      <PropRow label="Delivery">{outlets.length === 0 ? 'In app only' : `In app, ${outletText}`}</PropRow>
    </PropList>
    <h2 id="alerts-webhook-heading" className="alerts-heading">Webhook</h2>
    <PropList>
      <PropRow label="Destination">{delivery.configured ? delivery.host : 'Not configured'}</PropRow>
      <PropRow label="Sending">{delivery.enabled && delivery.configured ? 'On' : 'Off'}</PropRow>
      <PropRow label="Last attempt">{when(delivery.last_attempt_at)}</PropRow>
      <PropRow label="Last successful delivery">{when(delivery.last_success_at)}</PropRow>
    </PropList>
    {delivery.last_error && <StateLine tone="warning">Delivery needs attention: {delivery.last_error}</StateLine>}
    <p className="alerts-text">An enabled webhook sends incident details, including device and rule names, to the destination you configure.</p>
    {!owner && <p className="alerts-note">{OWNER_ONLY}</p>}
    {owner && <form onSubmit={async (event) => {
      event.preventDefault()
      const settings = { enabled: deliveryEnabled, ...(url ? { url } : {}), ...(clearToken ? { bearer_token: '' } : token ? { bearer_token: token } : {}) }
      const ok = await run(() => saveDelivery(settings), 'Notification delivery saved.')
      setToken(''); setURL(''); if (ok) { setClearToken(false); setDeliveryEnabled(null) }
    }}>
      <fieldset className="alerts-fields" disabled={busy}>
        <Field label={delivery.configured ? 'Replace webhook URL (optional)' : 'HTTPS webhook URL'} type="url" value={url} placeholder="https://notifications.example/webhook" autoComplete="off" onChange={(event) => setURL(event.target.value)} />
        <Field label="Replace bearer token (optional)" type="password" value={token} autoComplete="new-password" onChange={(event) => { setToken(event.target.value); setClearToken(false) }} />
      </fieldset>
      <p className="alerts-text">HTTPS public destinations only. Redirects and private-network targets are blocked. Existing URL and token stay unchanged when their fields are blank.</p>
      <label className="alerts-checkbox"><input type="checkbox" checked={clearToken} disabled={busy} onChange={(event) => { setClearToken(event.target.checked); setToken('') }} />Remove the stored bearer token</label>
      <label className="alerts-checkbox"><input type="checkbox" checked={deliveryEnabled} disabled={busy} onChange={(event) => setDeliveryEnabled(event.target.checked)} />Send automatic alerts to this webhook</label>
      <div className="alerts-actions"><button type="submit" className="ui-button" data-kind="primary" data-focus="save-delivery" disabled={busy}>Save webhook settings</button>
        {delivery.configured && (confirmClear ? <span className="alerts-confirm" role="group" aria-labelledby="alerts-removal-question"><span id="alerts-removal-question">Remove this destination?</span>
          <button type="button" className="ui-button" data-kind="default" data-focus="confirm-removal" disabled={busy} onClick={async () => {
            if (await run(() => saveDelivery({ enabled: false, url: '', bearer_token: '' }), 'Webhook removed.')) {
              setConfirmClear(false); setURL(''); setToken(''); setDeliveryEnabled(null); focusNext.current = 'save-delivery'
            } else focusNext.current = 'confirm-removal'
          }}>Confirm removal</button>
          <button type="button" className="ui-button" data-kind="default" disabled={busy} onClick={() => { setConfirmClear(false); focusNext.current = 'remove-webhook' }}>Cancel</button></span>
          : <button type="button" className="ui-button" data-kind="default" data-focus="remove-webhook" disabled={busy} onClick={() => { setConfirmClear(true); focusNext.current = 'confirm-removal' }}>Remove webhook</button>)}
      </div>
    </form>}
  </section>
  <AlertChannels
    channels={data.channels}
    privateNtfy={data.private_ntfy}
    push={data.push}
    owner={owner}
    onChannel={(channel) => acknowledge((current) => ({ ...current,
      channels: current.channels.some((item) => item.id === channel.id)
        ? current.channels.map((item) => item.id === channel.id ? channel : item) : [...current.channels, channel] }))}
    // A removed channel's outcomes leave the loaded incidents with its card, so a failed refresh never leaves it
    // counted, or named by number, on an incident.
    onRemoved={(id) => acknowledge((current) => ({ ...current, channels: current.channels.filter((item) => item.id !== id),
      incidents: current.incidents.map((incident) => incident.channels?.some((outcome) => outcome.channel === id)
        ? { ...incident, channels: incident.channels.filter((outcome) => outcome.channel !== id) } : incident) }))}
    onPrivateNtfy={(setting) => acknowledge((current) => ({ ...current, private_ntfy: setting }))}
  />
  </>

  // A failed refresh and an old evaluation are said on the page, and again in a modal panel (below 1280 px), which
  // covers the page and makes it inert. A docked panel leaves the page's line in view, and a second copy would be
  // announced twice.
  const loadFailure = loadError && <StateLine tone="critical" onRetry={() => void refresh()}>
    Alerts could not refresh: {loadError}{data && '. Last successful state remains visible.'}
  </StateLine>
  const evaluationNote = data && (data.evaluated_at == null || evaluationStale) && <p className="insights-state" role="status">
    <span className="insights-dot" data-tone="warning" aria-hidden="true" />
    <span>{data.evaluated_at == null ? EVALUATION_PENDING : EVALUATION_OLD}</span>
  </p>
  const panelFreshness = mode !== 'docked' && <>{loadFailure}{evaluationNote}</>

  return <div ref={pageRef} className="alerts-page">
    <div className="alerts-bar">
      <PageTabs label="Alerts sections" idPrefix="alerts" current={tab} onSelect={selectTab}
        tabs={TABS.map((item) => ({ ...item, href: item.id === 'incidents' ? '/alerts' : `/alerts?tab=${item.id}` }))} />
      <Button onClick={() => void refresh()} disabled={busy}>Refresh</Button>
    </div>
    <div className="alerts-content" role="tabpanel" id="alerts-panel" aria-labelledby={`alerts-tab-${tab}`}>
      {loadFailure}
      {error && <StateLine tone="critical">{error}</StateLine>}
      {notice && <p className="alerts-notice" role="status">{notice}</p>}
      {tab !== 'delivery' && evaluationNote}
      {(data || loading) && (tab === 'incidents' ? incidentsTab : tab === 'rules' ? rulesTab : deliveryTab)}
    </div>
    {data && openID && (openID === 'new' ? owner : true) && <RulePanel
      key="rule-panel"
      id={openID}
      rule={openID === 'new' ? null : openRule ?? null}
      owner={owner}
      // The rule's open incident, as the controller names it: while it is open the controller accepts only a change
      // of Enabled, so the form says so, and links to it when it is among the newest 100 listed. Only against an
      // older controller that does not name the incident do the rule state and the listed incidents lock it, so a
      // save answering "none" unlocks it even when the refresh after it fails.
      openIncident={openRule ? incidents.find((incident) => incident.state === 'firing' && (openRule.open_incident_id !== undefined
        ? incident.id === openRule.open_incident_id : incident.rule_id === openRule.id)) ?? null : null}
      locked={openRule != null && (openRule.open_incident_id !== undefined ? openRule.open_incident_id !== null
        : openRule.state === 'firing' || incidents.some((incident) => incident.rule_id === openRule.id && incident.state === 'firing'))}
      onOpenIncident={(incident) => { setQuery({ tab: '', rule: '', incident: String(incident) }); setFocusRequest((n) => n + 1) }}
      busy={busy}
      devices={devices}
      target={target}
      notice={panelNotice?.id === openID ? panelNotice.text : ''}
      onSave={saveRule}
      onDelete={deleteRule}
      onPrevious={step(-1)}
      onNext={step(1)}
      onClose={closePanel}
      focusRow={focusRow}
      focusRequest={focusRequest}
      freshness={panelFreshness}
    />}
    {data && openIncidentID && <IncidentPanel
      key="incident-panel"
      id={openIncidentID}
      incident={openIncident ?? null}
      rule={openIncident ? rules.find((rule) => rule.id === openIncident.rule_id) ?? null : null}
      channels={data.channels}
      target={incidentTarget}
      onOpenRule={(id) => { openPanel(String(id)); setFocusRequest((n) => n + 1) }}
      onPrevious={incidentStep(-1)}
      onNext={incidentStep(1)}
      onClose={closeIncident}
      focusRow={focusIncidentRow}
      focusRequest={focusRequest}
      freshness={panelFreshness}
    />}
  </div>
}

/**
 * One rule in the property panel: its state and why, what to check, and the
 * rule itself, editable by the owner. A new rule is the same form, disabled
 * until the owner enables it. Save, Cancel and the two-step delete sit in the
 * panel footer.
 */
function RulePanel({
  id, rule, owner, openIncident, locked, onOpenIncident, busy, devices, target, notice, onSave, onDelete, onPrevious, onNext, onClose, focusRow, focusRequest, freshness,
}: {
  /** The rule's id as in the URL, or `new`. */
  id: string
  /** Null for a new rule, or for an id the controller no longer holds. */
  rule: AlertRule | null
  owner: boolean
  /** The rule's open incident when it is listed, for the link beside the lock notice. */
  openIncident: AlertIncident | null
  /** An incident of this rule is open: the controller accepts only a change of Enabled until it recovers. */
  locked: boolean
  onOpenIncident: (id: number) => void
  busy: boolean
  devices: Device[]
  /** Where the rule is observed: its device, the client it follows, or the controller host for a below-plan rule. */
  target: (rule: Pick<AlertRule, 'condition' | 'device_id' | 'mac'>) => string
  notice: string
  /** The acknowledged rule, or the failure. Enabled-only changes nothing else of the rule as stored. */
  onSave: (draft: AlertRuleInput, id: number | undefined, enabledOnly: boolean) => Promise<AlertRule | string>
  onDelete: (id: number) => Promise<string | null>
  onPrevious?: () => void
  onNext?: () => void
  onClose: () => void
  focusRow: () => boolean
  focusRequest: number
  /** A failed refresh or an old evaluation: the panel covers the page that says it below 1280 px. */
  freshness: ReactNode
}) {
  const isNew = id === 'new'
  const initial = (): AlertRuleInput => rule ? inputOf(rule) : { ...newRule(), device_id: devices[0]?.id ?? 0 }
  const [edit, setDraft] = useState<AlertRuleInput>(initial)
  // Locked, the form shows the rule as stored with only Enabled from the owner, and Save sends only Enabled: an edit
  // typed before the incident opened is neither shown nor sent, nor does it block the save.
  const draft = locked && rule ? { ...inputOf(rule), enabled: edit.enabled } : edit
  // An existing rule's urgency was chosen; a new rule's follows its condition's default until the owner picks one,
  // even a pick equal to the default, so a later condition change does not undo it.
  const [urgencyChosen, setUrgencyChosen] = useState(!isNew)
  const [formFor, setFormFor] = useState(id)
  const [confirmDelete, setConfirmDelete] = useState(false)
  const [error, setError] = useState('')
  // Another subject (a row, previous, next, or the id a new rule was saved under): the form always starts from it,
  // so no draft is ever submitted against a rule it was not written for. A just-created rule is already in `rules`
  // as the controller acknowledged it, so its form starts from that record.
  if (formFor !== id) {
    setFormFor(id)
    setDraft(initial())
    setUrgencyChosen(id !== 'new')
    setConfirmDelete(false)
    setError('')
  }

  const name = isNew ? 'New alert rule' : rule?.name ?? `Rule ${id}`
  const reportOpen = useContext(OpenPanelContext)
  const close = useRef(onClose)
  close.current = onClose
  useEffect(() => { reportOpen({ name, close: () => close.current() }) }, [name, reportOpen])
  useEffect(() => () => reportOpen(null), [reportOpen])

  const formID = 'alert-rule-form'
  const shown = useRef(id)
  shown.current = id
  const submit = async (event: FormEvent) => {
    event.preventDefault()
    setError('')
    // The controller's bounds, checked here too so the owner hears them before a round trip. A share never exceeds
    // 100 %, so a memory rule must stay below it to be able to fire. A locked rule's stored settings are not re-judged.
    if (!locked && draft.condition === 'roam_rate' && !(Number.isInteger(draft.threshold) && draft.threshold >= 1 && draft.threshold <= 100_000)) {
      setError('The roam threshold must be a whole number of roams from 1 to 100,000.')
      return
    }
    if (!locked && draft.condition === 'speed_below_plan' && !(Number.isInteger(draft.threshold) && draft.threshold >= 1 && draft.threshold <= 100)) {
      setError('The below-plan threshold must be a whole percentage of the plan from 1 to 100.')
      return
    }
    if (!locked && draft.condition === 'port_flapping' && !(Number.isInteger(draft.threshold) && draft.threshold >= 2 && draft.threshold <= 11)) {
      setError('The flapping threshold must be a whole number of link changes from 2 to 11: one drop and return (2) never fires, and an hour of five-minute reads shows at most 12.')
      return
    }
    if (!locked && draft.condition === 'temperature_high' && !(Number.isInteger(draft.threshold) && draft.threshold >= 1 && draft.threshold <= 149)) {
      setError('The temperature threshold must be a whole number of degrees from 1 to 149 °C.')
      return
    }
    if (!locked && draft.condition === 'port_degraded' && !(Number.isInteger(draft.threshold) && draft.threshold >= 1 && draft.threshold <= 1_000_000_000)) {
      setError('The error threshold must be a whole number of errors in an hour from 1 to 1,000,000,000.')
      return
    }
    if (!locked && port && draft.hold_seconds < PORT_HOLD_MIN_SECONDS) {
      setError('A port rule must be sustained for at least 5 minutes, one port read.')
      return
    }
    if (!locked && wireguard && draft.hold_seconds < WIREGUARD_HOLD_MIN_SECONDS) {
      setError('A WireGuard rule must be sustained for at least 5 minutes, one WireGuard read.')
      return
    }
    if (!locked && !isOffline(draft.condition) && !port && !wireguard && draft.condition !== 'speed_below_plan' && draft.condition !== 'roam_rate' && draft.condition !== 'temperature_high' && (!(draft.threshold > 0) ||
      (shareCondition(draft.condition) && draft.threshold >= 100) || (draft.condition === 'wan_loss' && draft.threshold > 100))) {
      setError(draft.condition === 'memory_use' ? 'The memory threshold must be greater than zero and below 100%.'
        : draft.condition === 'cpu_use' ? 'The CPU threshold must be greater than zero and below 100%.'
        : draft.condition === 'wan_loss' ? 'The loss threshold must be greater than zero and at most 100%.' : 'The latency threshold must be greater than zero.')
      return
    }
    const subject = id
    const outcome = await onSave(draft, rule?.id, locked && rule != null)
    // Only into the form of the rule it saved: the panel may show another rule by now. A new rule's form has
    // become the saved rule's.
    const own = shown.current === subject || (subject === 'new' && typeof outcome !== 'string' && shown.current === String(outcome.id))
    if (!own) return
    // The form's baseline becomes the record the controller acknowledged, so Cancel returns to it.
    if (typeof outcome === 'string') setError(outcome)
    else setDraft(inputOf(outcome))
  }
  const condition = CONDITIONS[draft.condition]
  const speed = draft.condition === 'speed_below_plan'
  const roaming = draft.condition === 'roam_rate'
  const port = isPortCondition(draft.condition)
  // A stale-handshake rule has no threshold of its own: each peer's is set on the peer, on the device's WireGuard tab.
  const wireguard = draft.condition === 'wireguard_stale'
  // A client rule is made from the client's panel and follows that one MAC: its condition and client stay fixed.
  const client = draft.condition === 'client_offline'
  // A port rule judges a switch's ports: only devices with a Ports view are offered. A ghost rule needs a switch
  // confirmed as DSA: a swconfig port has no interface for the forwarding table to name. A rule already saved on
  // another device keeps its device in the list so it is shown as it is; the controller refuses to save it there.
  const ghost = draft.condition === 'port_ghost'
  const choices = port
    ? devices.filter((device) => device.switch_ports && (!ghost || device.switch_ports === 'dsa' || device.id === draft.device_id))
    : devices

  const enabledBox = <>
    <label className="alerts-checkbox"><input type="checkbox" checked={draft.enabled} disabled={busy} aria-describedby={draft.condition === 'wireguard_stale' ? 'alerts-wg-enable-help' : undefined}
      onChange={(event) => setDraft({ ...draft, enabled: event.target.checked })} />Enable this rule</label>
    {draft.condition === 'wireguard_stale' && <p className="alerts-panel-notice" id="alerts-wg-enable-help">Save with this box checked to evaluate this rule. This device logs handshake events while at least one WireGuard rule is enabled.</p>}
  </>
  // What the condition reads and when it awaits evidence, beside the threshold it qualifies; the threshold and
  // sustained-time fields name it as their description.
  const evidenceID = `${formID}-evidence`
  const evidenceHelp = speed
    ? <>
      <p className="alerts-text" id={evidenceID}>The latest completed Cloudflare test is compared with the plan it ran under, as a whole percentage rounded down: 79.6% is 79%, below an 80% threshold. The lower of download and upload decides; a direction the plan leaves empty is ignored. A test against the Owner’s own LibreSpeed server measures the path to that server, not the internet connection, so it is never used.</p>
      <details className="alerts-details">
        <summary>Which tests count?</summary>
        <p className="alerts-text">At each evaluation, about once a minute, the rule uses the latest completed test someone ran, so it says nothing about the line between tests. A failed or cancelled test is skipped and never opens or recovers an incident. 24 hours after the latest completed test the rule awaits evidence until someone runs another. After the plan changes, an earlier test is not compared with the new plan: the rule says so and waits for a new test.</p>
      </details>
    </>
    : <p className="alerts-text" id={evidenceID}>{client
      ? 'Offline when no access point or router has a current sighting of this client, as the Clients screen counts online, while every one that last saw it can still be read. When one of them can’t be reached, the controller can’t tell whether the client is online: no new incident opens, and an open one stays open. A phone that leaves Wi-Fi while asleep is offline until it rejoins, so keep the sustained time longer than its sleep.'
      : draft.condition === 'memory_use'
      ? 'The device’s stored memory share, averaged over five minutes. Only the newest complete reading from the last ten minutes counts; a missing, old or invalid reading leaves the rule awaiting evidence.'
      : draft.condition === 'cpu_use'
      ? 'The device’s stored CPU share (busy over total across all cores), averaged over five minutes. The rule fires when the newest complete five-minute average stays above the threshold (greater than 0% and below 100%) for the whole sustained time; only a reading from the last ten minutes counts. A router that does not allow the /proc/stat read, or has just restarted, has no reading, so the rule awaits evidence rather than reading 0%.'
      : draft.condition === 'temperature_high'
      ? 'Fires when the five-minute average of the device’s hottest thermal zone stays above the threshold for the whole sustained time. With no current reading (no sensor, a refused read, a zone not yet read, or polling paused) the rule waits: it never reads 0 °C and opens or recovers no incident.'
      : roaming
        ? 'Roams to or from this access point in the last hour, counted from the retained association history. A roam is logged by the access point the client joins, so every Wi-Fi router’s log must have been read without a break for that hour, and this access point must log Wi-Fi associations (hostapd), or the rule awaits evidence. A wired router therefore never fires, and a gap, a stale read, a router removed within the hour or history removed by retention never opens or recovers an incident.'
      : draft.condition === 'port_flapping'
        ? 'Counts the link changes seen between the switch’s port reads, about five minutes apart, over the last hour, on the port with the most. Only observed changes are counted: a link that drops and comes back between two reads is not seen, so the true number is at least this. A gap in the readings is never bridged and a port whose link is unknown is not judged. The rule fires above the threshold: a threshold of 2 needs at least 3 observed changes in an hour, so one drop and return never fires.'
      : draft.condition === 'port_degraded'
        ? 'Either can open an incident on its own: a port whose link is up below the speed expected of it, or a port whose receive and transmit errors together in the last hour are above this number. The expected speed is the highest the port negotiated in the last seven days unless the owner sets one on the Ports view. swconfig switches give no error counts, so only speed counts there. A port with no current reading decides nothing.'
      : draft.condition === 'port_ghost'
        ? 'Two waits apply, one after the other. First, the 15-minute wait (one topology cycle) starts once both are true: the port’s link is down or it is marked “nothing should be connected here”, and the bridge has seen the address on it. A forwarding-table read after that wait that still shows the address there makes it a ghost; an address that ages out or is flushed when a cable is pulled is gone by then, so it never counts. Then the rule fires once later reads, each fresh, have kept showing a ghost for the whole sustained time below; a missed read starts that time again. Ports opted out on the Ports view are left out.'
      : wireguard
        ? 'An incident opens when every read (about every five minutes) across the sustained time finds at least one peer past its threshold, not necessarily the same one. With no current read or no peer with a threshold, the rule waits and opens or recovers no incident. A handshake age is not proof of connectivity: an idle peer stops handshaking.'
      : draft.condition === 'device_offline'
        ? 'Offline rules need an adopted device that has answered before and is still polled; a collection gap alone never confirms recovery.'
        : 'WAN rules need fresh stored gateway probes; missing measurements leave the rule awaiting evidence.'}</p>
  const form = <form id={formID} className="alerts-panel-form" onSubmit={submit}>
    {/* Locked, the one thing that can change sits with the notice, above the settings it leaves alone. */}
    {locked && <div className="alerts-lock">
      <p className="alerts-notice" id="alerts-rule-locked">
        <strong>Rule settings are locked until the open incident recovers.</strong> You can still disable or enable the rule.
        {openIncident
          ? <> <button type="button" className="insights-text-button" onClick={() => onOpenIncident(openIncident.id)}>Open the incident</button></>
          : ' The incident is older than the newest 100 retained incidents listed here, so it cannot be opened from this page.'}
      </p>
      {enabledBox}
    </div>}
    <fieldset disabled={busy || locked} className="alerts-fields alerts-fields-panel" aria-describedby={locked ? 'alerts-rule-locked' : undefined}>
      <Field label="Rule name" value={draft.name} required maxLength={80} onChange={(event) => setDraft({ ...draft, name: event.target.value })} />
      {client
        ? <PropList>
          <PropRow label="Condition">{conditionLabel(draft.condition)}</PropRow>
          {rule?.client_name && <PropRow label="Client">{rule.client_name}</PropRow>}
          <PropRow label="MAC" copy>{draft.mac}</PropRow>
        </PropList>
        : <label>Condition<select value={draft.condition} onChange={(event) => {
          const next = event.target.value as AlertCondition
          const toSpeed = next === 'speed_below_plan'
          const toPort = isPortCondition(next)
          const toWireGuard = next === 'wireguard_stale'
          // A ghost rule needs a switch confirmed as DSA; the other port rules any switch with a Ports view.
          const switches = devices.filter((device) => next === 'port_ghost' ? device.switch_ports === 'dsa' : device.switch_ports)
          const keepDevice = toPort ? switches.some((device) => device.id === draft.device_id) : draft.device_id > 0
          setDraft({
            ...draft,
            condition: next,
            threshold: next === 'device_offline' || next === 'port_ghost' || toWireGuard ? 0 : next === 'wan_latency' ? 100 : toSpeed ? 80 : shareCondition(next) ? 90
              : next === 'temperature_high' ? 80 : next === 'roam_rate' ? 30 : next === 'port_flapping' ? 4 : next === 'port_degraded' ? 100 : 5,
            // A below-plan rule has no device and no hold; a device rule needs both, and a port rule a switch.
            device_id: toSpeed ? 0 : keepDevice ? draft.device_id : ((toPort ? switches : devices)[0]?.id ?? 0),
            hold_seconds: toSpeed ? 0 : toPort ? Math.max(PORT_HOLD_MIN_SECONDS, draft.hold_seconds)
              : toWireGuard ? Math.max(WIREGUARD_HOLD_MIN_SECONDS, draft.hold_seconds) : draft.hold_seconds || 300,
            // The new condition's default urgency, unless the owner has picked one.
            urgency: urgencyChosen ? draft.urgency : DEFAULT_URGENCY[next],
          })
        }}>{Object.entries(CONDITIONS).filter(([value]) => value !== 'client_offline')
          .map(([value, info]) => <option key={value} value={value}>{info.label}</option>)}</select></label>}
      <p className="alerts-text">Category: {categoryLabel(CATEGORY_OF[draft.condition] ?? draft.condition)}, set by the condition.</p>
      {speed
        ? <>
          <p className="alerts-text"><strong>Nothing runs speed tests on a schedule.</strong> Each test is started and confirmed by hand on the Dashboard, and this rule only reflects those tests.</p>
          <p className="alerts-text">{SPEED_VANTAGE}, not from a router.</p>
        </>
        : !client && <>
          <label>{roaming ? 'Access point' : port ? 'Switch' : 'Device'}<select value={draft.device_id || ''} required aria-describedby={ghost ? `${formID}-dsa` : undefined}
            onChange={(event) => setDraft({ ...draft, device_id: Number(event.target.value) })}>
            <option value="" disabled>{port && choices.length === 0 ? (ghost ? 'No DSA switch has a Ports view' : 'No device has a Ports view') : 'Select a device'}</option>
            {choices.map((device) => <option key={device.id} value={device.id}>{device.name || device.host}</option>)}
          </select></label>
          {ghost && <p className="alerts-text" id={`${formID}-dsa`}>Only switches confirmed as DSA are listed: a swconfig switch port has no interface of its own, so its forwarding table cannot place an address on a port.</p>}
        </>}
      {speed
        ? <Field label="Below (whole % of plan)" type="number" required min="1" max="100" step="1" aria-describedby={evidenceID}
          value={draft.threshold} onChange={(event) => setDraft({ ...draft, threshold: Number(event.target.value) })} />
        : roaming
          ? <Field label="Above (roams in an hour)" type="number" required min="1" max="100000" step="1" aria-describedby={evidenceID}
            value={draft.threshold} onChange={(event) => setDraft({ ...draft, threshold: Number(event.target.value) })} />
        : draft.condition === 'port_flapping'
          ? <Field label="Above (link changes seen between polls in an hour)" type="number" required min="2" max="11" step="1" aria-describedby={evidenceID}
            value={draft.threshold} onChange={(event) => setDraft({ ...draft, threshold: Number(event.target.value) })} />
        : draft.condition === 'port_degraded'
          ? <Field label="Or above (total receive and transmit errors per hour)" type="number" required min="1" max="1000000000" step="1" aria-describedby={evidenceID}
            value={draft.threshold} onChange={(event) => setDraft({ ...draft, threshold: Number(event.target.value) })} />
        : draft.condition === 'temperature_high'
          ? <Field label="Above (whole °C from 1 to 149, average over five minutes; check the board maker’s limit)" type="number" required min="1" max="149" step="1" aria-describedby={evidenceID}
            value={draft.threshold} onChange={(event) => setDraft({ ...draft, threshold: Number(event.target.value) })} />
          : wireguard
          ? <p className="alerts-text">No threshold here: each peer’s stale threshold is set on the device’s WireGuard tab (Devices → WireGuard). Peers without one are never counted.</p>
          : !isOffline(draft.condition) && draft.condition !== 'port_ghost' && <Field label={shareCondition(draft.condition) ? 'Above (% average over five minutes)' : `Above (${condition.unit})`}
            type="number" required min="0" max={draft.condition === 'wan_loss' || shareCondition(draft.condition) ? 100 : 60000} step="any"
            aria-describedby={evidenceID}
            value={draft.threshold} onChange={(event) => setDraft({ ...draft, threshold: Number(event.target.value) })} />}
      {evidenceHelp}
      {!speed && <Field label="Sustained for (minutes)" type="number" required min={port || wireguard ? 5 : 1} max="1440" step="1" aria-describedby={evidenceID} value={draft.hold_seconds / 60}
        onChange={(event) => setDraft({ ...draft, hold_seconds: Number(event.target.value) * 60 })} />}
      <Field label="Notification cooldown (minutes)" type="number" required min="1" max="10080" step="1" value={draft.cooldown_seconds / 60}
        onChange={(event) => setDraft({ ...draft, cooldown_seconds: Number(event.target.value) * 60 })} />
      {/* "Condition default" is an option of its own, so naming the urgency the default happens to be is a change the
        * browser reports, and that pick then survives a change of condition. */}
      <label>Urgency<select value={urgencyChosen || locked ? draft.urgency : CONDITION_DEFAULT} aria-describedby="alerts-urgency-help"
        onChange={(event) => {
          const picked = event.target.value
          setUrgencyChosen(picked !== CONDITION_DEFAULT)
          setDraft({ ...draft, urgency: picked === CONDITION_DEFAULT ? DEFAULT_URGENCY[draft.condition] : picked as AlertUrgency })
        }}>
        <option value={CONDITION_DEFAULT}>Use condition default ({urgencyOf(DEFAULT_URGENCY[draft.condition] ?? 'critical').word})</option>
        {URGENCIES.map((urgency) => <option key={urgency.value} value={urgency.value}>{urgency.word}</option>)}
        {/* A value from a newer controller stays selected, as it is, until the owner picks another. */}
        {!URGENCIES.some((urgency) => urgency.value === draft.urgency) && <option value={draft.urgency}>{draft.urgency}</option>}
      </select></label>
      <p className="alerts-text" id="alerts-urgency-help">Urgency sets the colour and order of this rule’s incidents and travels with every notification. It never changes the sustained time, the cooldown, or when an incident opens or recovers.</p>
    </fieldset>
  </form>

  // Each button of the delete pair replaces itself, so focus moves to its counterpart instead of dropping to <body>.
  const pairFocus = useRef(false)
  const deleteButton = useRef<HTMLButtonElement>(null)
  const confirmButton = useRef<HTMLButtonElement>(null)
  const showConfirm = (show: boolean) => { pairFocus.current = true; setConfirmDelete(show) }
  useEffect(() => {
    if (!pairFocus.current || busy) return
    pairFocus.current = false
    ;(confirmDelete ? confirmButton : deleteButton).current?.focus()
  }, [confirmDelete, busy])

  // Enabling sits beside Save, in view, so whether the saved rule will run is decided where it is saved.
  const footer = owner && (rule || isNew) ? <>
    {!locked && enabledBox}
    <button type="submit" form={formID} className="ui-button" data-kind="primary" disabled={busy || (!speed && !client && !draft.device_id)}>{busy ? 'Saving…' : 'Save rule'}</button>
    {/* Cancel returns the urgency picker with the draft: an existing rule's urgency is its own, never the default. */}
    <Button disabled={busy} onClick={() => { if (isNew) onClose(); else { setDraft(initial()); setUrgencyChosen(true); setError('') } }}>Cancel</Button>
    {rule && (confirmDelete
      ? <span className="alerts-confirm" role="group" aria-labelledby="alerts-delete-question"><span id="alerts-delete-question">Delete this rule?</span>
        <button ref={confirmButton} type="button" className="ui-button" data-kind="default" disabled={busy} onClick={async () => {
          const failure = await onDelete(rule.id)
          if (failure) { setError(failure); showConfirm(false) }
        }}>Confirm delete</button>
        <button type="button" className="ui-button" data-kind="default" disabled={busy} onClick={() => showConfirm(false)}>Cancel</button></span>
      : <span className="alerts-confirm"><button ref={deleteButton} type="button" className="ui-button" data-kind="default" disabled={busy} onClick={() => showConfirm(true)}>Delete</button></span>)}
    {notice && !error && <span className="alerts-panel-notice" role="status">{notice}</span>}
    {error && <p className="alerts-panel-error" role="alert">{error}</p>}
  </> : undefined

  const whatToCheck = <PanelSection title="What to check">
    <p className="alerts-text">{(rule ? CONDITIONS[rule.condition] : condition)?.remedy}</p>
    <p className="alerts-text">Missing evidence never confirms that an incident has recovered.</p>
  </PanelSection>
  return <PropertyPanel
    name={name}
    meta={rule && <><RuleState rule={rule} />{rule.condition !== 'speed_below_plan' && <span>{target(rule)}</span>}</>}
    stepper={isNew ? undefined : { noun: 'rule', onPrevious, onNext }}
    onClose={onClose}
    focusRow={focusRow}
    focusRequest={focusRequest}
    footer={footer}
  >
    {!isNew && freshness}
    {!isNew && !rule && <p className="panel-vitals-note" role="status">The controller no longer holds this rule.</p>}
    {rule && <PanelSection title="Now">
      <PropList>
        <PropRow label="State"><RuleState rule={rule} /></PropRow>
        <PropRow label="Why">{rule.reason || (rule.enabled ? 'Waiting for evaluation.' : 'Enable this rule to begin evaluation.')}</PropRow>
        {!isOffline(rule.condition) && (rule.state === 'unknown' && rule.value == null
          // An unknown rule holds no current value, whether or not one was measured before (an open incident keeps
          // the value it opened on, linked from the lock notice): say what is missing now, not that nothing was measured.
          ? <PropRow label="Current value">Awaiting fresh evidence</PropRow>
          : <PropRow label="Last value">{observedInline(rule.condition, rule.value, 'No measurement is recorded for this rule')}{rule.value != null && fromHost(rule.condition)}</PropRow>)}
        {/* "Not yet" is for a rule that has never had evidence; an awaiting rule may have had some before. */}
        <PropRow label="Last evidence">{rule.observed_at == null && rule.state === 'unknown' ? 'None current' : when(rule.observed_at)}</PropRow>
        {/* Since dates the state shown. An awaiting rule keeps the time its earlier state began, which would read as
          * the time it began waiting, so the row is left out; an open incident's own start is on the incident. */}
        {rule.since != null && rule.state !== 'unknown' && <PropRow label="Since">{dateTime(rule.since)}</PropRow>}
      </PropList>
    </PanelSection>}
    {/* On create the fields come first: there is nothing to check yet, only what the condition will ask of you. Locked,
      * the owner's one possible change, with the notice that explains it, comes first too. */}
    {rule && !(owner && locked) && whatToCheck}
    {(rule || isNew) && <PanelSection title={isNew ? 'New rule' : 'Rule'}>
      {owner ? form : rule && <PropList>
        {rule.condition === 'client_offline'
          ? <>{rule.client_name && <PropRow label="Client">{rule.client_name}</PropRow>}<PropRow label="MAC" copy>{rule.mac}</PropRow></>
          : rule.condition !== 'speed_below_plan' && <PropRow label="Device">{target(rule)}</PropRow>}
        <PropRow label="Condition">{conditionLabel(rule.condition)}</PropRow>
        <PropRow label="Category">{categoryLabel(rule.category)}</PropRow>
        <PropRow label="Urgency"><Urgency urgency={rule.urgency} /></PropRow>
        {threshold(rule) && <PropRow label="Threshold">{threshold(rule)}{fromHost(rule.condition)}</PropRow>}
        <PropRow label={sustainedLabel(rule.condition)}>{sustained(rule)}</PropRow>
        <PropRow label="Cooldown">{duration(rule.cooldown_seconds)}</PropRow>
        <PropRow label="Enabled">{rule.enabled ? 'Yes' : 'No'}</PropRow>
      </PropList>}
    </PanelSection>}
    {rule && owner && locked && whatToCheck}
    {isNew && whatToCheck}
  </PropertyPanel>
}

/**
 * One incident in the property panel: every fact the list holds for it,
 * delivery and its error included, what to check, and its rule.
 */
function IncidentPanel({
  id, incident, rule, channels, target, onOpenRule, onPrevious, onNext, onClose, focusRow, focusRequest, freshness,
}: {
  id: string
  /** Null when the newest 100 retained incidents no longer include it. */
  incident: AlertIncident | null
  /** The incident's rule, if the controller still holds it. */
  rule: AlertRule | null
  /** The channels the controller holds now, to name an incident's per-channel outcomes. */
  channels: AlertChannel[]
  /** Where the incident was observed: its device, or the controller host for a below-plan rule. */
  target: (incident: AlertIncident) => string
  onOpenRule: (id: number) => void
  onPrevious?: () => void
  onNext?: () => void
  onClose: () => void
  focusRow: () => boolean
  focusRequest: number
  /** A failed refresh or an old evaluation: the panel covers the page that says it below 1280 px. */
  freshness: ReactNode
}) {
  const name = incident?.rule_name ?? `Incident ${id}`
  const reportOpen = useContext(OpenPanelContext)
  const close = useRef(onClose)
  close.current = onClose
  useEffect(() => { reportOpen({ name, close: () => close.current() }) }, [name, reportOpen])
  useEffect(() => () => reportOpen(null), [reportOpen])
  const device = incident ? target(incident) : ''

  return <PropertyPanel
    name={name}
    meta={incident && <><IncidentState incident={incident} awaiting={isAwaiting(incident, rule)} /><span>{device}</span></>}
    stepper={{ noun: 'incident', onPrevious, onNext }}
    onClose={onClose}
    focusRow={focusRow}
    focusRequest={focusRequest}
  >
    {freshness}
    {!incident && <p className="panel-vitals-note" role="status">This incident is no longer among the newest 100 retained incidents.</p>}
    {incident && <PanelSection title="Incident">
      <PropList>
        <PropRow label="State"><IncidentState incident={incident} awaiting={isAwaiting(incident, rule)} /></PropRow>
        <PropRow label="Urgency">{incident.state === 'firing' ? <Urgency urgency={incident.urgency} /> : urgencyOf(incident.urgency).word}</PropRow>
        <PropRow label="Category">{categoryLabel(incident.category)}</PropRow>
        {incident.condition !== 'speed_below_plan' && <PropRow label={incident.condition === 'client_offline' ? 'Client' : 'Device'}>{device}</PropRow>}
        <PropRow label="Condition">{conditionLabel(incident.condition)}</PropRow>
        {/* An open incident keeps the value it opened with (a below-plan one, its newest test's); a recovered one, the
          * value it recovered on. Neither is a measurement taken now. */}
        {!isOffline(incident.condition) && <PropRow label={incident.state === 'resolved' ? 'Value at recovery' : incident.condition !== 'speed_below_plan' ? 'Value when opened' : 'Value'}>
          {observedInline(incident.condition, incident.value, 'No measurement was recorded for this incident')}{incident.value != null && fromHost(incident.condition)}
        </PropRow>}
        {/* Which ports, and what each showed, when it opened: the value alone is only a count. */}
        {incident.detail && <PropRow label={incident.condition === 'wireguard_stale' ? 'Peers when opened' : 'Ports when opened'}>{incident.detail}</PropRow>}
        <PropRow label="Started">{dateTime(incident.started_at)}</PropRow>
        {incident.state === 'resolved' && <PropRow label="Recovered">{when(incident.resolved_at)}</PropRow>}
        <PropRow label="Webhook delivery"><DeliveryState incident={incident} /></PropRow>
        {incident.delivery_error && <PropRow label="Webhook error">{incident.delivery_error}</PropRow>}
        {incident.channels?.map((outcome) => {
          const channel = channels.find((item) => item.id === outcome.channel)
          return <PropRow key={outcome.channel} label={channel ? `${channel.name} (${KIND_WORD[channel.kind] ?? channel.kind})` : `Channel ${outcome.channel}`}>
            {outcome.state === 'failed' ? <Status value="failed" word="Failed" tone="warning" /> : CHANNEL_STATE[outcome.state] ?? outcome.state}
          </PropRow>
        })}
      </PropList>
    </PanelSection>}
    {incident && <PanelSection title="What to check">
      {incident.state === 'firing' && awaitingEvidence(rule)}
      <p className="alerts-text">{CONDITIONS[incident.condition]?.remedy}</p>
      {isPortCondition(incident.condition) && incident.device_id > 0 && (
        <p className="alerts-text"><a href={`/devices/${incident.device_id}/ports`}>Open the Ports view of {device}</a></p>
      )}
      {incident.condition === 'wireguard_stale' && incident.device_id > 0 && (
        <p className="alerts-text"><a href={`/devices?open=${incident.device_id}&tab=wireguard`}>Open the WireGuard tab of {device}</a></p>
      )}
      <p className="alerts-text">Missing evidence never confirms that an incident has recovered.</p>
    </PanelSection>}
    {incident && <PanelSection title="Rule">
      {rule ? <>
        <PropList>
          <PropRow label="Rule">{rule.name}</PropRow>
          <PropRow label="State now"><RuleState rule={rule} quiet /></PropRow>
          {threshold(rule) && <PropRow label="Threshold">{threshold(rule)}{fromHost(rule.condition)}</PropRow>}
          <PropRow label={sustainedLabel(rule.condition)}>{sustained(rule)}</PropRow>
        </PropList>
        <div className="alerts-actions"><Button onClick={() => onOpenRule(rule.id)}>Open rule</Button></div>
      </> : <p className="alerts-text">The controller no longer holds this incident’s rule.</p>}
    </PanelSection>}
  </PropertyPanel>
}
