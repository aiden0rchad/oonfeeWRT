import { describe, expect, it } from 'vitest'
import { axisCeiling, observedRuns, reachCells, seriesPaths, slotTimes, slotValues } from './dashboardSeries'
import { metric } from './dashboardTestData'

const bucket = 300_000
const points = (values: Array<number | null>, from = 0) => values.map((value, index) => ({ ts: from + index * bucket, value }))

describe('axisCeiling', () => {
  it('is finite and zero-based for empty and flat ranges', () => {
    expect(axisCeiling(0)).toBe(1)
    expect(axisCeiling(Number.NaN)).toBe(1)
    expect(axisCeiling(-5)).toBe(1)
  })

  it('rounds up to a readable value above the peak', () => {
    expect(axisCeiling(30)).toBe(40)
    expect(axisCeiling(412)).toBe(500)
    expect(axisCeiling(170_000_000)).toBe(200_000_000)
  })
})

describe('slotTimes and slotValues', () => {
  it('covers the whole window, so an interval with no sample is a hole and not a shorter chart', () => {
    const reachable = metric({ points: [{ ts: 0, value: 1 }, { ts: 3 * bucket, value: 1 }] })
    const times = slotTimes({ from: 0, to: 6 * bucket, bucket_ms: bucket }, [reachable])
    expect(times).toEqual([0, 1, 2, 3, 4, 5].map((index) => index * bucket))
    expect(slotValues(times, reachable, bucket)).toEqual([1, null, null, 1, null, null])
  })

  it('keeps a sample stamped at the end of the window', () => {
    const series = metric({ points: points([1, 2, 3]) })
    const times = slotTimes({ from: 0, to: 2 * bucket, bucket_ms: bucket }, [series])
    expect(times).toHaveLength(3)
    expect(slotValues(times, series, bucket)).toEqual([1, 2, 3])
  })

  it('uses the samples’ own timestamps when the payload has no usable window', () => {
    const down = metric({ points: [{ ts: 100, value: 4 }, { ts: 900, value: null }] })
    const up = metric({ points: [{ ts: 500, value: 2 }] })
    const times = slotTimes({ from: 0, to: 0, bucket_ms: bucket }, [down, up])
    expect(times).toEqual([100, 500, 900])
    expect(slotValues(times, down)).toEqual([4, null, null])
    expect(slotValues(times, up)).toEqual([null, 2, null])
  })

  it('rejects invalid samples instead of drawing them: negative, not finite, or a loss above 100%', () => {
    const loss = metric({ kind: 'site_wan_loss_pct', points: points([0, null, -1, 101, Number.NaN, 2.5]) })
    const times = slotTimes({ from: 0, to: 6 * bucket, bucket_ms: bucket }, [loss])
    expect(slotValues(times, loss, bucket)).toEqual([0, null, null, null, null, 2.5])
  })
})

/** The vertices a path draws, read command by command: geometry, not the text it was serialised as. */
function vertices(path: string): Array<{ x: number; y: number }> {
  const out: Array<{ x: number; y: number }> = []
  let x = 0
  let y = 0
  for (const [, command, args] of path.matchAll(/([MLHVZ])([^MLHVZ]*)/g)) {
    const numbers = args.trim().split(/\s+/).filter(Boolean).map(Number)
    if (command === 'M' || command === 'L') [x, y] = numbers
    else if (command === 'H') x = numbers[0]
    else if (command === 'V') y = numbers[0]
    else continue
    out.push({ x, y })
  }
  return out
}

describe('seriesPaths', () => {
  const box = { width: 240, top: 2, base: 30 }
  const values = [1000, null, 2000, 0, null, null]
  const slot = box.width / values.length

  it('draws one separate segment per run of observed values, and nothing inside an unobserved interval', () => {
    expect(observedRuns(values)).toEqual([[0, 0], [2, 3]])
    const { lines, areas } = seriesPaths(values, 2500, box)
    expect(lines).toHaveLength(2)
    expect(areas).toHaveLength(2)
    const spans = [[0, 0], [2, 3]]
    for (const group of [lines, areas]) {
      group.forEach((path, run) => {
        const [first, last] = spans[run]
        for (const vertex of vertices(path)) {
          expect(vertex.x).toBeGreaterThanOrEqual(first * slot)
          expect(vertex.x).toBeLessThanOrEqual((last + 1) * slot)
        }
      })
    }
  })

  it('draws a lone sample across its own interval and an observed zero on the baseline', () => {
    const { lines } = seriesPaths(values, 2500, box)
    const lone = vertices(lines[0])
    expect(lone.map((vertex) => vertex.x)).toEqual([0, slot])
    expect(lone[0].y).toBe(lone[1].y)
    expect(lone[0].y).toBeLessThan(box.base)
    expect(lone[0].y).toBeGreaterThan(box.top)
    const run = vertices(lines[1])
    expect(run).toHaveLength(2)
    expect(run[0].y).toBeLessThan(lone[0].y)
    expect(run[1]).toEqual({ x: 3.5 * slot, y: box.base })
  })

  it('draws nothing at all when no sample was observed', () => {
    expect(seriesPaths([null, null], 1, box)).toEqual({ lines: [], areas: [] })
    expect(seriesPaths([], 1, box)).toEqual({ lines: [], areas: [] })
  })
})

describe('reachCells', () => {
  it('tells a reply, no reply and no measurement apart', () => {
    expect(reachCells([1, 0, null, 0.4])).toEqual(['reply', 'no-reply', 'none', 'reply'])
  })
})
