import { describe, expect, it } from 'vitest'
import { evidenceStale, REFRESH_MS } from './dashboardEvidence'

describe('evidenceStale', () => {
  const now = 1_800_000_000_000
  const bucket = 300_000
  const limit = 2 * REFRESH_MS + bucket

  it('allows twice the refresh interval plus one bucket, and warns beyond it', () => {
    expect(evidenceStale(now - 90_000, bucket, now)).toBe(false)
    expect(evidenceStale(now - limit, bucket, now)).toBe(false)
    expect(evidenceStale(now - limit - 1, bucket, now)).toBe(true)
    expect(evidenceStale(now - 700_000, bucket, now)).toBe(true)
  })

  it('without a bucket length, twice the refresh interval alone is the limit', () => {
    expect(evidenceStale(now - 2 * REFRESH_MS, 0, now)).toBe(false)
    expect(evidenceStale(now - 2 * REFRESH_MS - 1, undefined, now)).toBe(true)
  })

  it('does not call evidence of unknown time stale', () => {
    expect(evidenceStale(null, bucket, now)).toBe(false)
    expect(evidenceStale(Number.NaN, bucket, now)).toBe(false)
  })
})
