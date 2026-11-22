export type AlertCondition = 'device_offline' | 'wan_latency' | 'wan_loss' | 'speed_below_plan'
export interface AlertRuleInput {
  name: string; condition: AlertCondition; device_id: number; threshold: number
  hold_seconds: number; cooldown_seconds: number; enabled: boolean
}
export interface AlertRule extends AlertRuleInput {
  id: number; state: 'disabled' | 'unknown' | 'pending' | 'firing' | 'clear'
  since: number | null; value: number | null; observed_at: number | null; reason: string
}
export interface AlertIncident {
  id: number; rule_id: number; rule_name: string; device_id: number; device_name: string
  condition: AlertCondition; state: 'firing' | 'resolved'; started_at: number; resolved_at: number | null
  value: number | null; delivery_state: 'not_configured' | 'pending' | 'sent' | 'failed' | 'cooldown' | 'cancelled'; delivery_error: string
}
export interface AlertDelivery {
  configured: boolean; host: string; enabled: boolean
  last_attempt_at: number | null; last_success_at: number | null; last_error: string
}
export interface AlertResponse {
  rules: AlertRule[]; incidents: AlertIncident[]; delivery: AlertDelivery; evaluated_at: number | null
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

let alertRequests = 0
/**
 * The place of an alert load among all of them, the shell's poll and the
 * Alerts screen alike: take it when the request starts. A result whose number
 * is lower than one already shown started earlier and must not replace it.
 */
export function nextAlertsRequest(): number {
  return ++alertRequests
}
