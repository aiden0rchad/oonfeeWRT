export type AlertCondition = 'device_offline' | 'wan_latency' | 'wan_loss' | 'memory_use' | 'roam_rate' | 'speed_below_plan'
/** Owner decision D23. Urgency colours and orders an incident; it never changes the hold, cooldown or evidence rules. */
export type AlertUrgency = 'critical' | 'warning' | 'info'
/** Owner decision D23. A rule's category follows from its condition; the server sets it. */
export type AlertCategory = 'device' | 'internet' | 'wifi' | 'client' | 'port' | 'system'
export interface AlertRuleInput {
  name: string; condition: AlertCondition; device_id: number; threshold: number
  hold_seconds: number; cooldown_seconds: number; urgency: AlertUrgency; enabled: boolean
}
export interface AlertRule extends AlertRuleInput {
  id: number; category: AlertCategory; state: 'disabled' | 'unknown' | 'pending' | 'firing' | 'clear'
  since: number | null; value: number | null; observed_at: number | null; reason: string
  /** The rule's open incident, null when none; may be older than the newest 100 listed. Only Enabled may change while set. */
  open_incident_id?: number | null
}
export interface AlertIncident {
  id: number; rule_id: number; rule_name: string; device_id: number; device_name: string
  condition: AlertCondition; category: AlertCategory; urgency: AlertUrgency
  state: 'firing' | 'resolved'; started_at: number; resolved_at: number | null
  value: number | null; delivery_state: 'not_configured' | 'pending' | 'sent' | 'failed' | 'cooldown' | 'cancelled'; delivery_error: string
  /** Each ntfy or Telegram channel's state for the latest event queued; `delivery_state` stays the webhook's. A channel that was off then has no entry. */
  channels?: { channel: number; state: 'pending' | 'sent' | 'failed' | 'cancelled' }[]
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
  device_offline: 'critical', wan_latency: 'warning', wan_loss: 'warning', memory_use: 'warning', roam_rate: 'warning', speed_below_plan: 'warning',
}

/** The category the server files each condition under; shown in a new rule's form before it is saved. */
export const CATEGORY_OF: Record<AlertCondition, AlertCategory> = {
  device_offline: 'device', wan_latency: 'internet', wan_loss: 'internet', memory_use: 'system', roam_rate: 'wifi', speed_below_plan: 'internet',
}

/** In D23's order. Client and port have no condition yet, so no rule is filed under them. */
export const CATEGORIES: { value: AlertCategory; label: string }[] = [
  { value: 'device', label: 'Device' }, { value: 'internet', label: 'Internet' }, { value: 'wifi', label: 'Wi-Fi' },
  { value: 'client', label: 'Client' }, { value: 'port', label: 'Port' }, { value: 'system', label: 'System' },
]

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
