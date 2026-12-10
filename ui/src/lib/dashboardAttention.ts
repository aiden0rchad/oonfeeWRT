import { urgencyOf, urgencyRank } from './alerts'
import type { AlertResponse } from './alerts'
import type { Dashboard, Device } from './api'
import { alertRows, eventText, invalidGateways, missingWAN } from './dashboardFacts'
import { ipv6RACondition } from './eventCondition'
import { dateTime, decimal } from './format'
import { SPEED_VANTAGE } from './speedtest'

/** A below-plan rule has no device: where its test ran stands beside it instead, as beside every plan comparison. */
const vantage = SPEED_VANTAGE.charAt(0).toLowerCase() + SPEED_VANTAGE.slice(1)

/**
 * The dashboard's Needs-attention list: named things that are wrong, each
 * counted once. Pure, so the headline and the list cannot disagree.
 *
 * Never a health score. A source that could not be read makes the count a
 * lower bound ("≥ N", "at least N") instead of a clean bill of health.
 */

/** The screen that owns a row, which is also the row's group in the list. */
export type AttentionGroup = 'alerts' | 'devices' | 'logs'

export interface AttentionItem {
  key: string
  kind: 'wan' | 'rule' | 'incident' | 'incident-count' | 'offline' | 'offline-count' | 'config' | 'event'
  /** The state word printed beside the dot; an alert row adds its urgency ("firing, warning"), so the colour is
   *  never its only carrier. */
  status: string
  /** The dot's colour: an alert row takes its urgency's (info is the accent); every other row is critical or warning. */
  tone: 'critical' | 'warning' | 'accent'
  /** An alert row's urgency word ("Warning"); the headline names it. */
  urgency?: string
  text: string
  group: AttentionGroup
  /** The device whose panel owns the row, when one is known. */
  deviceID?: number
  /** What the dashboard headline names when this row is its subject: the
   *  device ("Lab switch"), or the rule and its device ("High WAN latency on
   *  Studio gateway"). Absent on summary rows and log events. */
  subject?: string
  /** The device printed beside the sentence when the sentence does not name it. */
  device?: string
  /** How often a coalesced event occurred. */
  occurrences?: number
  /** When it started or was recorded, epoch seconds. */
  at?: number
  /** How many named things the row stands for: 1, except a summary row
   *  ("2 devices offline", "5 more open incidents …") which stands for its n. */
  weight: number
}

export interface Attention {
  items: AttentionItem[]
  /** The sum of the item weights. A lower bound when `incomplete`. */
  count: number
  /** Sources that could not be read, as phrases: "alert rules", "device inventory". */
  unavailable: string[]
  incomplete: boolean
  /** Alert rule evaluation: never ran, older than three minutes, or current. */
  evaluation: 'unknown' | 'never' | 'stale' | 'fresh'
}

export const attentionGroups: Array<{ group: AttentionGroup; label: string }> = [
  { group: 'alerts', label: 'Alerts' },
  { group: 'devices', label: 'Devices' },
  { group: 'logs', label: 'Recent warnings and errors' },
]

export const deviceName = (device: Pick<Device, 'name' | 'host'>) => device.name || device.host || 'Unnamed device'

export const weightOf = (items: AttentionItem[]) => items.reduce((total, item) => total + item.weight, 0)

/** Rule evaluation older than three minutes, or stamped more than a minute ahead, is not current. */
function evaluationState(alerts: AlertResponse | null, nowSeconds: number): Attention['evaluation'] {
  if (!alerts) return 'unknown'
  if (alerts.evaluated_at == null) return 'never'
  return nowSeconds - alerts.evaluated_at > 180 || alerts.evaluated_at - nowSeconds > 60 ? 'stale' : 'fresh'
}

export function attention({ data, devices, devicesLoaded, alerts, alertsFailed, now }: {
  data: Dashboard
  devices: Device[]
  devicesLoaded: boolean
  /** The last alert response that arrived; kept when a later refresh fails. */
  alerts: AlertResponse | null
  /** True when the latest alert request failed, whether or not an older response is kept. */
  alertsFailed: boolean
  /** Epoch milliseconds. */
  now: number
}): Attention {
  const items: AttentionItem[] = []
  const feed = alertRows(data.recent_alert_events)
  // The inventory, offline alerts and unreachable log describe the same outage.
  const offlineIDs = new Set(devicesLoaded ? devices.filter((device) => device.status === 'offline').map((device) => device.id) : [])

  for (const gateway of missingWAN(data.gateway_uplinks)) {
    items.push({
      key: `wan:${gateway.device_id}`, kind: 'wan', status: 'no route', tone: 'critical',
      text: `${gateway.name}: no active WAN route`, subject: gateway.name, group: 'devices',
      deviceID: gateway.device_id, weight: 1,
    })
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
  for (const gateway of invalidGateways(data.gateway_uplinks)) {
    const inventory = devicesLoaded ? devices.find((device) => device.id === gateway.device_id) : undefined
    addConfigProblem(gateway.device_id, inventory ? deviceName(inventory) : gateway.name,
      [gateway.management_mode_error, gateway.function_error])
  }

  // Firing rules and open incidents, most urgent first (a stable sort keeps the server's order within an
  // urgency), each in its urgency's colour. The headline names the first.
  const alertItems: { rank: number; item: AttentionItem }[] = []
  const firingRules = (alerts?.rules ?? []).filter((rule) => rule.state === 'firing')
  const firingRuleIDs = new Set(firingRules.map((rule) => rule.id))
  const alertState = (state: string, urgency: string) => ({
    status: `${state}, ${urgencyOf(urgency).word.toLocaleLowerCase()}`, tone: urgencyOf(urgency).tone, urgency: urgencyOf(urgency).word,
  })
  // What the headline names: the rule, and its device unless the rule's name already says it ("Lab gateway offline"
  // on Lab gateway), so enlarged text is not spent on it twice.
  const onDevice = (name: string, device: string | undefined) =>
    device && !name.toLocaleLowerCase().includes(device.toLocaleLowerCase()) ? `${name} on ${device}` : name
  for (const rule of firingRules) {
    if (rule.condition === 'device_offline' && offlineIDs.has(rule.device_id)) continue
    const rank = urgencyRank(rule.urgency)
    const state = alertState('firing', rule.urgency)
    if (rule.condition === 'speed_below_plan') {
      // The verdict rests on one test: say when it was measured, so it is not
      // read as the state of the line now.
      const measured = rule.observed_at != null ? `, test of ${dateTime(rule.observed_at)}` : ''
      alertItems.push({ rank, item: {
        key: `rule:${rule.id}`, kind: 'rule', ...state,
        text: `Alert rule “${rule.name}” is firing, ${vantage}${measured}`, subject: `${rule.name}, ${vantage}${measured}`,
        group: 'alerts', weight: 1,
      } })
      continue
    }
    const owner = devices.find((device) => device.id === rule.device_id)
    const on = owner ? deviceName(owner) : undefined
    alertItems.push({ rank, item: {
      key: `rule:${rule.id}`, kind: 'rule', ...state,
      text: `Alert rule “${rule.name}” is firing`, subject: onDevice(rule.name, on),
      device: on, group: 'alerts', weight: 1,
    } })
  }
  // An open incident of a rule that is itself listed as firing is the same problem.
  const openIncidents = (alerts?.incidents ?? []).filter((entry) => entry.state === 'firing')
  const rulesByID = new Map((alerts?.rules ?? []).map((rule) => [rule.id, rule]))
  for (const incident of openIncidents) {
    if (firingRuleIDs.has(incident.rule_id)) continue
    if (incident.condition === 'device_offline' && offlineIDs.has(incident.device_id)) continue
    const where = incident.condition === 'speed_below_plan' ? `, ${vantage}` : ` on ${incident.device_name}`
    // A below-plan incident stays open while no test can confirm recovery; say
    // so, so it is not read as a current finding about the line. The row adds
    // the rule's reason, which names the next step: a new test, or a plan
    // first when none is set.
    const owner = rulesByID.get(incident.rule_id)
    const waiting = incident.condition === 'speed_below_plan' && owner?.state === 'unknown'
    const awaiting = waiting ? ', awaiting evidence' : ''
    const step = waiting && owner?.reason ? `. ${owner.reason}` : ''
    alertItems.push({ rank: urgencyRank(incident.urgency), item: {
      key: `incident:${incident.id}`, kind: 'incident', ...alertState('open', incident.urgency),
      text: `Open incident “${incident.rule_name}”${where}${awaiting}${step}`,
      subject: `${incident.condition === 'speed_below_plan' ? `${incident.rule_name}${where}` : onDevice(incident.rule_name, incident.device_name)}${awaiting}`, group: 'alerts',
      at: incident.started_at, weight: 1,
    } })
  }
  items.push(...alertItems.sort((a, b) => a.rank - b.rank).map(({ item }) => item))
  // The server counts every open incident but lists only the newest ones. Every
  // visible open row (listed above or folded into its firing rule) is already
  // accounted for, so only the remainder is added, as one named item. Its
  // urgency is not known, so it is not played down: it takes the critical colour.
  // A firing rule always has an open incident; when that incident is older than the newest 100, the rule's row
  // already stands for it, so it is not counted again here.
  const listedRuleIDs = new Set(openIncidents.map((incident) => incident.rule_id))
  const unlistedFiring = firingRules.filter((rule) => !listedRuleIDs.has(rule.id)).length
  const hiddenOpen = Math.max(0, (alerts?.counts?.open_incidents ?? 0) - openIncidents.length - unlistedFiring)
  if (hiddenOpen > 0) {
    items.push({
      key: 'incident:hidden', kind: 'incident-count', status: 'open', tone: 'critical',
      text: `${decimal(hiddenOpen)} more open incident${hiddenOpen === 1 ? '' : 's'} not in the newest 100 shown; urgency not known`,
      group: 'alerts', weight: hiddenOpen,
    })
  }

  if (devicesLoaded) {
    for (const device of devices.filter((entry) => entry.status === 'offline')) {
      items.push({
        key: `offline:${device.id}`, kind: 'offline', status: 'offline', tone: 'critical',
        text: `${deviceName(device)} is offline`, subject: deviceName(device), group: 'devices',
        deviceID: device.id, weight: 1,
      })
    }
  } else if (data.devices.offline > 0) {
    items.push({
      key: 'offline:count', kind: 'offline-count', status: 'offline', tone: 'critical',
      text: `${decimal(data.devices.offline)} device${data.devices.offline === 1 ? '' : 's'} offline`,
      group: 'devices', weight: data.devices.offline,
    })
  }
  for (const [id, problem] of configProblems) {
    items.push({
      key: `config:${id}`, kind: 'config', status: 'invalid', tone: 'critical',
      text: `${problem.name}: invalid management configuration (${problem.reasons.join('; ')})`,
      subject: problem.name, group: 'devices', deviceID: id, weight: 1,
    })
  }
  for (const event of feed.rows) {
    // Event timestamps are epoch seconds. Older history stays in Recent activity and Logs.
    if (now / 1000 - event.TS > 24 * 3600) continue
    if (event.Event === 'device.unreachable' && event.DeviceID != null && offlineIDs.has(event.DeviceID)) continue
    const named = devices.find((device) => device.id === event.DeviceID)
    const condition = ipv6RACondition(event)
    items.push({
      key: `event:${event.ID}`, kind: 'event', status: event.Severity,
      tone: event.Severity === 'error' ? 'critical' : 'warning',
      text: eventText(event), group: 'logs', device: named ? deviceName(named) : undefined,
      occurrences: condition?.occurrences, at: event.TS, weight: 1,
    })
  }

  const unavailable: string[] = []
  if (alerts == null || alertsFailed) unavailable.push('alert rules')
  if (!feed.available) unavailable.push('warning/error feed')
  else if (feed.invalid > 0) unavailable.push('warning/error feed (partial)')
  if (!devicesLoaded) unavailable.push('device inventory')

  return {
    items,
    count: weightOf(items),
    unavailable,
    incomplete: unavailable.length > 0,
    evaluation: evaluationState(alerts, now / 1000),
  }
}
