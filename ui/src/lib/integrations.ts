/** One completed hour of AdGuard Home's own per-hour counts. `hour` is its start in unix milliseconds; every figure covers exactly that one hour. */
export interface AdGuardHour { hour: number; queries: number; blocked: number }
export type AdGuardHistoryRange = '24h' | '7d' | '30d' | '90d'
export type AdGuardHistoryOutcome = '' | 'ok' | 'unreachable' | 'invalid' | 'statistics_off' | 'daily_only' | 'no_server_time' | 'deferred' | 'clock_skew' | 'window_too_short'
/** The Owner's history schedule (off by default), its latest poll and the stored hours of one range. Times are unix milliseconds.
 *  `revision` moves on every schedule change and connection save or removal; a change must name the one it was made against. */
export interface AdGuardHistory {
  enabled: boolean; interval_s: number; revision: number; changed_at: number | null; changed_by: string
  last_attempt_at: number | null; last_success_at: number | null; last_outcome: AdGuardHistoryOutcome
  bucket_s: number; retention_days: number; range: AdGuardHistoryRange; from: number; to: number; points: AdGuardHour[]
}
/** The saved connection, without its password. `revision` is the AdGuard Home settings revision it was read at (the history schedule's, which also moves on every connection save or removal): a save or removal must send it back, and a stale one is refused with 409. */
export interface AdGuardConfig {
  configured: boolean; url: string; username: string; has_password: boolean; tls_fingerprint: string; revision: number
}
export interface AdGuardResult {
  state: 'observed' | 'partial' | 'unavailable'; checked_at: number; source_url: string
  version?: string; running: boolean | null; protection_enabled: boolean | null
  dns_queries: number | null; blocked_filtering: number | null; avg_processing_ms: number | null; notes: string[]
}
export interface WireGuardResult {
  device_id: number; state: 'observed' | 'partial' | 'unavailable'; checked_at: number
  interfaces: Array<{ name: string; peers: Array<{
    public_key: string; last_handshake: number | null; handshake_state: 'observed' | 'never' | 'unavailable'
    rx_bytes: number | null; tx_bytes: number | null
  }> }>; notes: string[]
}
/** What the MQTT publisher is doing now. Never waits on the broker. */
export interface MQTTStatus {
  state: 'off' | 'connecting' | 'connected' | 'retrying'
  last_error: string; last_error_at: number | null; connected_at: number | null; last_publish_at: number | null
  published: number; queued_alerts: number; dropped_alerts: number
}
/** The owner's MQTT publishing setting (D31). The broker password is never returned, only whether one is saved. */
export interface MQTTSetting {
  configured: boolean; host: string; port: number; tls: boolean; tls_fingerprint: string
  username: string; has_password: boolean; topic_prefix: string; client_id: string
  enabled: boolean
  /** Moves on every change, removal included; 0 only before the first save. */
  revision: number
  changed_at: number | null; changed_by: string
  topics: { status: string; devices: string; wan: string; alerts: string; test: string }
  status: MQTTStatus
  /** Exactly what the broker receives, one line each, as the form shows it; then who can read it, what stays and when anything is sent, a paragraph each. */
  disclosure: string[]; caveats: string[]; default_topic_prefix: string
  /** Home Assistant discovery: its own switch, off by default even while publishing is on. */
  discovery: MQTTDiscovery
}
/** Home Assistant MQTT discovery (D31, Phase 20). `topic` is the discovery topic pattern under `prefix`; `retained_prefix` is where announced messages are still kept on the broker, empty when none are. */
export interface MQTTDiscovery {
  enabled: boolean; prefix: string; default_prefix: string; topic: string; retained_prefix: string
  disclosure: string[]; caveats: string[]
}
export interface MQTTBrokerInput {
  host: string; port: number; tls: boolean; tls_fingerprint: string; username: string; topic_prefix: string
  /** Omitted keeps the saved password, allowed only when broker, port, TLS, pin and username are unchanged. */
  password?: string
  /** `revision` as the form was opened, 0 when nothing was saved: a save from an outdated form is refused with code `stale`. */
  expected_revision: number
}
export interface MQTTTestResult {
  state: 'published' | 'connected' | 'failed'; topic?: string; error?: string; checked_at: number
}
