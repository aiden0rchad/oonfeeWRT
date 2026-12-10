import type { AlertIncident, AlertResponse, AlertRule } from './alerts'
import type { Dashboard, DashboardMetric, Device, EventRow } from './api'

/** Builders shared by the dashboard's test files. A default dashboard is one where every check passes. */

export const metric = (over: Partial<DashboardMetric> = {}): DashboardMetric => ({
  kind: 'k', unit: '', meaning: 'metric meaning', status: 'fresh', value: null, as_of: null, points: [], ...over,
})

export const dashboard = (over: Partial<Dashboard> = {}): Dashboard => ({
  devices: { total: 3, online: 3, offline: 0, pending: 0, paused: 0, unknown: 0 },
  wireless_clients: 5,
  wireless_clients_complete: true,
  known_devices: 9,
  active_devices: 9,
  upstream_devices: 0,
  unscoped_devices: 0,
  scoped_counts_known: true,
  gateway_uplinks: [],
  focused_devices: 0,
  quiesced_devices: 0,
  recent_events: [],
  recent_alert_events: [],
  series_count: 1,
  wan: {
    target: '1.1.1.1', probe: 'icmp', freshness: 'fresh', as_of: Date.now(),
    gateway: { device_id: 1, name: 'gw', route_interface: 'eth1', series_key: null },
    resolution: '5m', bucket_ms: 300_000, from: 0, to: 0,
    metrics: {
      download_bps: metric(), upload_bps: metric(), latency_ms: metric({ value: 12.34 }),
      loss_pct: metric({ kind: 'loss_pct', value: 0 }), reachable: metric({ value: 1 }),
    },
  },
  access_points: [],
  ...over,
})

/** The default dashboard with some of its WAN metrics replaced. */
export const withWAN = (metrics: Partial<Dashboard['wan']['metrics']>, over: Partial<Dashboard['wan']> = {}): Dashboard => {
  const base = dashboard()
  return { ...base, wan: { ...base.wan, ...over, metrics: { ...base.wan.metrics, ...metrics } } }
}

export const device = (id: number, over: Partial<Device> = {}): Device => ({
  id, name: `device-${id}`, host: `10.0.0.${id}`, status: 'online', ...over,
}) as Device

export const rule = (id: number, state: AlertRule['state'], name = `rule-${id}`, urgency: AlertRule['urgency'] = 'critical'): AlertRule => ({
  id, name, state, condition: 'device_offline', category: 'device', urgency, device_id: 1, threshold: 0, hold_seconds: 300,
  cooldown_seconds: 3600, enabled: true, since: null, value: null, observed_at: null, reason: '',
})

export const incident = (id: number, rule_id: number, state: AlertIncident['state'] = 'firing', urgency: AlertIncident['urgency'] = 'critical'): AlertIncident => ({
  id, rule_id, rule_name: `rule-${rule_id}`, device_id: 1, device_name: 'device-1', condition: 'device_offline', category: 'device', urgency,
  state, started_at: 1, resolved_at: null, value: null, delivery_state: 'not_configured', delivery_error: '',
})

export const alertResponse = (over: Partial<AlertResponse> = {}): AlertResponse => ({
  rules: [], incidents: [], evaluated_at: Date.now() / 1000,
  delivery: { configured: false, host: '', enabled: false, last_attempt_at: null, last_success_at: null, last_error: '' },
  channels: [], private_ntfy: { allowed: false, changed_at: null, changed_by: '' }, push: { removed: [] },
  ...over,
})

export const feedEvent = (ID: number, Severity: string, Event = `event-${ID}`): EventRow =>
  ({ ID, TS: 1, Severity, Event, Detail: null }) as EventRow
