import type { SpeedTestJob } from './api'
import { percent, rate } from './format'

/**
 * Where every controller speed test is measured from. Printed beside each
 * result and each comparison with the plan: where the controller does not use
 * the network's own internet connection, the comparison is wrong and this line
 * is the only warning the UI can give.
 */
export const SPEED_VANTAGE = 'Measured from the controller host'

/** Where one attempt was measured from, as printed beside it. */
export function vantageOf(provenance: string | null | undefined): string {
  return provenance === 'controller-host' ? SPEED_VANTAGE : `Measured from ${provenance || 'an unrecorded vantage point'}`
}

/** Printed under every comparison with the plan: when it does not hold, nothing else in the UI says so. */
export const SPEED_CAVEAT = 'The plan comparison holds only when the controller host uses the same internet connection as your network.'

/** The Statistics section that lists every retained result; Dashboard links land on it. */
export const SPEED_HISTORY_ANCHOR = 'speed-test-history'

/** A rate the test actually recorded: finite and not negative. */
export function validRate(value: number | null | undefined): value is number {
  return typeof value === 'number' && Number.isFinite(value) && value >= 0
}

/** A plan rate that was set: finite and above zero. */
export function planRate(value: number | null | undefined): value is number {
  return typeof value === 'number' && Number.isFinite(value) && value > 0
}

/** A rate in Mbit/s, as the rest of the UI prints rates. */
export function mbps(value: number): string {
  return rate(value * 1_000_000)
}

/**
 * The measured rate as a percentage of the plan that was in force when the
 * test ran (not the plan in force now), or null when either side is missing.
 */
export function planShare(measured: number | null | undefined, contracted: number | null | undefined): number | null {
  return validRate(measured) && planRate(contracted) ? (measured / contracted) * 100 : null
}

/** "82% of the 500 Mbps plan", or null when the test cannot be compared. */
export function planComparison(measured: number | null | undefined, contracted: number | null | undefined): string | null {
  const share = planShare(measured, contracted)
  return share == null ? null : `${percent(share)} of the ${mbps(contracted as number)} plan`
}

/** The plan rates a job ran under, for one direction. */
export function contractedFor(job: SpeedTestJob, direction: 'download' | 'upload'): number | null | undefined {
  return direction === 'download' ? job.contracted_download_mbps : job.contracted_upload_mbps
}

export function measuredFor(job: SpeedTestJob, direction: 'download' | 'upload'): number | null | undefined {
  return direction === 'download' ? job.download_mbps : job.upload_mbps
}

/**
 * When the attempt ended, as the controller clock read it, in unix
 * milliseconds. The measured finish, not finished_at, which the controller
 * lifts to the creation time when its clock stepped back during the test;
 * the creation time when the attempt never ended.
 */
export function jobTime(job: SpeedTestJob): number {
  return job.measured_finished_at ?? job.finished_at ?? job.created_at
}
