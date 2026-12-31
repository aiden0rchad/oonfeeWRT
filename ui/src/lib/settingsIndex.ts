/**
 * The static index behind Settings search and the palette's Settings group
 * (design direction 4.8): label, help text and synonyms for every section and
 * every control worth finding. It is data, held in the UI; nothing is asked of
 * the server.
 *
 * `tab` is the Settings section (its `?section=` value; `network` is the Site
 * section and the default). `anchor` is the `data-setting` of the element the
 * search scrolls to; a field that lives inside an editor in the property panel
 * points at the list that opens it.
 */
export type SettingsSectionID =
  | 'network' | 'networks' | 'wireless' | 'groups'
  | 'integrations' | 'firmware' | 'updates' | 'diagnostics' | 'backups' | 'accounts' | 'tokens'

export interface SettingsSectionInfo {
  id: SettingsSectionID
  label: string
  /** Under the "Controller" heading of the navigation. */
  controller?: boolean
}

/** In navigation order. */
export const SETTINGS_SECTIONS: SettingsSectionInfo[] = [
  { id: 'network', label: 'Site' },
  { id: 'networks', label: 'Networks' },
  { id: 'wireless', label: 'Wireless' },
  { id: 'groups', label: 'Access point groups' },
  { id: 'integrations', label: 'Integrations' },
  { id: 'firmware', label: 'Firmware' },
  { id: 'updates', label: 'Updates', controller: true },
  { id: 'diagnostics', label: 'Diagnostics', controller: true },
  { id: 'backups', label: 'Backup and restore', controller: true },
  { id: 'accounts', label: 'Accounts', controller: true },
  { id: 'tokens', label: 'API tokens', controller: true },
]

export interface SettingsEntry {
  key: string
  tab: SettingsSectionID
  anchor?: string
  label: string
  help: string
  terms: string[]
}

const section = (info: SettingsSectionInfo, help: string, terms: string[] = []): SettingsEntry =>
  ({ key: `section:${info.id}`, tab: info.id, label: info.label, help, terms })

const [site, networks, wireless, groups, integrations, firmware, updates, diagnostics, backups, accounts, tokens] = SETTINGS_SECTIONS

export const SETTINGS_INDEX: SettingsEntry[] = [
  section(site, 'Site name, identity and sending changes to the routers', ['preview', 'apply', 'router changes']),
  section(networks, 'VLANs, addresses, DHCP, IPv6 and firewall zones', ['lan', 'subnet']),
  section(wireless, 'Wireless networks, mesh backhauls, uplinks and neighbour reports', ['wifi', 'wi-fi', 'wlan', 'ssid']),
  section(groups, 'The sets of access points a wireless network is published on', ['ap groups']),
  section(integrations, 'AdGuard Home and WireGuard checks, and MQTT publishing', ['dns', 'mqtt', 'home assistant']),
  section(firmware, 'Stored firmware identity and official maintenance updates', ['openwrt', 'sysupgrade']),
  section(updates, 'Controller release status and upgrade guidance', ['upgrade', 'version', 'release']),
  section(diagnostics, 'Redacted, stored-only support bundles', ['support', 'bundle']),
  section(backups, 'Encrypted controller backup, preview and restore', ['export', 'import', 'restore']),
  section(accounts, 'Controller accounts, roles, passwords and sessions', ['users', 'owner', 'administrator', 'operator', 'password', 'sign in', 'sessions']),
  section(tokens, 'Credentials for scripts, integrations and assistants, shown once', ['api', 'token', 'bearer', 'automation', 'script', 'integration', 'key']),

  { key: 'site-name', tab: 'network', anchor: 'site-name', label: 'Site name', help: 'The name of this site', terms: [] },
  { key: 'site-identity', tab: 'network', anchor: 'site-identity', label: 'Site identifier', help: 'Seeds the 802.11r mobility domain; it does not change', terms: ['uuid', 'mobility domain', '802.11r'] },
  { key: 'internet-plan', tab: 'network', anchor: 'internet-plan', label: 'Internet plan', help: 'Contracted download and upload rates that speed tests are compared with', terms: ['contract', 'isp', 'mbps', 'speed', 'bandwidth', 'plan'] },
  { key: 'router-changes', tab: 'network', anchor: 'router-changes', label: 'Preview changes', help: 'Read every device and review what would change before Apply', terms: ['apply', 'review', 'send', 'pending changes'] },

  { key: 'network-list', tab: 'networks', anchor: 'networks-list', label: 'Add a network', help: 'Networks and their VLAN, address and firewall zone', terms: ['vlan', 'subnet', 'cidr'] },
  { key: 'network-zone', tab: 'networks', anchor: 'networks-list', label: 'Firewall zone', help: 'Open a network to change its zone', terms: ['fw4', 'zone'] },
  { key: 'network-router-access', tab: 'networks', anchor: 'networks-list', label: 'Allow clients to reach this router', help: 'Open a network to change its zone Input policy', terms: ['router access', 'input', 'zone'] },
  { key: 'lan-port-roles', tab: 'networks', anchor: 'lan-port-roles', label: 'LAN port roles', help: 'Make a LAN port a trunk, or an access port of one network', terms: ['trunk', 'access port', 'untagged', 'switch port', 'pvid'] },
  { key: 'network-dhcp', tab: 'networks', anchor: 'networks-list', label: 'DHCP server', help: 'Open a network to change its pool and lease time', terms: ['pool', 'lease'] },
  { key: 'network-ipv6', tab: 'networks', anchor: 'networks-list', label: 'IPv6', help: 'Open a network to choose router managed, prefix delegation or disabled', terms: ['prefix delegation', 'ra', 'dhcpv6'] },

  { key: 'wlan-list', tab: 'wireless', anchor: 'wlan-list', label: 'Wireless networks', help: 'Add or open a wireless network', terms: ['ssid', 'wifi', 'wi-fi'] },
  { key: 'wlan-passphrase', tab: 'wireless', anchor: 'wlan-list', label: 'Wireless passphrase', help: 'Open a wireless network to set its passphrase', terms: ['password', 'key', 'psk'] },
  { key: 'wlan-security', tab: 'wireless', anchor: 'wlan-list', label: 'Wireless security', help: 'WPA2, WPA3, enhanced open, protected management frames', terms: ['wpa3', 'wpa2', 'pmf', 'encryption'] },
  { key: 'wlan-roaming', tab: 'wireless', anchor: 'wlan-list', label: 'Roaming', help: '802.11r fast transition and 802.11k/v', terms: ['802.11r', '802.11k', '802.11v', 'fast transition'] },
  { key: 'wlan-isolation', tab: 'wireless', anchor: 'wlan-list', label: 'Hide the SSID and client isolation', help: 'Open a wireless network to hide it or isolate its clients', terms: ['hidden', 'isolate'] },
  { key: 'roaming-status', tab: 'wireless', anchor: 'roaming-status', label: 'Roaming status', help: '802.11r, k and v per SSID: desired, read back and runtime', terms: ['802.11r', '802.11k', '802.11v', 'fast transition', 'drift'] },
  { key: 'steering-status', tab: 'wireless', anchor: 'steering-status', label: 'Steering (usteer)', help: 'What usteer, where you installed it, reports on each access point', terms: ['usteer', 'band steering', 'client steering', 'roams'] },
  { key: 'sticky-threshold', tab: 'wireless', anchor: 'sticky-threshold', label: 'Sticky-client threshold', help: 'Flag clients that stay on a weak access point when another was listed (inferred)', terms: ['sticky', 'rssi', 'signal', 'roam', 'weak'] },
  { key: 'signal-matrix', tab: 'wireless', anchor: 'signal-matrix', label: 'Signal matrix', help: 'Which access point reported which client in the last 24 hours', terms: ['rssi', 'signal', 'coverage', 'heard'] },
  { key: 'mesh-list', tab: 'wireless', anchor: 'mesh-list', label: 'Mesh backhauls', help: 'Link access points over the air', terms: ['mesh', 'backhaul', 'sae'] },
  { key: 'uplinks', tab: 'wireless', anchor: 'uplinks', label: 'Wireless uplinks', help: 'Bridge an uncabled device over Wi-Fi', terms: ['bridge', 'client mode', 'repeater'] },
  { key: 'mesh-health', tab: 'wireless', anchor: 'mesh-health', label: 'Backhaul health', help: 'The state of the mesh links', terms: ['mesh health'] },
  { key: 'neighbours', tab: 'wireless', anchor: 'neighbours', label: 'Neighbour reports', help: '802.11k neighbour lists for roaming', terms: ['802.11k', 'distribute'] },

  { key: 'groups-list', tab: 'groups', anchor: 'groups-list', label: 'Add an access point group', help: 'Choose which access points belong to a group', terms: ['ap group', 'members', 'membership'] },
  { key: 'overrides', tab: 'groups', anchor: 'overrides', label: 'Per-device overrides', help: 'Set in each device panel, under Manage', terms: ['override', 'do not publish here', 'hide here', 'isolate clients here'] },

  { key: 'integrations-adguard', tab: 'integrations', anchor: 'integrations-adguard', label: 'AdGuard Home', help: 'Connection and read-only check', terms: ['dns', 'adguard'] },
  { key: 'integrations-mqtt', tab: 'integrations', anchor: 'integrations-mqtt', label: 'MQTT publishing', help: 'Publish router state and alerts to your broker; off by default', terms: ['mqtt', 'broker', 'mosquitto', 'publish'] },
  { key: 'integrations-wireguard', tab: 'integrations', anchor: 'integrations-wireguard', label: 'WireGuard', help: 'Read-only check of a device', terms: ['vpn', 'wireguard'] },
  { key: 'firmware-inventory', tab: 'firmware', anchor: 'firmware-inventory', label: 'Firmware inventory', help: 'Installed and latest available OpenWrt release per device', terms: ['openwrt', 'release', 'board'] },
  { key: 'updates-check', tab: 'updates', anchor: 'updates-status', label: 'Check for controller updates', help: 'Installed, latest and last checked', terms: ['version', 'release', 'upgrade'] },
  { key: 'diagnostics-bundle', tab: 'diagnostics', anchor: 'diagnostics-bundle', label: 'Support bundle', help: 'Generate a redacted bundle for support', terms: ['logs', 'diagnostics'] },
  { key: 'diagnostics-polling', tab: 'diagnostics', anchor: 'diagnostics-polling', label: 'Poll focus and series count', help: 'Devices polled at the focus rate and time series stored', terms: ['polling', 'series', 'focus', 'telemetry'] },
  { key: 'backups-export', tab: 'backups', anchor: 'backups-export', label: 'Export a backup', help: 'An encrypted copy of controller state', terms: ['backup', 'export'] },
  { key: 'backups-restore', tab: 'backups', anchor: 'restore-controller', label: 'Restore the controller', help: 'Preview and restore from a backup file', terms: ['restore', 'import'] },
  { key: 'assistant-access', tab: 'tokens', anchor: 'assistant-access', label: 'Assistant access', help: 'Let an AI assistant read a summary over MCP; off by default', terms: ['mcp', 'ai', 'assistant', 'model context protocol', 'llm'] },
]

/**
 * Entries that match what was typed, best first: a label that starts with it,
 * then one that contains it, then help text or a synonym. Only sections the
 * signed-in role can open are offered.
 */
export function searchSettings(query: string, allowed: ReadonlySet<SettingsSectionID>, limit = 8): SettingsEntry[] {
  const needle = query.trim().toLowerCase()
  if (needle === '') return []
  const scored: { entry: SettingsEntry; score: number; order: number }[] = []
  SETTINGS_INDEX.forEach((entry, order) => {
    if (!allowed.has(entry.tab)) return
    const label = entry.label.toLowerCase()
    let score = 0
    if (label === needle) score = 5
    else if (label.startsWith(needle)) score = 4
    else if (label.includes(needle)) score = 3
    else if (entry.terms.some((term) => term.toLowerCase().includes(needle))) score = 2
    else if (entry.help.toLowerCase().includes(needle)) score = 1
    if (score > 0) scored.push({ entry, score, order })
  })
  scored.sort((a, b) => b.score - a.score || a.order - b.order)
  return scored.slice(0, limit).map((item) => item.entry)
}
