import { useCallback, useContext, useEffect, useRef, useState } from 'react'
import type { FormEvent, ReactNode } from 'react'
import { api } from '../lib/api'
import type { Device, SessionInfo } from '../lib/api'
import { nextAlertsRequest, openIncidentCount } from '../lib/alerts'
import type { AlertCondition, AlertIncident, AlertResponse, AlertRule, AlertRuleInput } from '../lib/alerts'
import { Button, Field, Status, Unknown } from '../components/ui'
import type { StatusTone } from '../components/ui'
import { DataGrid } from '../components/DataGrid'
import type { Column } from '../components/DataGrid'
import { PageTabs } from '../components/PageTabs'
import { PanelSection, PropertyPanel, PropList, PropRow, usePanelMode } from '../components/PropertyPanel'
import { useUrlFilters } from '../components/gridHooks'
import { dateTime, decimal, duration, latency, measure, NBSP, percent } from '../lib/format'
import { focusSubjectRow, OpenPanelContext } from '../lib/pageHeading'
import { SPEED_VANTAGE } from '../lib/speedtest'
import { StateLine } from './InsightsState'
import './Alerts.css'

const CONDITIONS: Record<AlertCondition, { label: string; unit: string; remedy: string }> = {
  device_offline: { label: 'Device offline', unit: '', remedy: 'Check power, the Ethernet uplink, management reachability, and controller credentials. A collection gap alone does not confirm recovery.' },
  wan_latency: { label: 'High WAN latency', unit: 'ms', remedy: 'Check WAN utilization and wired latency. Compare Statistics with local gateway reachability before changing your ISP or QoS settings.' },
  wan_loss: { label: 'WAN packet loss', unit: '%', remedy: 'Check the WAN cable, modem and provider status. The probe target may also limit ICMP; packet loss is not a diagnosis on its own.' },
  speed_below_plan: { label: 'Speed below plan', unit: '%', remedy: 'Check that the controller uses the same internet connection as your network, then compare with the provider’s line status. A test run while the network is quiet is the fairest comparison. One result is not a diagnosis.' },
}

/** Only firing and pending are coloured (design direction, Alerts); every other state is a neutral word. */
const RULE_STATE: Record<AlertRule['state'], { word: string; tone: StatusTone }> = {
  firing: { word: 'Firing', tone: 'critical' },
  pending: { word: 'Pending', tone: 'warning' },
  clear: { word: 'Clear', tone: 'neutral' },
  unknown: { word: 'Awaiting evidence', tone: 'unknown' },
  disabled: { word: 'Disabled', tone: 'neutral' },
}

const DELIVERY: Record<AlertIncident['delivery_state'], string> = {
  not_configured: 'Not configured', pending: 'Pending', sent: 'Sent', failed: 'Failed', cooldown: 'In cooldown', cancelled: 'Cancelled',
}

/** The tab, the open rule and the open incident, with their value on a bare URL (`/alerts`). `rule` is an id, or `new`. */
const ALERT_QUERY = { tab: '', rule: '', incident: '' }
type AlertTab = 'incidents' | 'rules' | 'delivery'
const TABS: { id: AlertTab; label: string }[] = [
  { id: 'incidents', label: 'Incidents' }, { id: 'rules', label: 'Rules' }, { id: 'delivery', label: 'Delivery' },
]
const REFRESH_SECONDS = 30
const OWNER_ONLY = 'You can review rules and incidents. Only the controller owner can change rules or notification delivery.'

const newRule = (): AlertRuleInput => ({ name: '', condition: 'device_offline', device_id: 0, threshold: 0, hold_seconds: 300, cooldown_seconds: 3600, enabled: false })
const inputOf = (rule: AlertRule): AlertRuleInput => ({ name: rule.name, condition: rule.condition, device_id: rule.device_id, threshold: rule.threshold,
  hold_seconds: rule.hold_seconds, cooldown_seconds: rule.cooldown_seconds, enabled: rule.enabled })
const when = (value: number | null) => value == null ? 'Not yet' : dateTime(value)
const errorText = (cause: unknown) => cause instanceof Error ? cause.message : String(cause)
const conditionLabel = (condition: AlertCondition) => CONDITIONS[condition]?.label ?? condition
/** A configured threshold by 4.9: "> 80 ms", "> 3%", "< 80% of plan". Device offline has none. */
const threshold = (rule: Pick<AlertRule, 'condition' | 'threshold'>) =>
  rule.condition === 'device_offline' ? ''
    : rule.condition === 'speed_below_plan' ? `<${NBSP}${measure(rule.threshold, '%')} of plan`
    : `>${NBSP}${measure(rule.threshold, CONDITIONS[rule.condition]?.unit ?? '')}`
/** How long a condition must hold; a below-plan rule decides on each acknowledged test. */
const sustained = (rule: Pick<AlertRule, 'condition' | 'hold_seconds'>) =>
  rule.condition === 'speed_below_plan' ? 'Per completed test' : duration(rule.hold_seconds)
const sustainedLabel = (condition: AlertCondition) => condition === 'speed_below_plan' ? 'Evaluated' : 'Sustained for'
/** The source beside a below-plan value or threshold, so the panel names it where it matters and nowhere else. */
const fromHost = (condition: AlertCondition) => condition === 'speed_below_plan' ? `, ${SPEED_VANTAGE.charAt(0).toLowerCase()}${SPEED_VANTAGE.slice(1)}` : ''
/** A measured value by 4.9: latency with one decimal below 100 ms, loss with one decimal. A missing WAN
 *  measurement is Unknown with its reason; device offline measures nothing, so it has no value at all. */
const observed = (condition: AlertCondition, value: number | null, missing: string): ReactNode =>
  condition === 'device_offline' ? ''
    : value == null ? <Unknown why={missing} />
    : condition === 'wan_latency' ? latency(value) : condition === 'wan_loss' ? percent(value, 1)
    : condition === 'speed_below_plan' ? `${percent(value, 1)} of plan` : ''
/** The same value in a panel row, where a missing one is said inline rather than behind a small popover target (4.12). */
const observedInline = (condition: AlertCondition, value: number | null, missing: string): ReactNode =>
  condition !== 'device_offline' && value == null ? missing : observed(condition, value, missing)
/** An open below-plan incident whose rule has no evidence: the rule's reason says why, and names the next step (a plan, or a new test). */
const awaitingEvidence = (rule: AlertRule | null) =>
  rule?.condition === 'speed_below_plan' && rule.state === 'unknown' && rule.reason
    ? <p className="alerts-text"><strong>Awaiting evidence.</strong> {rule.reason}.</p> : null

function IncidentState({ incident }: { incident: Pick<AlertIncident, 'state'> }) {
  return incident.state === 'firing'
    ? <Status value="firing" word="Firing" tone="critical" />
    : <Status value="resolved" word="Recovered" tone="neutral" />
}

function DeliveryState({ incident }: { incident: Pick<AlertIncident, 'delivery_state'> }) {
  return incident.delivery_state === 'failed'
    ? <Status value="failed" word="Failed" tone="warning" />
    : <>{DELIVERY[incident.delivery_state] ?? incident.delivery_state}</>
}

function RuleState({ rule }: { rule: Pick<AlertRule, 'state'> }) {
  const state = RULE_STATE[rule.state] ?? { word: rule.state, tone: 'unknown' as const }
  return <Status value={rule.state} word={state.word} tone={state.tone} />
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
  const [{ tab: tabParam, rule: ruleParam, incident: incidentParam }, setQuery] = useUrlFilters(ALERT_QUERY)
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

  const rules = data?.rules ?? []
  const incidents = data?.incidents ?? []
  const evaluationStale = data?.evaluated_at != null && (now - data.evaluated_at > 180 || data.evaluated_at - now > 60)
  const deviceName = (id: number) => devices.find((device) => device.id === id)?.name || `Device ${id}`
  /** A below-plan rule has no device: its target is where the test runs. */
  const target = (item: { condition: AlertCondition; device_id: number }) =>
    item.condition === 'speed_below_plan' ? SPEED_VANTAGE : deviceName(item.device_id)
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
   */
  const saveRule = async (draft: AlertRuleInput, id: number | undefined): Promise<AlertRule | string> => {
    const subject = id == null ? 'new' : String(id)
    setPanelNotice(null)
    let stored: AlertRule | null = null
    const failure = await mutate(async () => {
      const result = await api.saveAlertRule(draft, id)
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
    { key: 'name', header: 'Rule', render: (rule) => <span data-rule={rule.id}>{rule.name}</span>, sortBy: (rule) => rule.name.toLocaleLowerCase() },
    { key: 'device', header: 'Device or source', kind: 'name', width: 168, render: ruleSource, sortBy: ruleSource },
    { key: 'condition', header: 'Condition', width: 152, render: (rule) => conditionLabel(rule.condition), sortBy: (rule) => conditionLabel(rule.condition) },
    { key: 'threshold', header: 'Threshold', kind: 'number', width: 136, render: threshold },
    { key: 'hold', header: 'Sustained', kind: 'number', width: 104, render: sustained, sortBy: (rule) => rule.hold_seconds },
    { key: 'state', header: 'State', kind: 'state', width: 152, render: (rule) => <RuleState rule={rule} />, sortBy: (rule) => RULE_STATE[rule.state]?.word ?? rule.state },
    { key: 'enabled', header: 'Enabled', width: 88, render: (rule) => rule.enabled ? 'Yes' : 'No', sortBy: (rule) => rule.enabled ? 0 : 1 },
  ]

  const incidentColumns = (resolved: boolean): Column<AlertIncident>[] => [
    { key: 'rule', header: 'Rule', render: (incident) => <span data-incident={incident.id}>{incident.rule_name}</span>, sortBy: (incident) => incident.rule_name.toLocaleLowerCase() },
    { key: 'device', header: 'Device', kind: 'name', width: 168, render: incidentSource, sortBy: incidentSource },
    // The rule's name usually says the condition; it goes first when the table is narrower than 1024 px.
    { key: 'condition', header: 'Condition', width: 152, priority: 3, render: (incident) => conditionLabel(incident.condition) },
    { key: 'value', header: 'Value', kind: 'number', width: speedIncidents ? 336 : 96, render: incidentValue },
    { key: 'started', header: 'Started', width: 128, render: (incident) => dateTime(incident.started_at), sortBy: (incident) => incident.started_at },
    ...(resolved ? [{ key: 'resolved', header: 'Recovered', width: 128, render: (incident: AlertIncident) => when(incident.resolved_at), sortBy: (incident: AlertIncident) => incident.resolved_at ?? 0 }] : []),
    {
      key: 'delivery', header: 'Delivery', width: 160,
      render: (incident) => <><DeliveryState incident={incident} />{incident.delivery_state === 'failed' && incident.delivery_error && <span className="alerts-reason"> {incident.delivery_error}</span>}</>,
    },
  ]
  // Below 720 px: the state word, then the device with its time, and a failed delivery (the one delivery state that
  // needs you; the row opens every fact, the error included).
  const incidentList = (resolved: boolean) => ({
    state: { header: 'State', render: (incident: AlertIncident) => <IncidentState incident={incident} /> },
    facts: [
      { header: resolved ? 'Device and recovery' : 'Device and start', render: (incident: AlertIncident) =>
        `${incidentTarget(incident)} · ${resolved ? `Recovered ${when(incident.resolved_at)}` : `Started ${dateTime(incident.started_at)}`}` },
      { header: 'Delivery', render: (incident: AlertIncident) => incident.delivery_state === 'failed' ? <DeliveryState incident={incident} /> : null },
    ],
  })

  const open = incidents.filter((incident) => incident.state === 'firing')
  const recovered = incidents.filter((incident) => incident.state === 'resolved')
  const openTotal = data ? openIncidentCount(data) : 0
  const hiddenOpen = openTotal - open.length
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

  const incidentsTab = <>
    <p className="insights-caveat alerts-caveat">
      <span>Newest 100 retained incidents. Unknown evidence is not a recovery signal.</span>
      {data && <span>Last evaluation: {when(data.evaluated_at)}.</span>}
    </p>
    <section className="alerts-section" aria-labelledby="alerts-open-heading">
      <h2 id="alerts-open-heading" className="alerts-heading">Open</h2>
      {data && open.length === 0 && hiddenOpen === 0 && <p className="alerts-empty">No open incidents. {watching}</p>}
      {data && open.length === 0 && hiddenOpen > 0 && <p className="insights-state">
        <span className="insights-dot" data-tone="critical" aria-hidden="true" />
        <span>{decimal(hiddenOpen)} {hiddenOpen === 1 ? 'incident is' : 'incidents are'} open. None is among the newest 100 retained incidents, so they cannot be listed here.</span>
      </p>}
      {(loading || open.length > 0) && <DataGrid
        tableLabel="Open incidents" noun="open incidents" rows={open} columns={incidentColumns(false)} rowKey={(incident) => String(incident.id)}
        count={open.length > 0 ? `${decimal(openTotal)} open` : undefined} status={gridStatus}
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
      tableLabel="Alert rules" noun="rules" rows={rules} columns={ruleColumns} rowKey={(rule) => String(rule.id)}
      count={rules.length > 0 ? `${decimal(rules.length)} ${rules.length === 1 ? 'rule' : 'rules'}` : undefined}
      action={owner && <Button kind="primary" onClick={() => { openPanel('new'); setFocusRequest((n) => n + 1) }} disabled={busy || !data}>Create rule</Button>}
      onRowClick={(rule) => { openPanel(String(rule.id)); setFocusRequest((n) => n + 1) }}
      status={gridStatus}
      list={{ state: 'state', facts: ['device', 'threshold'] }}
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
  const deliveryTab = delivery && <section className="alerts-section alerts-delivery" aria-label="Notification delivery">
    <PropList>
      <PropRow label="Destination">{delivery.configured ? delivery.host : 'Not configured'}</PropRow>
      <PropRow label="Delivery">{delivery.enabled && delivery.configured ? 'Webhook and in app' : 'In app only'}</PropRow>
      <PropRow label="Last attempt">{when(delivery.last_attempt_at)}</PropRow>
      <PropRow label="Last successful delivery">{when(delivery.last_success_at)}</PropRow>
    </PropList>
    {delivery.last_error && <StateLine tone="warning">Delivery needs attention: {delivery.last_error}</StateLine>}
    <p className="alerts-text">Rules work in app without an external service. An enabled webhook sends incident details, including device and rule names, to the destination you configure. No automatic test notification is sent when you save.</p>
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
      <label className="alerts-checkbox"><input type="checkbox" checked={deliveryEnabled} disabled={busy} onChange={(event) => setDeliveryEnabled(event.target.checked)} />Enable external notification delivery</label>
      <div className="alerts-actions"><button type="submit" className="ui-button" data-kind="primary" data-focus="save-delivery" disabled={busy}>Save delivery settings</button>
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

  // A failed refresh and an old evaluation are said on the page, and again in a modal panel (below 1280 px), which
  // covers the page and makes it inert. A docked panel leaves the page's line in view, and a second copy would be
  // announced twice.
  const loadFailure = loadError && <StateLine tone="critical" onRetry={() => void refresh()}>
    Alerts could not refresh: {loadError}{data && '. Last successful state remains visible.'}
  </StateLine>
  const evaluationNote = data && (data.evaluated_at == null || evaluationStale) && <p className="insights-state" role="status">
    <span className="insights-dot" data-tone="warning" aria-hidden="true" />
    <span>{data.evaluated_at == null
      ? 'Waiting for the first rule evaluation. Stored rule state is not a new check.'
      : 'Rule evaluation is not recent. These are retained states, not current health confirmation. Check the controller process and refresh.'}</span>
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
  id, rule, owner, busy, devices, target, notice, onSave, onDelete, onPrevious, onNext, onClose, focusRow, focusRequest, freshness,
}: {
  /** The rule's id as in the URL, or `new`. */
  id: string
  /** Null for a new rule, or for an id the controller no longer holds. */
  rule: AlertRule | null
  owner: boolean
  busy: boolean
  devices: Device[]
  /** Where the rule is observed: its device, or the controller host for a below-plan rule. */
  target: (rule: Pick<AlertRule, 'condition' | 'device_id'>) => string
  notice: string
  /** The acknowledged rule, or the failure. */
  onSave: (draft: AlertRuleInput, id: number | undefined) => Promise<AlertRule | string>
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
  const [draft, setDraft] = useState<AlertRuleInput>(initial)
  const [formFor, setFormFor] = useState(id)
  const [confirmDelete, setConfirmDelete] = useState(false)
  const [error, setError] = useState('')
  // Another subject (a row, previous, next, or the id a new rule was saved under): the form always starts from it,
  // so no draft is ever submitted against a rule it was not written for. A just-created rule is already in `rules`
  // as the controller acknowledged it, so its form starts from that record.
  if (formFor !== id) {
    setFormFor(id)
    setDraft(initial())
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
    const subject = id
    const outcome = await onSave(draft, rule?.id)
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

  const form = <form id={formID} className="alerts-panel-form" onSubmit={submit}>
    <fieldset disabled={busy} className="alerts-fields alerts-fields-panel">
      <Field label="Rule name" value={draft.name} required maxLength={80} onChange={(event) => setDraft({ ...draft, name: event.target.value })} />
      <label>Condition<select value={draft.condition} onChange={(event) => {
        const next = event.target.value as AlertCondition
        const toSpeed = next === 'speed_below_plan'
        setDraft({
          ...draft,
          condition: next,
          threshold: next === 'device_offline' ? 0 : next === 'wan_latency' ? 100 : toSpeed ? 80 : 5,
          // A below-plan rule has no device and no hold; a device rule needs both.
          device_id: toSpeed ? 0 : draft.device_id || (devices[0]?.id ?? 0),
          hold_seconds: toSpeed ? 0 : draft.hold_seconds || 300,
        })
      }}>{Object.entries(CONDITIONS).map(([value, info]) => <option key={value} value={value}>{info.label}</option>)}</select></label>
      {speed
        ? <p className="alerts-text">{SPEED_VANTAGE}, not from a router.</p>
        : <label>Device<select value={draft.device_id || ''} required onChange={(event) => setDraft({ ...draft, device_id: Number(event.target.value) })}>
          <option value="" disabled>Select a device</option>{devices.map((device) => <option key={device.id} value={device.id}>{device.name || device.host}</option>)}
        </select></label>}
      {speed
        ? <Field label="Below (% of plan)" type="number" required min="1" max="100" step="any"
          value={draft.threshold} onChange={(event) => setDraft({ ...draft, threshold: Number(event.target.value) })} />
        : draft.condition !== 'device_offline' && <Field label={`Above (${condition.unit})`} type="number" required min="0.01" max={draft.condition === 'wan_loss' ? 100 : 60000} step="any"
          value={draft.threshold} onChange={(event) => setDraft({ ...draft, threshold: Number(event.target.value) })} />}
      {!speed && <Field label="Sustained for (minutes)" type="number" required min="1" max="1440" step="1" value={draft.hold_seconds / 60}
        onChange={(event) => setDraft({ ...draft, hold_seconds: Number(event.target.value) * 60 })} />}
      <Field label="Notification cooldown (minutes)" type="number" required min="1" max="10080" step="1" value={draft.cooldown_seconds / 60}
        onChange={(event) => setDraft({ ...draft, cooldown_seconds: Number(event.target.value) * 60 })} />
    </fieldset>
    <p className="alerts-text">{speed
      ? 'Each completed speed test is compared once with the contracted plan it ran under. Either direction the plan sets can trigger the rule, and the lower share decides; a plan with only one rate set is evaluated on that rate alone. A failed test, a test older than 24 hours, or a test from before the plan changed leaves the rule awaiting evidence. Tests run only when someone selects Run speed test.'
      : 'WAN rules need fresh stored gateway probes; missing measurements remain unknown.'}</p>
    <label className="alerts-checkbox"><input type="checkbox" checked={draft.enabled} disabled={busy} onChange={(event) => setDraft({ ...draft, enabled: event.target.checked })} />Enable this rule</label>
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

  const footer = owner && (rule || isNew) ? <>
    <button type="submit" form={formID} className="ui-button" data-kind="primary" disabled={busy || (!speed && !draft.device_id)}>{busy ? 'Saving…' : 'Save rule'}</button>
    <Button disabled={busy} onClick={() => { if (isNew) onClose(); else { setDraft(initial()); setError('') } }}>Cancel</Button>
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
        {rule.condition !== 'device_offline' && <PropRow label="Last value">{observedInline(rule.condition, rule.value, 'No measurement is recorded for this rule')}{rule.value != null && fromHost(rule.condition)}</PropRow>}
        <PropRow label="Last evidence">{when(rule.observed_at)}</PropRow>
        {rule.since != null && <PropRow label="Since">{dateTime(rule.since)}</PropRow>}
      </PropList>
    </PanelSection>}
    {(rule || isNew) && <PanelSection title="What to check">
      <p className="alerts-text">{(rule ? CONDITIONS[rule.condition] : condition)?.remedy}</p>
      <p className="alerts-text">Missing evidence never confirms that an incident has recovered.</p>
    </PanelSection>}
    {(rule || isNew) && <PanelSection title={isNew ? 'New rule' : 'Rule'}>
      {owner ? form : rule && <PropList>
        {rule.condition !== 'speed_below_plan' && <PropRow label="Device">{target(rule)}</PropRow>}
        <PropRow label="Condition">{conditionLabel(rule.condition)}</PropRow>
        {threshold(rule) && <PropRow label="Threshold">{threshold(rule)}{fromHost(rule.condition)}</PropRow>}
        <PropRow label={sustainedLabel(rule.condition)}>{sustained(rule)}</PropRow>
        <PropRow label="Cooldown">{duration(rule.cooldown_seconds)}</PropRow>
        <PropRow label="Enabled">{rule.enabled ? 'Yes' : 'No'}</PropRow>
      </PropList>}
    </PanelSection>}
  </PropertyPanel>
}

/**
 * One incident in the property panel: every fact the list holds for it,
 * delivery and its error included, what to check, and its rule.
 */
function IncidentPanel({
  id, incident, rule, target, onOpenRule, onPrevious, onNext, onClose, focusRow, focusRequest, freshness,
}: {
  id: string
  /** Null when the newest 100 retained incidents no longer include it. */
  incident: AlertIncident | null
  /** The incident's rule, if the controller still holds it. */
  rule: AlertRule | null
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
    meta={incident && <><IncidentState incident={incident} /><span>{device}</span></>}
    stepper={{ noun: 'incident', onPrevious, onNext }}
    onClose={onClose}
    focusRow={focusRow}
    focusRequest={focusRequest}
  >
    {freshness}
    {!incident && <p className="panel-vitals-note" role="status">This incident is no longer among the newest 100 retained incidents.</p>}
    {incident && <PanelSection title="Incident">
      <PropList>
        <PropRow label="State"><IncidentState incident={incident} /></PropRow>
        {incident.condition !== 'speed_below_plan' && <PropRow label="Device">{device}</PropRow>}
        <PropRow label="Condition">{conditionLabel(incident.condition)}</PropRow>
        {incident.condition !== 'device_offline' && <PropRow label="Value">{observedInline(incident.condition, incident.value, 'No measurement was recorded for this incident')}{incident.value != null && fromHost(incident.condition)}</PropRow>}
        <PropRow label="Started">{dateTime(incident.started_at)}</PropRow>
        {incident.state === 'resolved' && <PropRow label="Recovered">{when(incident.resolved_at)}</PropRow>}
        <PropRow label="Delivery"><DeliveryState incident={incident} /></PropRow>
        {incident.delivery_error && <PropRow label="Delivery error">{incident.delivery_error}</PropRow>}
      </PropList>
    </PanelSection>}
    {incident && <PanelSection title="What to check">
      {incident.state === 'firing' && awaitingEvidence(rule)}
      <p className="alerts-text">{CONDITIONS[incident.condition]?.remedy}</p>
      <p className="alerts-text">Missing evidence never confirms that an incident has recovered.</p>
    </PanelSection>}
    {incident && <PanelSection title="Rule">
      {rule ? <>
        <PropList>
          <PropRow label="Rule">{rule.name}</PropRow>
          <PropRow label="State now"><RuleState rule={rule} /></PropRow>
          {threshold(rule) && <PropRow label="Threshold">{threshold(rule)}{fromHost(rule.condition)}</PropRow>}
          <PropRow label={sustainedLabel(rule.condition)}>{sustained(rule)}</PropRow>
        </PropList>
        <div className="alerts-actions"><Button onClick={() => onOpenRule(rule.id)}>Open rule</Button></div>
      </> : <p className="alerts-text">The controller no longer holds this incident’s rule.</p>}
    </PanelSection>}
  </PropertyPanel>
}
