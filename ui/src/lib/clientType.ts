import type { ClientKind, InferredType } from './api'

/**
 * Words for the controller's inferred client type. Every phrase here reads as
 * a guess: a kind is only ever printed as "Likely …" beside the evidence it came
 * from, and "unknown" is printed as unknown with its reason, never as a guess.
 */
const KIND_NAME: Record<ClientKind, string> = {
  phone: 'phone',
  tablet: 'tablet',
  computer: 'computer',
  tv: 'TV or streamer',
  speaker: 'speaker',
  printer: 'printer',
  camera: 'camera',
  console: 'game console',
  smart_home: 'smart-home device',
}

/** A kind as a filter option and chip: "Likely phone", as beside a client. */
export function typeOption(value: string): string {
  if (value === 'unknown') return 'Unknown'
  return value in KIND_NAME ? likely(value as ClientKind) : value
}

/** "Likely phone": the only way a kind is printed. */
export function likely(kind: ClientKind): string {
  return `Likely ${KIND_NAME[kind]}`
}

/** The evidence in two words, for the table cell. */
export function evidenceShort(t: InferredType): string {
  return t.evidence === 'hostname_rule' ? 'by name' : 'by vendor'
}

/** Ends a sentence once: IEEE organisation names often end in "Inc." already. */
const stop = (text: string) => text.endsWith('.') ? text : `${text}.`

const nameSetAside = (t: InferredType | undefined) => t?.name_ignored ? `The name was not used: ${t.name_ignored}.` : ''

/** The evidence in full, with the one limit of that source, for the panel and the cell's explanation. */
export function evidenceSentence(t: InferredType): string {
  const vendor = t.oui && t.vendor ? `the MAC prefix ${t.oui} is registered to ${t.vendor}` : ''
  if (t.evidence === 'hostname_rule') {
    const agrees = vendor ? ` Also, ${vendor}, which agrees.` : ''
    return `A guess from a hostname rule: ${stop(t.rule ?? 'a hostname rule matched')}${agrees} Anyone can give a device any name.`
  }
  return [
    `A guess from the OUI vendor: ${stop(vendor || 'the MAC prefix is in the vendor table')}`,
    t.vendor_note ? stop(t.vendor_note) : '',
    nameSetAside(t),
    'A vendor can make more than one kind of device, and its parts can sit in other products.',
  ].filter(Boolean).join(' ')
}

/** Why there is no guess. `undefined` is a controller from before inferred types existed. */
export function whyUnknownType(t: InferredType | undefined): string {
  if (t?.unknown_reason === 'conflict') {
    const byName = t.rule_kind ? KIND_NAME[t.rule_kind] : 'one kind'
    const byVendor = t.vendor_kind ? KIND_NAME[t.vendor_kind] : 'another'
    return `The name and the vendor suggest different kinds, so no guess is made. The name suggests a ${byName} (${t.rule}); `
      + `the MAC prefix ${t.oui} is registered to ${t.vendor}, which suggests a ${byVendor}.`
  }
  const name = nameSetAside(t) || 'No hostname rule matched.'
  switch (t?.unknown_reason) {
    case 'locally_administered':
      return `${name} The vendor was not looked up: this MAC is locally administered, as randomised private addresses are, so its first bytes do not name a vendor.`
    case 'no_match':
      return `${name} The MAC prefix is not in the small curated vendor table.`
    case 'unreadable_mac':
      return `${name} The address is not a MAC address a vendor can be read from.`
  }
  return 'This controller does not report an inferred type.'
}
