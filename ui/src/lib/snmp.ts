/** One interface of an SNMP device. Null is "the device did not say", never zero. */
export interface SNMPPort {
  index: number; name: string; alias?: string; physical: boolean; admin: string; oper: string
  /** Negotiated speed, only while the port is up and the device gives one that can be trusted. */
  speed_mbps: number | null
  duplex?: 'half' | 'full'
  /** Bits per second between the last two readings. */
  rx_bps: number | null; tx_bps: number | null
  /** Since the device started counting. */
  rx_errors: number | null; tx_errors: number | null
  poe?: { enabled: boolean | null; state: string; class: number | null }
}
export interface SNMPReading {
  read_at: number; sys_name: string; sys_descr: string; uptime_s: number | null; cpu_percent: number | null
  memory_used_bytes: number | null; memory_total_bytes: number | null; poe_budget_w: number | null; poe_used_w: number | null
  ports: SNMPPort[]; notes: string[]
}
/** A saved SNMP device, never with its community. `reading` is the last good one and is kept while the device fails to answer. */
export interface SNMPTarget {
  id: number; name: string; host: string; port: number; enabled: boolean
  /** False when the saved settings cannot be decrypted: it can only be removed. */
  readable: boolean
  revision: number; changed_at: number; changed_by: string
  state: 'off' | 'waiting' | 'ok' | 'failing'; attempted_at: number | null; error?: string; reading: SNMPReading | null
}
export interface SNMPTargets { targets: SNMPTarget[]; max_targets: number; interval_s: number }
export interface SNMPInput {
  name: string; host: string; port: number; enabled: boolean
  /** Omitted keeps the saved community, allowed only while the address and port are unchanged. */
  community?: string
}
