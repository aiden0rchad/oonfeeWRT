import { render } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type uPlot from 'uplot'
import { TimeChart, yRange } from './Chart'
import { axisTimes } from '../lib/format'

const drawn = vi.hoisted(() => ({ options: null as uPlot.Options | null, data: null as uPlot.AlignedData | null }))
vi.mock('uplot', () => ({
  default: class {
    constructor(options: uPlot.Options, data: uPlot.AlignedData) {
      drawn.options = options
      drawn.data = data
    }
    setSize() {}
    destroy() {}
  },
}))

function draw(values: Array<number | null>) {
  render(<TimeChart
    label="Traffic"
    colour="#3366aa"
    window={[0, 300 * values.length]}
    format={String}
    points={values.map((avg, index) => ({ ts: index * 300, avg, min: avg, max: avg, cnt: avg == null ? 0 : 1 }))}
  />)
  return drawn.options!
}

describe('TimeChart presentation', () => {
  beforeEach(() => { drawn.options = null; drawn.data = null })

  it('draws connected observations as a line, even when few samples fill a small part of the window', () => {
    const values = [...Array<number | null>(270).fill(null), ...Array.from({ length: 17 }, (_, i) => i)]
    const options = draw(values)
    expect(options.series[3].points).toMatchObject({ show: false, filter: null })
    expect(options.series[3].spanGaps).toBe(false)
    expect(drawn.data?.[3]).toEqual(values)
    expect(options.axes?.[0].grid?.show).toBe(false)
    expect(options.cursor).toMatchObject({ points: { size: 5 } })
  })

  it('keeps isolated samples visible without adding markers to connected runs', () => {
    const options = draw([2, null, 3, 4, null, 0])
    expect(options.series[3].points).toMatchObject({ show: false, filter: [0, 5], fill: '#3366aa' })
    expect(drawn.data?.[3]).toEqual([2, null, 3, 4, null, 0])
  })

  it('preserves a lone measured zero and its min/max band', () => {
    const options = draw([null, 0, null])
    expect(options.series[3].points?.filter).toEqual([1])
    expect(options.bands).toEqual([{ series: [1, 2], fill: expect.stringMatching(/^rgba\(51, 102, 170, /) }])
    expect(drawn.data?.[1]).toEqual([null, 0, null])
    expect(drawn.data?.[2]).toEqual([null, 0, null])
  })

  it('sizes the Y gutter from formatted tick widths without changing data or scales', () => {
    const options = draw([200_000, 210_000])
    const size = options.axes?.[1].size
    if (typeof size !== 'function') throw new Error('Y axis must size itself from its labels')
    const ctx = {
      font: '22px unrelated-canvas-font', save: vi.fn(), restore: vi.fn(),
      measureText: vi.fn((value: string) => ({ width: value === '200 kB/s' ? 94.2 : 20 })),
    }
    const plot = { ctx } as unknown as uPlot
    expect(size(plot, null as unknown as string[], 1, 0)).toBe(58)
    expect(size(plot, ['0 B/s', '200 kB/s'], 1, 1)).toBe(114)
    expect(ctx.font).toBe('12px ui-sans-serif, system-ui, sans-serif')
    expect(ctx.save).toHaveBeenCalledOnce()
    expect(ctx.restore).toHaveBeenCalledOnce()
    expect(size(plot, ['0 B/s'], 1, 2)).toBe(58)
    expect(options.axes?.[1]).toMatchObject({ gap: 5, ticks: { size: 10 } })
    expect(options.scales?.y).toEqual({})
    expect(drawn.data?.[3]).toEqual([200_000, 210_000])
  })

  it('sizes the right gutter from the label drawn at the right edge, not from the window end', () => {
    const options = draw([1, 2])
    const pad = options.padding?.[1]
    const values = options.axes?.[0].values
    if (typeof pad !== 'function' || typeof values !== 'function') throw new Error('the right gutter must size itself from the x labels')
    const ctx = { font: '', save: vi.fn(), restore: vi.fn(), measureText: vi.fn((line: string) => ({ width: line.length * 7 })) }
    const plot = { ctx, valToPos: (v: number) => v / 100 } as unknown as uPlot
    const sides = [true, true, true, true] as uPlot.SidesWithAxes
    // Before any labels: the window end's own label stands in (its date is the wider line).
    const edge = axisTimes([600])[0].split('\n')
    expect(pad(plot, 1, sides, 0)).toBe(Math.ceil(Math.max(...edge.map((line) => line.length)) * 7 / 2) + 2)
    // A multi-day axis whose rightmost tick falls in an earlier year carries the year: wider than the window end's.
    const last = new Date(new Date().getFullYear() - 1, 11, 31).getTime() / 1000
    const labels = values(plot, [last - 86_400, last], 0, 0, 0) as string[]
    expect(labels.at(-1)).toBe(`31 Dec ${new Date().getFullYear() - 1}`)
    expect(pad(plot, 1, sides, 1)).toBe(Math.ceil(labels.at(-1)!.length * 7 / 2) + 2)
    expect(ctx.font).toBe('12px ui-sans-serif, system-ui, sans-serif')
  })

  it('leaves off a time label that would run into the one before it, keeping the day on the next one drawn', () => {
    const options = draw([1, 2])
    const values = options.axes?.[0].values
    if (typeof values !== 'function') throw new Error('the x labels must be computed')
    const ctx = { font: '', save: vi.fn(), restore: vi.fn(), measureText: vi.fn((line: string) => ({ width: line.length * 7 })) }
    // A week of daily ticks 53 px apart, in past years: each "28 Dec 2024" is 77 px wide.
    const year = new Date().getFullYear() - 2
    const ticks = Array.from({ length: 7 }, (_, i) => new Date(year, 11, 26 + i).getTime() / 1000)
    const plot = { ctx, valToPos: (v: number) => (v - ticks[0]) / 86_400 * 53 } as unknown as uPlot
    const labels = values(plot, ticks, 0, 0, 0) as string[]
    expect(labels).toEqual([`26 Dec ${year}`, '', `28 Dec ${year}`, '', `30 Dec ${year}`, '', `1 Jan ${year + 1}`])
    // Hourly ticks crossing midnight: the skipped midnight tick does not take the new day with it.
    const day = new Date(year, 11, 31, 22).getTime() / 1000
    const hours = Array.from({ length: 4 }, (_, i) => day + i * 3600)
    const tight = { ctx, valToPos: (v: number) => (v - day) / 3600 * 45 } as unknown as uPlot
    expect(values(tight, hours, 0, 0, 0)).toEqual([`22:00\n31 Dec ${year}`, '', `00:00\n1 Jan ${year + 1}`, ''])
  })
})

describe('yRange', () => {
  it('starts a rate or loss axis at zero however high the readings sit, and keeps a share under its ceiling', () => {
    expect(yRange(40_000_000, 41_000_000, { floor: 'zero' })[0]).toBe(0)
    expect(yRange(0, 0, { floor: 'zero' })).toEqual([0, 1])
    expect(yRange(60, 98, { floor: 'zero', ceiling: 100 })).toEqual([0, 100])
    expect(yRange(0.1, 0.4, { floor: 'zero', minSpan: 1, ceiling: 100 })).toEqual([0, 1.1])
  })

  it('lets a latency axis start above zero only when that buys real room', () => {
    const [low, high] = yRange(30, 34, { floor: 'break' })
    expect(low).toBeGreaterThan(0)
    expect(low).toBeLessThan(30)
    expect(high).toBeGreaterThan(34)
    expect(yRange(2, 40, { floor: 'break' })[0]).toBe(0)
    expect(yRange(0, 5, { floor: 'break' })[0]).toBe(0)
  })

  it('keeps a series below zero on the axis, whether it stays below or crosses zero', () => {
    const [low, high] = yRange(-10, -5, { floor: 'break', minSpan: 2 })
    expect(low).toBeLessThan(-10)
    expect(high).toBeGreaterThan(-5)
    expect(high).toBeLessThan(0)
    const [crossLow, crossHigh] = yRange(-3, 12, { floor: 'break', minSpan: 2 })
    expect(crossLow).toBeLessThan(-3)
    expect(crossHigh).toBeGreaterThan(12)
  })
})
