import { useCallback, useEffect, useId, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import { api } from '../../lib/api'
import type { Dashboard as DashboardData, Device, DashboardMetric } from '../../lib/api'
import type { AlertResponse } from '../../lib/alerts'
import { ipv6RACondition } from '../../lib/eventCondition'
import {
  alertRows,
  deviceStateMismatch,
  deviceTone,
  eventText,
  invalidGatewayReasons,
  invalidGateways,
  lanExclusions,
  missingWAN,
  reachability,
  validWANValue,
} from '../../lib/dashboardFacts'
import { Banner, PageHeader, Status, Unknown } from '../../components/ui'
import { decimal, latency, percent, rate } from '../../lib/format'
import { Age, Quantity } from '../../components/Quantity'
import { CleanSparkline, hasObservedSamples } from './CleanSparkline'
import './clean.css'

export type CleanTarget = 'devices' | 'clients' | 'alerts' | 'logs'

const MAX_ROWS = 5
const REFRESH_MS = 30_000

interface AttentionItem {
  key: string
  /** The status word shown before the text. */
  status: string
  text: string
  target: CleanTarget
  meta?: ReactNode[]
  /** How many named things the row stands for: 1, except a summary row
   *  ("2 devices offline", "5 more open incidents …") which stands for its n. */
  weight: number
}

const targetName: Record<CleanTarget, string> = {
  devices: 'Devices',
  clients: 'Client Devices',
  alerts: 'Alerts',
  logs: 'Logs',
}

const groups: Array<{ target: 'alerts' | 'devices' | 'logs'; title: (n: number) => string }> = [
  { target: 'alerts', title: (n) => `Alerts (${n})` },
  { target: 'devices', title: (n) => `Devices (${n})` },
  { target: 'logs', title: (n) => `Recent warnings and errors (${n})` },
]

const plural = (n: number, singular: string, many = `${singular}s`) => `${decimal(n)} ${n === 1 ? singular : many}`

const deviceName = (device: Pick<Device, 'name' | 'host'>) => device.name || device.host || 'Unnamed device'

function metricValue(metric: DashboardMetric | undefined, format: (value: number) => ReactNode): ReactNode {
  // A metric flagged unavailable is unknown even if it still carries a number.
  if (!metric || metric.value == null || metric.status === 'unavailable') {
    return <Unknown why={metric?.meaning || 'no current measurement'} />
  }
  return format(metric.value)
}

function Tile({ label, tone, children }: { label: string; tone?: 'critical' | 'warning'; children: ReactNode }) {
  const id = useId()
  return (
    <article className="clean-tile" aria-labelledby={id} data-tone={tone}>
      <div className="clean-tile-label" id={id}>{label}</div>
      {children}
    </article>
  )
}

function TrafficRow({ tone, label, metric }: { tone: 'download' | 'upload'; label: string; metric: DashboardMetric | undefined }) {
  const available = validWANValue(metric?.kind ?? '', metric?.value) && metric?.status !== 'unavailable'
  const note: ReactNode[] = [
    metric?.status === 'fresh' && metric.as_of ? <Age key="age" ms={metric.as_of} prefix="Updated " /> : null,
    metric?.status === 'last_observed' && metric.as_of ? <Age key="age" ms={metric.as_of} prefix="Last observed " /> : null,
    !metric || metric.status === 'unavailable' ? 'Current value unavailable' : null,
  ].filter((part) => part !== null).flatMap((part, index) => (index === 0 ? [part] : [' · ', part]))
  return (
    <li className="clean-traffic-row" data-tone={tone}>
      <span className="clean-traffic-label">{label}</span>
      <span className="clean-traffic-value num">
        {available
          ? <Quantity text={rate(metric!.value!, metric!.unit)} />
          : <Unknown why={metric?.meaning || 'the controller has no matching WAN telemetry'} />}
      </span>
      {note.length > 0 && <span className="clean-traffic-note">{note}</span>}
      <CleanSparkline label={label} metric={metric} />
    </li>
  )
}

/**
 * The Clean dashboard: four tiles, a grouped list of named things that need
 * attention, and the Internet traffic of the past six hours. Never a health
 * score; an unavailable source makes the count a lower bound ("≥ N") rather
 * than a clean bill of health.
 */
export function CleanDashboard({ data, devices, devicesLoaded, onNavigate }: {
  data: DashboardData
  devices: Device[]
  devicesLoaded: boolean
  onNavigate: (target: CleanTarget) => void
}) {
  const [alerts, setAlerts] = useState<AlertResponse | null>(null)
  const [loadError, setLoadError] = useState('')
  const [now, setNow] = useState(() => Date.now() / 1000)
  const generation = useRef(0)
  const request = useRef<AbortController | null>(null)
  const attentionHeading = useId()
  const trafficHeading = useId()

  const refresh = useCallback(async () => {
    const revision = ++generation.current
    request.current?.abort()
    const controller = new AbortController()
    request.current = controller
    try {
      const result = await api.alerts(controller.signal)
      if (revision !== generation.current) return
      setAlerts(result)
      setLoadError('')
    } catch (cause) {
      if (revision === generation.current && !controller.signal.aborted) {
        setLoadError(cause instanceof Error ? cause.message : String(cause))
      }
    }
  }, [])

  useEffect(() => {
    void refresh()
    const timer = window.setInterval(() => { setNow(Date.now() / 1000); void refresh() }, REFRESH_MS)
    return () => {
      window.clearInterval(timer)
      generation.current++
      request.current?.abort()
    }
  }, [refresh])

  const d = data.devices
  const uplinks = data.gateway_uplinks
  const missing = missingWAN(uplinks)
  const invalid = invalidGateways(uplinks)
  const invalidReasons = invalidGatewayReasons(invalid)
  const feed = alertRows(data.recent_alert_events)
  const wirelessUnknownOn = data.wireless_clients_unknown_on ?? []
  const elsewhere = lanExclusions(data)
  const mismatch = deviceStateMismatch(d)

  // ---- needs attention: named items, deduplicated ----
  const items: AttentionItem[] = []
  for (const gateway of missing) {
    items.push({ key: `wan:${gateway.device_id}`, status: 'no route', text: `${gateway.name}: no active WAN route`, target: 'devices', weight: 1 })
  }

  // One entry per device with an invalid configuration. The inventory row and
  // the gateway row describe the same device_id, so they are merged: the name
  // and the reasons are unioned and the device is counted once.
  const configProblems = new Map<number, { name: string; reasons: string[] }>()
  const addConfigProblem = (id: number, name: string, reasons: Array<string | undefined>) => {
    const entry = configProblems.get(id) ?? { name, reasons: [] }
    for (const reason of reasons) if (reason && !entry.reasons.includes(reason)) entry.reasons.push(reason)
    configProblems.set(id, entry)
  }
  if (devicesLoaded) {
    for (const device of devices) {
      if (device.management_mode_error) addConfigProblem(device.id, deviceName(device), [device.management_mode_error])
    }
  }
  for (const gateway of invalid) {
    const inventoryName = devicesLoaded ? devices.find((device) => device.id === gateway.device_id) : undefined
    addConfigProblem(gateway.device_id, inventoryName ? deviceName(inventoryName) : gateway.name,
      [gateway.management_mode_error, gateway.function_error])
  }

  const firingRules = (alerts?.rules ?? []).filter((rule) => rule.state === 'firing')
  const firingRuleIDs = new Set(firingRules.map((rule) => rule.id))
  for (const rule of firingRules) {
    items.push({ key: `rule:${rule.id}`, status: 'firing', text: `Alert rule “${rule.name}” is firing`, target: 'alerts', weight: 1 })
  }
  // An open incident of a rule that is itself listed as firing is the same problem.
  const openIncidents = (alerts?.incidents ?? []).filter((entry) => entry.state === 'firing')
  let unfoldedIncidents = 0
  for (const incident of openIncidents) {
    if (firingRuleIDs.has(incident.rule_id)) continue
    unfoldedIncidents++
    items.push({
      key: `incident:${incident.id}`,
      status: 'open',
      text: `Open incident “${incident.rule_name}” on ${incident.device_name}`,
      target: 'alerts',
      meta: [<Age key="age" seconds={incident.started_at} />],
      weight: 1,
    })
  }
  // The server counts every open incident but lists only the newest ones. Every
  // visible open row (listed above or folded into its firing rule) is already
  // accounted for, so only the remainder is added, as one named item.
  const hiddenOpen = Math.max(0, (alerts?.counts?.open_incidents ?? 0) - openIncidents.length)
  if (hiddenOpen > 0) {
    items.push({
      key: 'incident:hidden',
      status: 'open',
      text: `${hiddenOpen} more open incident${hiddenOpen === 1 ? '' : 's'} not in the newest 100 shown`,
      target: 'alerts',
      weight: hiddenOpen,
    })
  }

  let offlineDevices = 0
  if (devicesLoaded) {
    for (const device of devices.filter((entry) => entry.status === 'offline')) {
      offlineDevices++
      items.push({ key: `offline:${device.id}`, status: 'offline', text: `${deviceName(device)} is offline`, target: 'devices', weight: 1 })
    }
  } else if (d.offline > 0) {
    offlineDevices = d.offline
    items.push({
      key: 'offline:count',
      status: 'offline',
      text: `${d.offline} device${d.offline === 1 ? '' : 's'} offline`,
      target: 'devices',
      weight: d.offline,
    })
  }
  for (const [id, problem] of configProblems) {
    items.push({
      key: `config:${id}`,
      status: 'invalid',
      text: `${problem.name}: invalid management configuration (${problem.reasons.join('; ')})`,
      target: 'devices',
      weight: 1,
    })
  }
  for (const event of feed.rows) {
    const named = devices.find((device) => device.id === event.DeviceID)
    const condition = ipv6RACondition(event)
    const meta: ReactNode[] = []
    if (named) meta.push(deviceName(named))
    if (condition) meta.push(`${decimal(condition.occurrences)} occurrence${condition.occurrences === 1 ? '' : 's'}`)
    meta.push(<Age key="age" seconds={event.TS} />)
    items.push({ key: `event:${event.ID}`, status: event.Severity, text: eventText(event), target: 'logs', meta, weight: 1 })
  }

  const alertsLoaded = alerts != null && !loadError
  const unavailable: string[] = []
  if (!alertsLoaded) unavailable.push('alert rules')
  if (!feed.available) unavailable.push('warning/error feed')
  else if (feed.invalid > 0) unavailable.push('warning/error feed (partial)')
  if (!devicesLoaded) unavailable.push('device inventory')
  const incomplete = unavailable.length > 0
  // The tile number is the sum of its breakdown phrases, so "≥ 6" never sits
  // above phrases that add up to something else.
  const weightOf = (rows: AttentionItem[]) => rows.reduce((total, item) => total + item.weight, 0)
  const count = weightOf(items)

  // Per-kind phrases for the tile; every phrase opens the screen that owns its kind.
  const warnings = feed.rows.filter((event) => event.Severity === 'warning').length
  const errors = feed.rows.filter((event) => event.Severity === 'error').length
  const openIncidentCount = unfoldedIncidents + hiddenOpen
  const phrases: Array<{ key: string; target: CleanTarget; text: string }> = []
  const addPhrase = (key: string, target: CleanTarget, n: number, text: string) => {
    if (n > 0) phrases.push({ key, target, text })
  }
  addPhrase('rules', 'alerts', firingRules.length, `${plural(firingRules.length, 'alert rule')} firing`)
  addPhrase('incidents', 'alerts', openIncidentCount, plural(openIncidentCount, 'open incident'))
  addPhrase('offline', 'devices', offlineDevices, `${plural(offlineDevices, 'device')} offline`)
  addPhrase('config', 'devices', configProblems.size, plural(configProblems.size, 'invalid configuration'))
  addPhrase('wan', 'devices', missing.length, `${plural(missing.length, 'gateway')} without WAN route`)
  addPhrase('warnings', 'logs', warnings, plural(warnings, 'recent warning'))
  addPhrase('errors', 'logs', errors, plural(errors, 'recent error'))

  const evaluationStale = alerts?.evaluated_at != null &&
    (now - alerts.evaluated_at > 180 || alerts.evaluated_at - now > 60)

  // ---- internet tile ----
  const wan = data.wan
  const reach = reachability(wan?.metrics?.reachable)
  const freshness = wan?.as_of && wan.freshness === 'fresh'
    ? <Age ms={wan.as_of} prefix="updated " />
    : wan?.as_of && wan.freshness === 'last_observed'
      ? <Age ms={wan.as_of} prefix="last observed " />
      : 'evidence time unavailable'

  const download = wan?.metrics?.download_bps
  const upload = wan?.metrics?.upload_bps

  return (
    <div className="clean-page clean-dashboard">
      <PageHeader purpose="Is the network working, and what needs you?" />

      {invalid.length > 0 && (
        <div role="alert">
          <Banner tone="critical">
            Invalid gateway configuration on{' '}
            <strong>{invalid.map((gateway) => gateway.name).join(', ')}</strong>:{' '}
            {invalidReasons.join('; ')}.
            {' '}The controller fails closed and does not treat these rows as the primary site gateway
            or include them in desired-state operations.
          </Banner>
        </div>
      )}
      {missing.length > 0 && (
        <div role="alert">
          <Banner tone="critical">
            No active WAN/default route was observed on{' '}
            <strong>{missing.map((gateway) => gateway.name).join(', ')}</strong>.
            {' '}The gateway is reachable, but clients may not have Internet access.
            Check its WAN cable, upstream modem, and OpenWrt interface status.
          </Banner>
        </div>
      )}
      {!data.wireless_clients_complete && (
        <Banner>
          The wireless client total is unavailable because{' '}
          <strong>
            {wirelessUnknownOn.length > 0 ? wirelessUnknownOn.join(', ') : 'one or more managed devices'}
          </strong>{' '}
          did not report a current station set. Client Devices still identifies{' '}
          {decimal(data.wireless_clients)} matching row{data.wireless_clients === 1 ? '' : 's'}, but presenting
          that partial evidence as the fleet total would show a false zero or dip.
        </Banner>
      )}
      {!feed.available && (
        <div role="alert">
          <Banner tone="warning">
            The warning/error feed is unavailable. Its absence does not prove
            that no alerts were retained; open Logs for the complete record.
          </Banner>
        </div>
      )}
      {loadError && (
        <div role="alert">
          <Banner tone="critical">
            Alert rules could not refresh: {loadError}
            {alerts && '. Last successful rules remain listed but may be out of date.'}
          </Banner>
        </div>
      )}

      <div className="clean-tiles">
        <Tile label="Internet" tone={missing.length > 0 ? 'critical' : undefined}>
          <div className="clean-tile-value">
            {reach === 'reachable' ? 'Reachable' : reach === 'no-reply' ? 'No reply' : 'Unknown'}
          </div>
          <div className="clean-tile-sub">
            Ping to {wan?.target ?? '1.1.1.1'} from the gateway
            {reach === 'unknown' && <> · {wan?.metrics?.reachable?.meaning || 'fixed-target ICMP evidence is unavailable'}</>}
          </div>
          <div className="clean-tile-sub">Default route: {wan?.gateway?.route_interface ?? 'unavailable'}</div>
          <div className="clean-tile-sub">
            Latency {metricValue(wan?.metrics?.latency_ms, (value) => <Quantity text={latency(value)} />)}
            {' · '}Loss {metricValue(wan?.metrics?.loss_pct, (value) => <Quantity text={percent(value, 1)} />)}
          </div>
          <div className="clean-tile-sub">{freshness}</div>
        </Tile>

        <Tile label="Devices" tone={!mismatch && deviceTone(d) === 'critical' ? 'critical' : undefined}>
          <div className="clean-tile-value">
            {mismatch
              ? <Unknown why="the reported state counts do not match the inventory total" />
              : `${decimal(d.online)}/${decimal(d.total)} online`}
          </div>
          {mismatch ? (
            <div className="clean-tile-sub">
              The reported state counts do not match the inventory total; distribution is unavailable.
            </div>
          ) : d.total === 0 ? (
            <div className="clean-tile-sub">No devices in the inventory yet.</div>
          ) : (
            <div className="clean-tile-sub clean-tile-counts">
              {(['offline', 'pending', 'unknown'] as const).map((state) => (
                <span className="clean-count" key={state}><Status value={state} /> <span className="num">{decimal(d[state])}</span>{' '}</span>
              ))}
            </div>
          )}
          <button type="button" className="clean-tile-link" onClick={() => onNavigate('devices')}>View devices</button>
        </Tile>

        <Tile label="Needs attention" tone={count > 0 ? 'warning' : undefined}>
          <div className="clean-tile-value">
            {incomplete ? `≥ ${decimal(count)}` : decimal(count)}
          </div>
          {incomplete && (
            <div className="clean-tile-sub">{`Incomplete: ${unavailable.join(', ')} unavailable`}</div>
          )}
          {count === 0 && !incomplete && <div className="clean-tile-sub">Nothing needs attention</div>}
          {count > 0 && (
            <ul className="clean-breakdown" aria-label="Needs attention by kind">
              {phrases.map((phrase) => (
                <li key={phrase.key}>
                  <button type="button" className="clean-breakdown-link" onClick={() => onNavigate(phrase.target)}>
                    {phrase.text}
                  </button>
                </li>
              ))}
            </ul>
          )}
        </Tile>

        <Tile label="Clients">
          <div className="clean-tile-value">
            {data.wireless_clients_complete
              ? `${decimal(data.wireless_clients)} wireless`
              : <Unknown why="one or more devices did not report their current station set" />}
          </div>
          {!data.wireless_clients_complete && (
            <div className="clean-tile-sub">
              {decimal(data.wireless_clients)} matching row{data.wireless_clients === 1 ? '' : 's'} identified; full total unavailable
            </div>
          )}
          <div className="clean-tile-sub">{decimal(data.active_devices)} on the LAN</div>
          {elsewhere.length > 0 && <div className="clean-tile-sub">{elsewhere.join(', ')} not counted</div>}
          <button type="button" className="clean-tile-link" onClick={() => onNavigate('clients')}>View clients</button>
        </Tile>
      </div>

      <div className="clean-dash-split">
        <section className="clean-section clean-attention" aria-labelledby={attentionHeading}>
          <h2 id={attentionHeading}>Needs attention</h2>
          {alerts && alerts.evaluated_at == null && (
            <p className="clean-hint" role="status">Waiting for the first rule evaluation. Stored rule state is not a new check.</p>
          )}
          {evaluationStale && (
            <p className="clean-hint" role="status">
              Rule evaluation is not recent. These are retained states, not current health confirmation.
            </p>
          )}
          {incomplete && (
            <p className="clean-hint" role="status">
              Incomplete: {unavailable.join(', ')} could not be checked, so this list may be missing items.
            </p>
          )}
          {count === 0 ? (
            <p className="clean-empty">
              {incomplete ? 'No items found in the sources that could be checked.' : 'Nothing needs attention.'}
            </p>
          ) : (
            <div className="clean-groups">
              {groups.map((group) => {
                const rows = items.filter((item) => item.target === group.target)
                if (rows.length === 0) return null
                const headingId = `${attentionHeading}-${group.target}`
                return (
                  <section className="clean-group" data-target={group.target} aria-labelledby={headingId} key={group.target}>
                    <h3 className="clean-group-title" id={headingId}>{group.title(weightOf(rows))}</h3>
                    <ul className="clean-list">
                      {rows.slice(0, MAX_ROWS).map((item) => (
                        <li className="clean-item" key={item.key}>
                          <button type="button" className="clean-row clean-row-nav" onClick={() => onNavigate(item.target)}>
                            <span className="clean-row-main">
                              <span className="clean-row-status"><Status value={item.status} /></span>
                              <span className="clean-row-text">{item.text}</span>
                            </span>
                            {item.meta && item.meta.length > 0 && (
                              <span className="clean-row-meta">
                                {item.meta.map((part, index) => <span key={index}>{part}</span>)}
                              </span>
                            )}
                            <span className="clean-sr">, opens {targetName[item.target]}</span>
                          </button>
                        </li>
                      ))}
                      {rows.length > MAX_ROWS && (
                        <li className="clean-item clean-more">and {rows.length - MAX_ROWS} more</li>
                      )}
                    </ul>
                  </section>
                )
              })}
            </div>
          )}
        </section>

        <section className="clean-card clean-traffic" aria-labelledby={trafficHeading}>
          <div className="clean-card-head">
            <h2 className="clean-card-title" id={trafficHeading}>Internet traffic</h2>
            <span className="clean-card-note">Past 6 hours · 5-minute averages</span>
          </div>
          <ul className="clean-traffic-list">
            <TrafficRow tone="download" label="Download" metric={download} />
            <TrafficRow tone="upload" label="Upload" metric={upload} />
          </ul>
          {(hasObservedSamples(download) || hasObservedSamples(upload)) && (
            <p className="clean-traffic-axis" aria-hidden="true"><span>6 h ago</span><span>Now</span></p>
          )}
        </section>
      </div>
    </div>
  )
}
