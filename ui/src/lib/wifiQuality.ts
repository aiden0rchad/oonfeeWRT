import type { WiFiQuality, WiFiQualityInput, WiFiQualityRadio } from './api'
import { bandName, decimal, percent } from './format'

const plural = (n: number, singular: string, many = `${singular}s`) => `${decimal(n)} ${n === 1 ? singular : many}`

/** A score as a whole number out of 100. */
export const qualityScore = (score: number) => decimal(Math.max(0, Math.min(100, score)))

/**
 * How many clients a reading rests on: "2 of 3 clients measured". Both counts are distinct clients in the same
 * five-minute bucket, so the first never exceeds the second; with no count of the second, only the first is given.
 */
export function coverageText(covered: number, associated: number | null): string {
  if (associated == null) return `${plural(covered, 'client')} measured, total not known`
  if (associated === 0) return 'No client placed here'
  return `${decimal(covered)} of ${plural(associated, 'client')} measured`
}

/** The access point's coverage, with the clients that had a reading but could not be placed on one radio. */
export function apCoverage(quality: WiFiQuality): string {
  const base = coverageText(quality.clients_covered, quality.clients_associated)
  return quality.clients_unattributed > 0 ? `${base}, ${decimal(quality.clients_unattributed)} not placed on a radio` : base
}

/** "5 GHz (radio0)", the words the controller's reasons use, or the key alone when the band is not established. */
export function radioLabel(radio: WiFiQualityRadio): string {
  const band = bandName(radio.band)
  return band ? `${band} (${radio.radio_key})` : radio.radio_key
}

const INPUT_NAMES: Record<WiFiQualityInput, string> = {
  client_experience: 'client experience',
  utilization: 'utilisation',
  retry: 'retry rate',
}

/** One component, its value or "not recorded"; the three are always listed, so a score never stands without them. */
export function radioComponents(radio: WiFiQualityRadio): { label: string; value: string | null }[] {
  return [
    { label: 'Client experience', value: radio.client_experience == null ? null : qualityScore(radio.client_experience) },
    { label: 'Utilisation', value: radio.utilization_pct == null ? null : percent(radio.utilization_pct) },
    { label: 'Retries', value: radio.retry_pct == null ? null : percent(radio.retry_pct, 1) },
  ]
}

/** Why an unscored radio has no score, for the dash's text alternative. */
export function radioUnknownWhy(radio: WiFiQualityRadio): string {
  return radio.missing.length > 0
    ? `no ${radio.missing.map((input) => INPUT_NAMES[input]).join(', ')}`
    : radio.reason || 'not scored'
}

/** The words for a radio left out of its access point's reading. */
export function radioLeftOutText(radio: WiFiQualityRadio): string | null {
  switch (radio.state) {
    case 'no_clients': return 'No clients, left out'
    case 'off': return 'Off, left out'
    default: return null
  }
}
