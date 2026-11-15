/** How often the dashboard, the device list and the alert rules are fetched. */
export const REFRESH_MS = 30_000

/**
 * Whether a section's evidence is stale: its newest `as_of` (epoch ms) is older
 * than twice the dashboard refresh interval plus one bucket.
 *
 * The bucket is an allowance, not slack: a rollup's `as_of` is the end of its
 * bucket and the newest bucket only closes every `bucketMs` (5 minutes), so
 * perfectly healthy evidence is already up to one bucket old when it arrives.
 * Two refresh intervals on top mean one missed refresh is not yet a warning.
 * The same rule serves Internet and Access points; an unknown `as_of` is not
 * "stale" but unknown, which the caller says in words.
 */
export function evidenceStale(asOf: number | null | undefined, bucketMs: number | null | undefined, now: number): boolean {
  if (typeof asOf !== 'number' || !Number.isFinite(asOf)) return false
  const bucket = typeof bucketMs === 'number' && Number.isFinite(bucketMs) && bucketMs > 0 ? bucketMs : 0
  return now - asOf > 2 * REFRESH_MS + bucket
}
