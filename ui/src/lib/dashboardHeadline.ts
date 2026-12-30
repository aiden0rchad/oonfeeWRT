import type { AlertResponse } from './alerts'
import type { Dashboard, Device } from './api'
import { attention, weightOf } from './dashboardAttention'
import type { Attention, AttentionItem } from './dashboardAttention'
import { alertRows, clientCountKnown, deviceStateMismatch, reachability, validCount, validWANValue } from './dashboardFacts'
import { decimal, latency, timeOfDay } from './format'

/**
 * The dashboard's one sentence (design direction 4.4). The first rule that
 * matches wins:
 *
 *  1. a gateway has a fresh observation of no default route
 *  2. the fixed-target ping gets no reply
 *  3. devices are offline
 *  4. an alert rule is firing or an incident is open
 *  5. a device has an invalid management configuration
 *  6. none of the above and every gate holds: "No problems detected in current checks."
 *  7. none of the above but a gate fails: what could not be checked, or the warnings left
 *
 * A successful response is not proof of health, so rule 6 needs every gate:
 * reachability fresh and answering, consistent device totals, a current rule
 * evaluation, and the alert rules, the warning/error feed and the inventory
 * all read with nothing left in the attention list. Never a score.
 */

export type HeadlineRule = 1 | 2 | 3 | 4 | 5 | 6 | 7

export interface HeadlineFact {
  key: 'devices' | 'clients' | 'internet'
  /** The screen that owns the fact. */
  target: 'devices' | 'clients' | 'statistics'
  text: string
}

export interface Headline {
  /** null while the first alert response is awaited and no rule that does not need it matched. */
  rule: HeadlineRule | null
  sentence: string
  /** The colour of the 8 px dot before the sentence; null draws none. Rule 4 takes the named alert's urgency. */
  tone: 'critical' | 'warning' | 'accent' | null
  /** What the condition means for the network, for rules 1 and 5. */
  note: string | null
  /** What else needs attention, beyond what the sentence already names. */
  more: string | null
  /** Checks that could not be made or are not current, as sentences. */
  gates: string[]
  /** The three facts in one line, when there is nothing else to say. */
  facts: HeadlineFact[] | null
  attention: Attention
}

const plural = (n: number, singular: string, many = `${singular}s`) => `${decimal(n)} ${n === 1 ? singular : many}`

/** "and 2 more things need attention", a lower bound when a source is unavailable. */
function moreText(count: number, atLeast: boolean): string {
  const things = `${atLeast ? 'at least ' : ''}${decimal(count)} more ${count === 1 ? 'thing' : 'things'}`
  return `and ${things} ${count === 1 && !atLeast ? 'needs' : 'need'} attention`
}

/** The time the fixed target last answered inside the payload's window, or
 *  where the observed window starts when it holds no reply at all. */
function replyEvidence(data: Dashboard, now: number): string {
  const metric = data.wan?.metrics?.reachable
  const observed = (metric?.points ?? []).filter((point) => validWANValue(metric?.kind ?? '', point.value))
  const replies = observed.filter((point) => (point.value as number) > 0)
  if (replies.length > 0) {
    return ` Last reply ${timeOfDay(Math.max(...replies.map((point) => point.ts)) / 1000, now)}.`
  }
  if (observed.length > 0) {
    return ` No reply observed since ${timeOfDay(Math.min(...observed.map((point) => point.ts)) / 1000, now)}.`
  }
  return ''
}

function facts(data: Dashboard): HeadlineFact[] {
  const d = data.devices
  const devices = deviceStateMismatch(d)
    ? 'device counts unavailable: the reported states do not match the total'
    : d.total === 0
      ? 'no devices adopted yet'
      : d.online === d.total
        ? `${plural(d.total, 'device')} online`
        // A paused device is not counted as down: say so, so "2 of 3 online"
        // is not read as one device missing.
        : `${decimal(d.online)} of ${plural(d.total, 'device')} online${d.paused > 0 ? `, ${decimal(d.paused)} paused` : ''}`

  let clients: string
  if (!clientCountKnown(data)) {
    clients = 'client count unavailable'
  } else {
    clients = data.active_devices === 0 ? 'no clients connected' : plural(data.active_devices, 'client')
    if (!data.wireless_clients_complete) {
      const silent = data.wireless_clients_unknown_on ?? []
      clients += `; Wi-Fi client count unavailable: ${silent.length > 0 ? silent.join(', ') : 'one or more devices'} did not report`
      // What the reporting devices did identify is a lower bound, never the total.
      if (validCount(data.wireless_clients) && data.wireless_clients > 0) {
        clients += `; at least ${decimal(data.wireless_clients)} identified on Wi-Fi`
      }
    } else if (validCount(data.wireless_clients) && data.wireless_clients > 0) {
      clients += `, ${decimal(data.wireless_clients)} on Wi-Fi`
    }
  }

  const reachable = data.wan?.metrics?.reachable
  const delay = data.wan?.metrics?.latency_ms
  const delayValue = delay && delay.status !== 'unavailable' && validWANValue(delay.kind, delay.value)
    ? delay.value
    : null
  const state = reachability(reachable)
  const internet = reachable?.status === 'last_observed'
    ? 'internet reachability not current'
    : state === 'no-reply'
      ? 'internet not answering'
      : state === 'unknown'
        ? `internet reachability unknown: ${unknownReachability(data.wan)}`
        : delayValue != null ? `internet answering in ${latency(delayValue)}` : 'internet answering'

  return [
    { key: 'devices', target: 'devices', text: devices },
    { key: 'clients', target: 'clients', text: clients },
    { key: 'internet', target: 'statistics', text: internet },
  ]
}

export function headline({ data, devices, devicesLoaded, alerts, alertsFailed, now }: {
  data: Dashboard
  devices: Device[]
  devicesLoaded: boolean
  /** The last alert response that arrived; kept when a later refresh fails. */
  alerts: AlertResponse | null
  /** True when the latest alert request failed. */
  alertsFailed: boolean
  /** Epoch milliseconds. */
  now: number
}): Headline {
  const list = attention({ data, devices, devicesLoaded, alerts, alertsFailed, now })
  const of = (...kinds: AttentionItem['kind'][]) => list.items.filter((item) => kinds.includes(item.kind))
  const d = data.devices
  const reachable = data.wan?.metrics?.reachable
  const feed = alertRows(data.recent_alert_events)

  // Checks that could not be made. The first group applies to every rule; the
  // rest only decide between rules 6 and 7.
  const sources: string[] = []
  if (alertsFailed) sources.push('Alert rules could not be checked.')
  else if (alerts == null) sources.push('Alert rules have not answered yet.')
  else if (list.evaluation === 'never') sources.push('Alert rules have not been evaluated yet.')
  else if (list.evaluation === 'stale') sources.push('Alert rule evaluation is not recent.')
  if (!feed.available) sources.push('The warning and error feed is unavailable.')
  else if (feed.invalid > 0) sources.push('The warning and error feed is incomplete.')
  if (!devicesLoaded) sources.push('The device inventory has not loaded.')

  const result = (
    rule: HeadlineRule,
    sentence: string,
    covered: AttentionItem[],
    note: string | null = null,
  ): Headline => {
    const rest = list.count - weightOf(covered)
    const more = rest > 0 ? moreText(rest, list.incomplete) : null
    return {
      rule,
      sentence,
      tone: rule === 4 ? covered[0].tone : 'critical',
      note,
      more,
      gates: sources,
      facts: more == null && sources.length === 0 ? facts(data) : null,
      attention: list,
    }
  }

  // 1: gateway_uplinks, through missingWAN().
  const noRoute = of('wan')
  if (noRoute.length > 0) {
    return result(1,
      noRoute.length === 1
        ? `${noRoute[0].subject} has no internet route.`
        : `${decimal(noRoute.length)} gateways have no internet route.`,
      noRoute,
      'The gateway answers, but clients may have no internet access. Check its WAN cable, the upstream modem and the OpenWrt interface status.')
  }

  // 2: wan.metrics.reachable, through reachability().
  if (reachability(reachable) === 'no-reply' && reachable?.status === 'fresh') {
    return result(2, `The internet is not answering.${replyEvidence(data, now)}`, [])
  }

  // 3: devices.offline, named from the device list.
  const offline = of('offline', 'offline-count')
  const offlineCount = weightOf(offline) || (validCount(d.offline) ? d.offline : 0)
  if (offlineCount > 0) {
    const named = offline.length === 1 && offline[0].subject
    const outOf = validCount(d.total) && d.total >= offlineCount ? ` of ${decimal(d.total)}` : ''
    return result(3,
      named
        ? `${named} is offline.`
        : `${decimal(offlineCount)}${outOf} ${offlineCount === 1 && !outOf ? 'device' : 'devices'} ${offlineCount === 1 ? 'is' : 'are'} offline.`,
      offline)
  }

  // Rule 4 cannot be decided before the alert rules have answered once; rules
  // 1-3 and 5 do not need them, so a known problem is never hidden behind the wait.
  const pending = alerts == null && !alertsFailed

  // 4: api.alerts, a firing rule or an open incident; the list puts the most urgent first. The sentence starts with
  // its urgency, so the dot's colour is never the only place it is said.
  const [alert] = pending ? [] : of('rule', 'incident', 'incident-count')
  if (alert) {
    return result(4,
      alert.subject
        ? `${alert.urgency ? `${alert.urgency}: ` : ''}${alert.subject}.`
        : `${plural(alert.weight, 'incident is', 'incidents are')} open; urgency not known.`,
      [alert])
  }

  // 5: invalidGateways() and Device.management_mode_error.
  const invalid = of('config')
  if (invalid.length > 0) {
    return result(5,
      invalid.length === 1
        ? `${invalid[0].subject}’s configuration is invalid; writes are blocked.`
        : `${decimal(invalid.length)} devices have an invalid configuration; writes are blocked.`,
      invalid,
      'The controller fails closed and leaves an invalid device out of desired-state operations.')
  }

  // Nothing known so far is wrong, and rule 4 is still undecided.
  if (pending) {
    return {
      rule: null, sentence: 'Checking alert rules…', tone: null, note: null, more: null,
      gates: [], facts: null, attention: list,
    }
  }

  // Gates that only decide between "no problems" and "nothing wrong in what could be checked".
  const gates: string[] = []
  if (reachability(reachable) === 'no-reply' && reachable?.status === 'last_observed') {
    gates.push(reachable.as_of != null
      ? `The last internet check, at ${timeOfDay(reachable.as_of / 1000, now)}, got no reply; nothing measured since.`
      : 'The last internet check got no reply; nothing measured since.')
  } else if (reachability(reachable) !== 'reachable') {
    gates.push(`Internet reachability is unknown: ${unknownReachability(data.wan)}.`)
  } else if (reachable?.status !== 'fresh') {
    gates.push(reachable?.as_of
      ? `Internet reachability was last observed ${timeOfDay(reachable.as_of / 1000, now)}.`
      : 'Internet reachability is not current.')
  }
  if (deviceStateMismatch(d)) gates.push('The reported device counts do not match the inventory total.')
  else if (d.unknown > 0) gates.push(`${plural(d.unknown, 'device has', 'devices have')} not been polled yet.`)
  gates.push(...sources)

  // What is left in the list here can only be warning and error events.
  const events = of('event')
  const warnings = events.filter((item) => item.status === 'warning').length
  const errors = events.length - warnings

  if (gates.length === 0 && list.count === 0) {
    // 6
    return {
      rule: 6, sentence: 'No problems detected in current checks.', tone: null, note: null, more: null,
      gates: [], facts: facts(data), attention: list,
    }
  }

  // 7
  const kinds = [
    warnings > 0 ? plural(warnings, 'recent warning') : '',
    errors > 0 ? plural(errors, 'recent error') : '',
  ].filter(Boolean)
  return {
    rule: 7,
    sentence: events.length === 0
      ? 'Nothing wrong in what could be checked.'
      : errors === 0
        ? 'Recent warnings need review.'
        : warnings === 0 ? 'Recent errors need review.' : 'Recent warnings and errors need review.',
    tone: 'warning',
    note: null,
    more: events.length > 0
      ? `${list.incomplete ? 'at least ' : ''}${kinds.join(' and ')} ${events.length === 1 ? 'is' : 'are'} listed below`
      : null,
    gates,
    facts: null,
    attention: list,
  }
}

/** Why there is no reachability reading. A metric's `meaning` says what the figure is ("… (1 reachable, 0
 *  unreachable)."), not why it is missing, so it cannot stand in for the reason. */
function unknownReachability(wan: Dashboard['wan'] | null | undefined): string {
  if (!wan?.metrics?.reachable) return 'no fixed-target ping evidence'
  if (!wan.gateway) return 'no managed gateway could be selected to ping from'
  return `${wan.gateway.name || 'the gateway'} has no current ping result${wan.target ? ` for ${wan.target}` : ''}`
}
