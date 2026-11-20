import { describe, expect, it } from 'vitest'
import { bandStrip, occupiedSpan, stripAxis } from './channelPlan'
import type { RadioChannel, RadioView } from './api'

const channel = (band: string, number: number, mhz: number, state: RadioChannel['state'] = 'enabled'): RadioChannel => ({
  band, channel: number, mhz, state, availability: state === 'in-use' ? 'enabled' : state,
  in_use: state === 'in-use', restricted: state === 'restricted', dfs: null, excluded: null, flags: [],
})

const radio = (band: string, current: [number, number] | null, htmode: string, channels: RadioChannel[]): RadioView => ({
  radio_key: 'radio0', band, htmode, current_channel: current?.[0], current_mhz: current?.[1],
  stale: false, interfaces: [], channels, channels_known: channels.length > 0, scan_capability: 'absent', latest_observations: [],
})

describe('occupiedSpan', () => {
  it('places a bonded 5 GHz channel in its aligned block on both sides of the UNII-3 break', () => {
    expect(occupiedSpan('5g', 5180, 'VHT80')).toEqual({ from: 5170, to: 5250, sideUnknown: false }) // 36: 36-48
    expect(occupiedSpan('5g', 5240, 'VHT80')).toEqual({ from: 5170, to: 5250, sideUnknown: false }) // 48: 36-48
    expect(occupiedSpan('5g', 5260, 'VHT80')).toEqual({ from: 5250, to: 5330, sideUnknown: false }) // 52: 52-64
    expect(occupiedSpan('5g', 5500, 'HE160')).toEqual({ from: 5490, to: 5650, sideUnknown: false }) // 100: 100-128
    expect(occupiedSpan('5g', 5745, 'VHT80')).toEqual({ from: 5735, to: 5815, sideUnknown: false }) // 149: 149-161
    expect(occupiedSpan('5g', 5765, 'VHT40')).toEqual({ from: 5735, to: 5775, sideUnknown: false }) // 153: 149/153
  })

  it('takes the 2.4 GHz secondary side from HT40+ or HT40-, and does not guess it from a bare HT40', () => {
    expect(occupiedSpan('2g', 2412, 'HT40+')).toEqual({ from: 2402, to: 2442, sideUnknown: false })
    expect(occupiedSpan('2g', 2462, 'HT40-')).toEqual({ from: 2432, to: 2472, sideUnknown: false }) // 11 with 7 below
    expect(occupiedSpan('2g', 2437, 'HT40')).toEqual({ from: 2427, to: 2447, sideUnknown: true })
    expect(occupiedSpan('2g', 2437, 'HT20')).toEqual({ from: 2427, to: 2447, sideUnknown: false })
  })

  it('places only the primary 20 MHz where the block is not established, as the controller does for a scan', () => {
    // 6 GHz channel 33 lies in both 320 MHz channelisations; 144 has no 160 MHz block.
    expect(occupiedSpan('6g', 6115, 'EHT320')).toEqual({ from: 6105, to: 6125, sideUnknown: true })
    expect(occupiedSpan('5g', 5720, 'VHT160')).toEqual({ from: 5710, to: 5730, sideUnknown: true })
    expect(occupiedSpan('6g', 5955, 'EHT320')).toEqual({ from: 5945, to: 6265, sideUnknown: false })
  })
})

describe('stripAxis', () => {
  it('draws a neighbour whole when it covers a listed channel’s 20 MHz, though its own channel is not listed', () => {
    // Channels 1 and 11; a 20 MHz network on 4 (2417–2437) covers 5 MHz of channel 1, which the score counts.
    const axis = stripAxis('2g', [2412, 2462], [{ home: 2427, from: 2417, to: 2437 }])
    expect(axis.segments[0]).toEqual({ from: 2409.5, to: 2437 })
    // A network covering no listed channel's 20 MHz is left off.
    expect(stripAxis('2g', [2412, 2462], [{ home: 2437, from: 2427, to: 2447 }]).segments[0]).toEqual({ from: 2409.5, to: 2414.5 })
  })

  it('gives the same axis whatever order the spans come in', () => {
    // With only 36 listed, 5180–5220 covers 36's 20 MHz and 5200–5240 does not, in either order.
    const spans = [{ home: 5200, from: 5180, to: 5220 }, { home: 5220, from: 5200, to: 5240 }]
    const forward = stripAxis('5g', [5180], spans)
    expect(stripAxis('5g', [5180], [...spans].reverse())).toEqual(forward)
    expect(forward.segments).toEqual([{ from: 5170, to: 5220 }])
  })
})

describe('bandStrip', () => {
  it('joins distant runs of channels with one empty slot instead of the empty spectrum between them', () => {
    const channels = [
      channel('5g', 36, 5180, 'in-use'), channel('5g', 40, 5200), channel('5g', 44, 5220), channel('5g', 48, 5240),
      channel('5g', 149, 5745), channel('5g', 153, 5765),
    ]
    const strip = bandStrip('5g', [{ name: 'AP radio0', radio: radio('5g', [36, 5180], 'VHT80', channels) }])
    // 36-48 is four slots, 149-153 two, plus one between them.
    expect(strip.slots).toBe(7)
    const left = Object.fromEntries(strip.ticks.map((tick) => [tick.channel, Math.round(tick.left * 7)]))
    expect(left).toEqual({ 36: 0, 40: 1, 44: 2, 48: 3, 149: 5, 153: 6 })
    expect(strip.blocks).toHaveLength(1)
    expect(strip.blocks[0]).toMatchObject({ from: 5170, to: 5250, left: 0 })
    expect(strip.ticks.filter((tick) => tick.covered).map((tick) => tick.channel)).toEqual([36, 40, 44, 48])
  })

  it('strikes a channel only where every radio reporting it restricts it, and keeps a disagreement visible', () => {
    const a = radio('5g', [36, 5180], 'HT20', [channel('5g', 36, 5180, 'in-use'), channel('5g', 52, 5260, 'restricted'), channel('5g', 56, 5280, 'restricted')])
    const b = radio('5g', [36, 5180], 'HT20', [channel('5g', 36, 5180, 'in-use'), channel('5g', 52, 5260, 'restricted'), channel('5g', 56, 5280)])
    const strip = bandStrip('5g', [{ name: 'A radio0', radio: a }, { name: 'B radio0', radio: b }])
    const state = Object.fromEntries(strip.ticks.map((tick) => [tick.channel, tick.state]))
    expect(state).toEqual({ 36: 'in-use', 52: 'restricted', 56: 'mixed' })
    expect(strip.blocks).toEqual([expect.objectContaining({ channel: 36, users: ['A radio0', 'B radio0'] })])
  })

  it('draws the observed current channel of a radio whose channel list is not reported', () => {
    const strip = bandStrip('2g', [{ name: 'AP radio1', radio: radio('2g', [6, 2437], 'HT20', []) }])
    expect(strip.ticks).toEqual([expect.objectContaining({ channel: 6, state: 'in-use' })])
    expect(strip.blocks).toHaveLength(1)
  })

  it('covers the 2.4 GHz slots inside a 20 MHz channel and leaves none half on the fill', () => {
    const channels = Array.from({ length: 11 }, (_, index) => channel('2g', index + 1, 2412 + 5 * index, index === 5 ? 'in-use' : 'enabled'))
    const strip = bandStrip('2g', [{ name: 'AP radio1', radio: radio('2g', [6, 2437], 'HT20', channels) }])
    expect(strip.ticks.filter((tick) => tick.covered).map((tick) => tick.channel)).toEqual([5, 6, 7])
    const [block] = strip.blocks
    expect(block).toMatchObject({ from: 2427, to: 2447 })
    // Real coordinates: 20 MHz is four 5 MHz slots, starting 17.5 MHz into the strip.
    expect(block.left * strip.slots).toBeCloseTo(3.5)
    expect(block.width * strip.slots).toBeCloseTo(4)
  })

  it('starts a new run when a gap is not a whole number of channel spacings (144 and 149)', () => {
    const channels = [channel('5g', 140, 5700), channel('5g', 144, 5720), channel('5g', 149, 5745, 'in-use'), channel('5g', 153, 5765)]
    const strip = bandStrip('5g', [{ name: 'AP radio0', radio: radio('5g', [149, 5745], 'VHT20', channels) }])
    // 140-144 is two slots, 149-153 two, one empty slot between.
    expect(strip.slots).toBe(5)
    const left = Object.fromEntries(strip.ticks.map((tick) => [tick.channel, Math.round(tick.left * 5)]))
    expect(left).toEqual({ 140: 0, 144: 1, 149: 3, 153: 4 })
    // 149 at 20 MHz fills exactly its own slot.
    expect(strip.blocks[0].left * 5).toBeCloseTo(3)
    expect(strip.blocks[0].width * 5).toBeCloseTo(1)
    expect(strip.ticks.filter((tick) => tick.covered).map((tick) => tick.channel)).toEqual([149])
  })

  it('keeps a 165 block at 20 MHz inside the strip edge', () => {
    const channels = [channel('5g', 157, 5785), channel('5g', 161, 5805), channel('5g', 165, 5825, 'in-use')]
    const strip = bandStrip('5g', [{ name: 'AP radio0', radio: radio('5g', [165, 5825], 'VHT20', channels) }])
    const [block] = strip.blocks
    expect(block.left + block.width).toBeCloseTo(1)
    expect(block.width * strip.slots).toBeCloseTo(1)
  })

  it('draws the whole occupied span at a run edge and labels the real MHz range', () => {
    // Channel 1 at 20 MHz with 1-11 reported: 2402-2422 MHz, not the 12.5 MHz inside the strip.
    const channels = Array.from({ length: 11 }, (_, index) => channel('2g', index + 1, 2412 + 5 * index, index === 0 ? 'in-use' : 'enabled'))
    const one = bandStrip('2g', [{ name: 'AP radio1', radio: radio('2g', [1, 2412], 'HT20', channels) }])
    expect(one.blocks[0]).toMatchObject({ from: 2402, to: 2422 })
    expect(one.blocks[0].width * one.slots).toBeCloseTo(4)
    expect(one.blocks[0].left).toBeCloseTo(0)
    // Channel 11 at 20 MHz: 2452-2472 MHz, and the block ends at the strip's right edge.
    const eleven = bandStrip('2g', [{ name: 'AP radio1', radio: radio('2g', [11, 2462], 'HT20', channels.map((c) => ({ ...c, state: c.channel === 11 ? 'in-use' : 'enabled' }))) }])
    expect(eleven.blocks[0]).toMatchObject({ from: 2452, to: 2472 })
    expect(eleven.blocks[0].left + eleven.blocks[0].width).toBeCloseTo(1)
    // A bare HT40 with only its own channel known still draws its primary 20 MHz.
    const bare = bandStrip('2g', [{ name: 'AP radio1', radio: radio('2g', [6, 2437], 'HT40', []) }])
    expect(bare.blocks[0]).toMatchObject({ from: 2427, to: 2447, sideUnknown: true })
    expect(bare.blocks[0].width).toBeCloseTo(1) // the whole strip: 20 MHz
    // An 80 MHz block on a lone channel 149 spans 5735-5815.
    const wide = bandStrip('5g', [{ name: 'AP radio0', radio: radio('5g', [149, 5745], 'VHT80', []) }])
    expect(wide.blocks[0]).toMatchObject({ from: 5735, to: 5815 })
    expect(wide.blocks[0].left + wide.blocks[0].width).toBeCloseTo(1)
  })

  it('marks the numerals the fill edge cuts, and only those', () => {
    const channels = Array.from({ length: 11 }, (_, index) => channel('2g', index + 1, 2412 + 5 * index, index === 5 ? 'in-use' : 'enabled'))
    const strip = bandStrip('2g', [{ name: 'AP radio1', radio: radio('2g', [6, 2437], 'HT20', channels) }])
    expect(strip.ticks.filter((tick) => tick.edge).map((tick) => tick.channel)).toEqual([4, 8])
  })

  it('merges every run a wide block touches or contains (6 GHz channel 1 at EHT320)', () => {
    const channels = [1, 17, 33, 49, 65].map((number) => channel('6g', number, 5955 + (number - 1) * 5, number === 1 ? 'in-use' : 'enabled'))
    const strip = bandStrip('6g', [{ name: 'AP radio2', radio: radio('6g', [1, 5955], 'EHT320', channels) }])
    expect(strip.slots).toBeCloseTo(17)
    const left = Object.fromEntries(strip.ticks.map((tick) => [tick.channel, tick.left * strip.slots]))
    expect(left[65] - left[49]).toBeCloseTo(4)
    expect(strip.blocks[0].left).toBeCloseTo(0)
    expect(strip.blocks[0].width).toBeCloseTo(320 / 340) // 5945-6265 of the 5945-6285 strip
  })
})
