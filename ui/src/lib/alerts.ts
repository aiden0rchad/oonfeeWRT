import type { StatusTone } from '../components/ui'

export type AlertCondition = 'device_offline' | 'wan_latency' | 'wan_loss' | 'memory_use' | 'cpu_use' | 'temperature_high' | 'roam_rate' | 'speed_below_plan' | 'client_offline'
  | 'port_flapping' | 'port_degraded' | 'port_ghost' | 'wireguard_stale'
/** The conditions judged on a switch's ports (Phase 29): their device must have the switch function. */
export const PORT_CONDITIONS: readonly AlertCondition[] = ['port_flapping', 'port_degraded', 'port_ghost']
export const isPortCondition = (condition: AlertCondition) => PORT_CONDITIONS.includes(condition)
/** One port-read window: a port rule's shortest hold, since the readings it judges arrive this often. */
export const PORT_HOLD_MIN_SECONDS = 300
/** One WireGuard read interval: a stale-handshake rule's shortest hold (Phase 33). Each peer's threshold is on the
 *  peer, so the rule itself has none. */
export const WIREGUARD_HOLD_MIN_SECONDS = 300
/** Owner decision D23. Urgency colours and orders an incident; it never changes the hold, cooldown or evidence rules. */
export type AlertUrgency = 'critical' | 'warning' | 'info'
/** Owner decision D23. A rule's category follows from its condition; the server sets it. */
export type AlertCategory = 'device' | 'internet' | 'wifi' | 'client' | 'port' | 'system'
export interface AlertRuleInput {
  name: string; condition: AlertCondition; device_id: number; threshold: number
  hold_seconds: number; cooldown_seconds: number; urgency: AlertUrgency; enabled: boolean
  /** The client a client_offline rule follows, lower-case and colon-separated; absent for every other condition. */
  mac?: string
}
export interface AlertRule extends AlertRuleInput {
  id: number; category: AlertCategory; state: 'disabled' | 'unknown' | 'pending' | 'firing' | 'clear'
  since: number | null; value: number | null; observed_at: number | null; reason: string
  /** The rule's open incident, null when none; may be older than the newest 100 listed. Only Enabled may change while set. */
  open_incident_id?: number | null
  /** The stored name of the client a client_offline rule follows; absent when it has none. */
  client_name?: string
}
export interface AlertIncident {
  id: number; rule_id: number; rule_name: string; device_id: number; device_name: string
  condition: AlertCondition; category: AlertCategory; urgency: AlertUrgency
  state: 'firing' | 'resolved'; started_at: number; resolved_at: number | null
  value: number | null; delivery_state: 'not_configured' | 'pending' | 'sent' | 'failed' | 'cooldown' | 'cancelled'; delivery_error: string
  /** Each ntfy or Telegram channel's state for the latest event queued; `delivery_state` stays the webhook's. A channel that was off then has no entry. */
  channels?: { channel: number; state: 'pending' | 'sent' | 'failed' | 'cancelled' }[]
  /** A port incident's words when it opened: which ports and what each showed. */
  detail?: string
}
export interface AlertDelivery {
  configured: boolean; host: string; enabled: boolean
  last_attempt_at: number | null; last_success_at: number | null; last_error: string
}
export type AlertChannelKind = 'ntfy' | 'telegram' | 'webpush'
/** An ntfy, Telegram or browser-push destination beside the webhook, each with its own outbox. The API never returns
 * its secrets. `revision` is opaque and changes exactly when the saved destination does, in any session. A push
 * subscription's `endpoint_id` names its endpoint without revealing it, so a browser can find its own card. */
export interface AlertChannel {
  id: number; kind: AlertChannelKind; name: string; host: string; revision: string; enabled: boolean; queued: number
  last_attempt_at: number | null; last_success_at: number | null; last_error: string; endpoint_id?: string
}
/** A create or change. An omitted secret keeps the stored value; an empty ntfy `token` removes the access token. A
 * push subscription takes only `name` and `enabled` here; its destination comes from its browser. */
export interface AlertChannelInput {
  kind: AlertChannelKind; name: string; enabled: boolean
  server_url?: string; topic?: string; token?: string; chat_id?: string
}
/** A browser's PushSubscription as the controller stores it, with the controller key it was made with. */
export interface PushSubscriptionInput {
  name: string; public_key: string; endpoint: string; keys: { p256dh: string; auth: string }
}
/** A push subscription the controller removed because its push service reported it gone, newest first. */
export interface PushRemoval { name: string; host: string; at: number }
/** Owner decision D24: off by default; opens private-address servers to ntfy channels alone. */
export interface PrivateNtfy { allowed: boolean; changed_at: number | null; changed_by: string }
export interface AlertResponse {
  rules: AlertRule[]; incidents: AlertIncident[]; delivery: AlertDelivery; evaluated_at: number | null
  channels: AlertChannel[]; private_ntfy: PrivateNtfy; push: { removed: PushRemoval[] }
  counts?: { open_incidents: number }
}

/**
 * Open incidents, counting those the server totalled but did not list (it lists
 * the newest 100 retained). Missing or stale evidence never lowers this: an
 * incident stays open until the controller records its recovery.
 */
export function openIncidentCount(data: Pick<AlertResponse, 'incidents' | 'counts'>): number {
  const listed = data.incidents.filter((incident) => incident.state === 'firing').length
  return Math.max(data.counts?.open_incidents ?? 0, listed)
}

/** Most urgent first. `tone` is the colour of the state dot: critical red, warning amber, info the accent. */
export const URGENCIES: { value: AlertUrgency; word: string; tone: 'critical' | 'warning' | 'accent' }[] = [
  { value: 'critical', word: 'Critical', tone: 'critical' },
  { value: 'warning', word: 'Warning', tone: 'warning' },
  { value: 'info', word: 'Info', tone: 'accent' },
]

/** An urgency this build does not know (a newer controller) ranks and colours as critical, so it is never played down. */
export function urgencyOf(value: string) {
  return URGENCIES.find((urgency) => urgency.value === value) ?? { value, word: value || 'Critical', tone: 'critical' as const }
}

/** 0 for critical; ranks an unknown urgency first, with critical. */
export function urgencyRank(value: string): number {
  return Math.max(0, URGENCIES.findIndex((urgency) => urgency.value === value))
}

/** The urgency a new rule starts with for each condition: what a rule stored before urgency existed migrated to. */
export const DEFAULT_URGENCY: Record<AlertCondition, AlertUrgency> = {
  device_offline: 'critical', wan_latency: 'warning', wan_loss: 'warning', memory_use: 'warning', cpu_use: 'warning', temperature_high: 'warning', roam_rate: 'warning', speed_below_plan: 'warning',
  client_offline: 'warning', port_flapping: 'warning', port_degraded: 'warning', port_ghost: 'warning', wireguard_stale: 'warning',
}

/** The category the server files each condition under; shown in a new rule's form before it is saved. */
export const CATEGORY_OF: Record<AlertCondition, AlertCategory> = {
  device_offline: 'device', wan_latency: 'internet', wan_loss: 'internet', memory_use: 'system', cpu_use: 'system', temperature_high: 'system', roam_rate: 'wifi', speed_below_plan: 'internet',
  client_offline: 'client', port_flapping: 'port', port_degraded: 'port', port_ghost: 'port', wireguard_stale: 'device',
}

/** In D23's order. Port has no condition yet, so no rule is filed under it. */
export const CATEGORIES: { value: AlertCategory; label: string }[] = [
  { value: 'device', label: 'Device' }, { value: 'internet', label: 'Internet' }, { value: 'wifi', label: 'Wi-Fi' },
  { value: 'client', label: 'Client' }, { value: 'port', label: 'Port' }, { value: 'system', label: 'System' },
]

/** Only firing and pending are coloured (design direction, Alerts); every other state is a neutral word. */
export const RULE_STATE: Record<AlertRule['state'], { word: string; tone: StatusTone }> = {
  firing: { word: 'Firing', tone: 'critical' },
  pending: { word: 'Pending', tone: 'warning' },
  clear: { word: 'Clear', tone: 'neutral' },
  unknown: { word: 'Awaiting evidence', tone: 'unknown' },
  disabled: { word: 'Disabled', tone: 'neutral' },
}

/** `alerts.ClientOfflineDefaultHold`: twice the Clients screen's 15-minute online window, so a phone that leaves
 *  Wi-Fi while asleep and rejoins for its next background sync does not alert. */
export const CLIENT_OFFLINE_HOLD_SECONDS = 30 * 60

/** A MAC as the controller stores a client rule's: lower case, colon-separated. */
export const canonicalMac = (mac: string) => mac.trim().toLowerCase().replaceAll('-', ':')

/** Why an offline alert cannot follow this MAC, as the controller refuses it, or null when it can. `randomised` is a
 *  private (locally administered) address, which the device can be told to stop using. */
export function clientOfflineRefusal(mac: string): { reason: string; randomised: boolean } | null {
  const canonical = canonicalMac(mac)
  const refuse = (reason: string, randomised = false) => ({ reason, randomised })
  if (!/^[0-9a-f]{2}(:[0-9a-f]{2}){5}$/.test(canonical)) return refuse('This address is not a 48-bit MAC address, so an offline alert cannot follow it.')
  const first = Number.parseInt(canonical.slice(0, 2), 16)
  if (first & 0x01) return refuse('This is a group address, not one client’s own, so an offline alert cannot follow it.')
  if (first & 0x02) return refuse('This client uses a private address: a randomised (locally administered) MAC the device can replace at any time, so an offline alert cannot follow it.', true)
  if (canonical === '00:00:00:00:00:00') return refuse('This address is all zeros, not a client’s own, so an offline alert cannot follow it.')
  return null
}

/** Whether the controller's last rule evaluation (`evaluated_at`, Unix seconds) is too old, or ahead of this clock,
 *  to be read as current: rules are evaluated every minute. */
export const evaluationStale = (evaluatedAt: number | null, nowSeconds: number) =>
  evaluatedAt != null && (nowSeconds - evaluatedAt > 180 || evaluatedAt - nowSeconds > 60)
export const EVALUATION_PENDING = 'Waiting for the first rule evaluation. Stored rule state is not a new check.'
export const EVALUATION_OLD = 'Rule evaluation is not recent. These are retained states, not current health confirmation. Check the controller process and refresh.'

export function categoryLabel(value: string): string {
  return CATEGORIES.find((category) => category.value === value)?.label ?? value
}

/**
 * The open-incident mark on Insights and on the mobile menu button: its colour, the most urgent listed open
 * incident's, and the sentence that says the same in words. Incidents the server only counted (beyond the newest
 * 100) have no known urgency, so the mark is critical and the sentence says their urgency is not known. Null when
 * nothing is open.
 */
export function openIncidentMark(data: Pick<AlertResponse, 'incidents' | 'counts'>): { tone: 'critical' | 'warning' | 'accent'; text: string; word: string } | null {
  const count = openIncidentCount(data)
  if (count === 0) return null
  const open = data.incidents.filter((incident) => incident.state === 'firing')
  const opened = count === 1 ? 'An alert incident is open' : `${count} alert incidents are open`
  const unlisted = count - open.length
  if (unlisted > 0) {
    return { tone: 'critical', word: 'Urgency unknown', text: count === unlisted ? `${opened}; urgency not known` : `${opened}; the urgency of ${unlisted} is not known` }
  }
  const top = urgencyOf(open.reduce((most, incident) => urgencyRank(incident.urgency) < urgencyRank(most) ? incident.urgency : most, open[0].urgency))
  const word = top.word.toLocaleLowerCase()
  // By value: an urgency this build does not know ranks with critical but is not critical.
  const all = open.every((incident) => incident.urgency === top.value)
  return { tone: top.tone, word: top.word, text: count === 1 ? `${opened}, ${word}` : all ? `${opened}, all ${word}` : `${opened}, the most urgent ${word}` }
}

let alertRequests = 0
/**
 * The place of an alert load among all of them, the shell's poll and the
 * Alerts screen alike: take it when the request starts. A result whose number
 * is lower than one already shown started earlier and must not replace it.
 */
export function nextAlertsRequest(): number {
  return ++alertRequests
}
