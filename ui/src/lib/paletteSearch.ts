import type { Client, Device } from './api'

/** Where choosing a result goes. `screen` and `tab` are the shell's own ids. */
export type PaletteTarget =
  | { type: 'screen'; screen: string; tab?: string; anchor?: string }
  | { type: 'device'; id: number }
  | { type: 'client'; client: Client }

export type PaletteGroupID = 'screens' | 'settings' | 'devices' | 'clients'

export interface PaletteEntry {
  key: string
  group: PaletteGroupID
  /** The name shown, and the first text matched. */
  label: string
  /** Secondary line. Shown, not matched. */
  detail: string
  /** Further text to match: MAC, addresses, group names. */
  terms: string[]
  online?: boolean
  /** An operator's pause: drawn with the two-bar mark, not as online or offline. */
  paused?: boolean
  target: PaletteTarget
}

export interface PaletteMatch {
  entry: PaletteEntry
  /** [start, end) of the query inside `entry.label`, or null when the label
   *  does not contain it (the match came from a term or from scattered letters). */
  range: [number, number] | null
  /** [start, end) of the query inside `entry.detail`, or null when the detail
   *  line does not contain it. Independent of `range`: a query can occur in
   *  both, in either, or in neither (a MAC typed without its colons). */
  detailRange: [number, number] | null
}

export interface PaletteGroup {
  id: PaletteGroupID
  matches: PaletteMatch[]
  /** Matches before the cap. */
  total: number
}

export const PALETTE_GROUP_LIMIT = 8

const GROUP_ORDER: PaletteGroupID[] = ['screens', 'settings', 'devices', 'clients']
const MAC = /^[0-9a-f]{2}(?:[:-][0-9a-f]{2}){5}$/i
const HEX_QUERY = /^[0-9a-f:.-]+$/i
const WORD_CHARACTER = /[\p{L}\p{N}]/u

const EXACT = 5
const PREFIX = 4
const WORD_START = 3
const SUBSTRING = 2
const SUBSEQUENCE = 1

const hexDigits = (value: string) => value.replace(/[^0-9a-f]/gi, '').toLowerCase()
const capitalised = (value: string) => value.charAt(0).toUpperCase() + value.slice(1)

export function deviceEntries(devices: Device[]): PaletteEntry[] {
  return devices.map((device) => ({
    key: `device:${device.id}`,
    group: 'devices',
    label: device.name || device.mac,
    detail: [device.host || (device.name ? device.mac : ''), capitalised(device.status ?? 'unknown')].filter(Boolean).join(' · '),
    terms: [device.name, device.mac, device.host].filter(Boolean),
    // Paused is neither online nor offline: its own two-bar mark, and the detail line says "Paused".
    online: device.status === 'paused' ? undefined : device.status === 'online',
    paused: device.status === 'paused' || undefined,
    target: { type: 'device', id: device.id },
  }))
}

export function clientEntries(clients: Client[]): PaletteEntry[] {
  return clients.map((client) => ({
    // The exact stored MAC: rows whose MACs differ only in case are separate clients with their own records.
    key: `client:${client.mac}`,
    group: 'clients',
    label: client.name || client.mac,
    detail: [client.ipv4 || (client.name ? client.mac : ''), client.group, client.online ? 'Online' : 'Offline'].filter(Boolean).join(' · '),
    terms: [client.name, client.mac, client.ipv4, client.fixed_ip, client.group].filter((term): term is string => Boolean(term)),
    online: client.online,
    target: { type: 'client', client },
  }))
}

function textScore(text: string, query: string): number {
  const haystack = text.toLowerCase()
  if (haystack === query) return EXACT
  let at = haystack.indexOf(query)
  if (at === -1) return 0
  if (at === 0) return PREFIX
  for (; at !== -1; at = haystack.indexOf(query, at + 1)) {
    if (!WORD_CHARACTER.test(haystack[at - 1])) return WORD_START
  }
  return SUBSTRING
}

function macScore(term: string, digits: string): number {
  if (!MAC.test(term)) return 0
  const mac = hexDigits(term)
  if (mac === digits) return EXACT
  const at = mac.indexOf(digits)
  return at === 0 ? PREFIX : at > 0 ? SUBSTRING : 0
}

/** The query's letters appear in order, the first of them starting a word. */
function inOrder(text: string, query: string): boolean {
  const haystack = text.toLowerCase()
  for (let start = haystack.indexOf(query[0]); start !== -1; start = haystack.indexOf(query[0], start + 1)) {
    if (start > 0 && WORD_CHARACTER.test(haystack[start - 1])) continue
    let from = start + 1
    let found = true
    for (let index = 1; index < query.length && found; index++) {
      const at = haystack.indexOf(query[index], from)
      found = at !== -1
      from = at + 1
    }
    if (found) return true
  }
  return false
}

/**
 * Ranks entries against what was typed. An empty query lists every screen in
 * the order given and nothing else; otherwise each group holds its best
 * `limit` matches and reports how many there were in all.
 *
 * Strength, strongest first: the whole text, its start, the start of a word,
 * anywhere inside, then the letters in order from the start of a word (label
 * only, three letters or more: any looser and two letters match half the
 * inventory). A query of hex digits also matches a MAC written with any separators.
 * Equal strength: a match in the name before one in another field, online
 * before offline, then by name; screens keep their order.
 */
export function searchPalette(entries: PaletteEntry[], query: string, limit = PALETTE_GROUP_LIMIT): PaletteGroup[] {
  const needle = query.trim().toLowerCase()
  if (needle === '') {
    const screens = entries.filter((entry) => entry.group === 'screens')
    return screens.length === 0 ? [] : [{ id: 'screens', matches: screens.map((entry) => ({ entry, range: null, detailRange: null })), total: screens.length }]
  }
  const digits = HEX_QUERY.test(needle) ? hexDigits(needle) : ''
  const scored: { match: PaletteMatch; score: number; order: number }[] = []
  entries.forEach((entry, order) => {
    const named = textScore(entry.label, needle)
    let score = named
    for (const term of entry.terms) {
      if (score === EXACT) break
      score = Math.max(score, textScore(term, needle))
      if (digits.length >= 2) score = Math.max(score, macScore(term, digits))
    }
    if (score === 0 && needle.length >= 3 && inOrder(entry.label, needle)) score = SUBSEQUENCE
    if (score === 0) return
    const at = entry.label.toLowerCase().indexOf(needle)
    const detailAt = entry.detail.toLowerCase().indexOf(needle)
    const match: PaletteMatch = {
      entry,
      range: at === -1 ? null : [at, at + needle.length],
      detailRange: detailAt === -1 ? null : [detailAt, detailAt + needle.length],
    }
    // Doubled so that, at one strength, the name outranks any other field.
    scored.push({ match, score: score * 2 + Number(named === score), order })
  })
  return GROUP_ORDER.flatMap((id) => {
    const found = scored.filter((item) => item.match.entry.group === id)
    if (found.length === 0) return []
    found.sort((a, b) => {
      if (a.score !== b.score) return b.score - a.score
      if (id === 'screens' || id === 'settings') return a.order - b.order
      const online = Number(b.match.entry.online === true) - Number(a.match.entry.online === true)
      return online || a.match.entry.label.localeCompare(b.match.entry.label) || a.order - b.order
    })
    return [{ id, matches: found.slice(0, limit).map((item) => item.match), total: found.length }]
  })
}
