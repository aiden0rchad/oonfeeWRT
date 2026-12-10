import { describe, expect, it } from 'vitest'
import { MAX_PLAN_PERCENT, planComparison, planShare, SPEED_CAVEAT } from './speedtest'

it('explains the short test limitation on fast connections', () => {
  expect(SPEED_CAVEAT).toMatch(/fast connections.*short single-stream test reads low.*lower bound/)
})

// The same cases as TestPlanPercentIsABoundedWholePercentage in
// internal/speedtest: every screen prints the share the below-plan rule compares.
describe('planShare', () => {
  it.each([
    [0, 500, 0],
    [399.95, 500, 79], // 79.99 % is below 80
    [400, 500, 80],
    [500, 500, 100],
    [0.29, 1, 29], // 0.29 × 100 is 28.999… in binary
    [0.57, 1, 57],
    [4999.95, 500, 999],
    [5000, 500, MAX_PLAN_PERCENT],
    [1e9, 0.001, MAX_PLAN_PERCENT],
    [79.9999999995, 100, 79], // a genuine near-miss stays below 80
    [0.7999999999995, 1, 79],
    [1.1, 1.1, 100],
    [0.3, 0.1, 300],
    [333.3, 1000, 33],
  ])('%s of %s is %s%', (measured, contracted, want) => {
    expect(planShare(measured, contracted)).toBe(want)
  })

  it('reads a share exactly at every legal threshold as it, and a hair under it as below', () => {
    for (let threshold = 1; threshold <= 100; threshold++) {
      expect(planShare(threshold, 100)).toBe(threshold)
      // The float just below the threshold: the largest double smaller than it.
      const under = new Float64Array([threshold])
      new BigInt64Array(under.buffer)[0] -= 1n
      expect(planShare(under[0], 100)).toBe(threshold - 1)
    }
  })

  it.each([
    [null, 500], [400, null], [undefined, 500],
    [Number.NaN, 500], [Infinity, 500], [-1, 500],
    [400, 0], [400, -500], [400, Number.NaN], [400, Infinity],
  ])('does not compare %s with %s', (measured, contracted) => {
    expect(planShare(measured, contracted)).toBeNull()
  })

  it('never prints a share above the bound as a number the rule could compare', () => {
    expect(planComparison(399.95, 500)).toMatch(/^79% of the /)
    expect(planComparison(1e6, 500)).toMatch(/^1,000% or more of the /)
  })
})
