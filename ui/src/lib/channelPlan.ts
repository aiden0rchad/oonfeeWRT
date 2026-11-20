import type { ChannelPlanState, RadioChannel, RadioView } from './api'
import bondedBlocks from './bondedBlocks.json'

/** A channel's state across the radios of one band. `mixed`: restricted on some of the radios that report it, not all. */
export type TickState = ChannelPlanState | 'mixed'

export interface StripTick {
  channel: number
  mhz: number
  state: TickState
  /** Inside the MHz span of a channel in use (its own or a bonded neighbour's). */
  covered: boolean
  /** Not inside a channel in use, but its slot is cut by the fill's edge: its numeral needs a neutral backing. */
  edge: boolean
  /** Left edge and width as a share of the strip, 0..1. */
  left: number
  width: number
}

export interface StripBlock {
  /** Who uses it: one entry per radio whose current channel is drawn here. */
  users: string[]
  channel: number
  /** Channel width in MHz, or null when the radio does not report it. */
  widthMHz: number | null
  /** The occupied span in MHz, as it is (never clipped). `left` and `width` draw it at its real MHz position. */
  from: number
  to: number
  /** A bonded channel whose placement is not established (a bare 2.4 GHz "HT40", or a 5/6 GHz width no single
   *  standard block holds on that primary): only the primary 20 MHz is drawn. */
  sideUnknown: boolean
  left: number
  width: number
}

export interface BandStrip {
  band: string
  ticks: StripTick[]
  blocks: StripBlock[]
  /** The strip's length in channel slots, gaps included; the screen turns it into a minimum and maximum width. */
  slots: number
}

export interface StripRadio {
  /** "Workspace access point radio0": names the radio in the block's label. */
  name: string
  radio: RadioView
}

/** Channel centres are 5 MHz apart on 2.4 GHz and 20 MHz apart on 5 and 6 GHz. */
const spacingOf = (band: string) => band === '2g' ? 5 : 20

/** A run of reported channels further apart than this starts a new segment, joined by one empty slot instead of the empty spectrum. */
const breakOf = (band: string) => band === '2g' ? 15 : 60

/** The width in MHz that an OpenWrt htmode names ("HT20", "VHT80", "HE160", "EHT320"); NOHT is 20. */
export function htmodeWidth(htmode?: string): number | null {
  if (!htmode) return null
  if (/^NOHT$/i.test(htmode)) return 20
  const match = /(\d+)/.exec(htmode)
  return match ? Number(match[1]) : null
}

/** The bonded blocks of 5 and 6 GHz as [lowest MHz, width], written from the controller's own table (internal/radio). */
const BONDED_BLOCKS: Record<string, number[][]> = { '5g': bondedBlocks['5g'], '6g': bondedBlocks['6g'] }

/**
 * The MHz span of a channel in use, placed by the same rule the controller places a scanned network by. On 5 and
 * 6 GHz a bonded channel is the standard block that holds the primary as one of its 20 MHz channels, when exactly
 * one does. On 2.4 GHz a 40 MHz channel lies above or below the primary as "HT40+" or "HT40-" say. Where the
 * placement is not established (a bare "HT40", a 6 GHz 320 MHz primary inside both channelisations, a width no block
 * allows there), only the primary 20 MHz is placed and `sideUnknown` says so.
 */
export function occupiedSpan(band: string, mhz: number, htmode?: string): { from: number; to: number; sideUnknown: boolean } {
  const width = Math.min(320, htmodeWidth(htmode) ?? 20)
  const primary = { from: mhz - 10, to: mhz + 10 }
  if (width <= 20) return { ...primary, sideUnknown: false }
  if (band === '2g') {
    if (htmode?.endsWith('+')) return { from: mhz - 10, to: mhz + 30, sideUnknown: false }
    if (htmode?.endsWith('-')) return { from: mhz - 30, to: mhz + 10, sideUnknown: false }
    return { ...primary, sideUnknown: true }
  }
  const holding = (BONDED_BLOCKS[band] ?? []).filter(([from, size]) => size === width && mhz > from && mhz < from + size && (mhz - from) % 20 === 10)
  if (holding.length !== 1) return { ...primary, sideUnknown: true }
  const [from, size] = holding[0]
  return { from, to: from + size, sideUnknown: false }
}

/** Whether a span covers any of these channels' 20 MHz, the interval the controller scores a channel on. */
export const overlapsChannels = (centres: number[], from: number, to: number) =>
  centres.some((mhz) => Math.min(mhz + 10, to) > Math.max(mhz - 10, from))

function combine(states: ChannelPlanState[]): TickState {
  if (states.includes('in-use')) return 'in-use'
  const restricted = states.filter((state) => state === 'restricted').length
  if (restricted === states.length) return 'restricted'
  if (restricted > 0) return 'mixed'
  if (states.every((state) => state === 'unknown')) return 'unknown'
  return 'enabled'
}

/** A channel slot on a strip: never narrower than its widest label needs (three-digit channels need more room per
 *  slot than two-digit ones), never so wide that the strip reads as empty. */
export const SLOT_MAX = 44
export const slotMin = (channels: number[]) => channels.some((channel) => channel >= 100) ? 27 : 20

/** A band's horizontal axis: runs of reported channels, linear in MHz inside a run, one empty slot between runs. */
export interface StripAxis {
  segments: Array<{ from: number; to: number }>
  offsets: number[]
  /** Total MHz drawn, gaps included. */
  length: number
  spacing: number
}

/**
 * The axis for these channel centres. A span that covers one of the channels' 20 MHz (the interval the controller
 * scores a channel on) is drawn whole: the run that holds its `home` frequency, or failing that the run of the first
 * channel it covers, reaches as far as the span does. Runs are chosen before any is extended, so the result does not
 * depend on the order of the spans; runs that then touch are one run. Other spans are left off the axis.
 */
export function stripAxis(band: string, centres: number[], spans: Array<{ home: number; from: number; to: number }> = []): StripAxis {
  const spacing = spacingOf(band)
  const sorted = [...centres].sort((a, b) => a - b)
  // Segments in MHz, each from half a channel below its first centre to half a channel above its last.
  const segments: Array<{ from: number; to: number }> = []
  for (const mhz of sorted) {
    const last = segments.at(-1)
    const gap = last ? mhz - (last.to - spacing / 2) : 0
    if (last && gap <= breakOf(band) && gap % spacing === 0) last.to = mhz + spacing / 2
    else segments.push({ from: mhz - spacing / 2, to: mhz + spacing / 2 })
  }
  const holds = (segment: { from: number; to: number }, mhz: number) => mhz >= segment.from && mhz <= segment.to
  const reach = spans.flatMap((span) => {
    const first = sorted.find((mhz) => overlapsChannels([mhz], span.from, span.to))
    if (first == null) return []
    const home = segments.find((segment) => holds(segment, span.home)) ?? segments.find((segment) => holds(segment, first))
    return home ? [{ home, span }] : []
  })
  for (const { home, span } of reach) {
    home.from = Math.min(home.from, span.from)
    home.to = Math.max(home.to, span.to)
  }
  // Extended runs that now touch or overlap are one run.
  segments.sort((a, b) => a.from - b.from)
  const merged: Array<{ from: number; to: number }> = []
  for (const segment of segments) {
    const last = merged.at(-1)
    if (last && segment.from <= last.to) last.to = Math.max(last.to, segment.to)
    else merged.push({ ...segment })
  }
  const offsets: number[] = []
  let length = 0
  merged.forEach((segment, index) => {
    if (index > 0) length += spacing
    offsets.push(length)
    length += segment.to - segment.from
  })
  return { segments: merged, offsets, length, spacing }
}

/** The index of the run that holds this frequency, or -1. */
export const axisSegment = (axis: StripAxis, mhz: number) =>
  axis.segments.findIndex((segment) => mhz >= segment.from && mhz <= segment.to)

/** A frequency's position along the axis, 0..1, measured inside run `index`. */
export const axisAt = (axis: StripAxis, mhz: number, index: number) =>
  (axis.offsets[index] + mhz - axis.segments[index].from) / axis.length

/**
 * One strip for the radios of one band. Ticks are the channels any of them reports (and each radio's current
 * channel, which is observed even when the list is not); positions are linear in MHz inside a segment, with one
 * empty slot between segments.
 */
export function bandStrip(band: string, radios: StripRadio[]): BandStrip {
  const spacing = spacingOf(band)
  const byChannel = new Map<number, { mhz: number; states: ChannelPlanState[] }>()
  const add = (channel: number, mhz: number, state: ChannelPlanState) => {
    const entry = byChannel.get(channel) ?? { mhz, states: [] }
    entry.states.push(state)
    byChannel.set(channel, entry)
  }
  for (const { radio } of radios) {
    if (radio.channels_known) radio.channels.forEach((channel: RadioChannel) => add(channel.channel, channel.mhz, channel.state))
    const current = currentOf(radio)
    if (current && !(radio.channels_known && radio.channels.some((channel) => channel.channel === current.channel))) {
      add(current.channel, current.mhz, 'in-use')
    }
  }
  const sorted = [...byChannel.entries()].map(([channel, entry]) => ({ channel, ...entry })).sort((a, b) => a.mhz - b.mhz)
  if (sorted.length === 0) return { band, ticks: [], blocks: [], slots: 0 }

  // A run reaches as far as the bandwidth in use does, so no fill is cut short at the run's edge.
  const axis = stripAxis(band, sorted.map(({ mhz }) => mhz), radios.flatMap(({ radio }) => {
    const current = currentOf(radio)
    return current ? [{ home: current.mhz, ...occupiedSpan(band, current.mhz, radio.htmode) }] : []
  }))
  const { length } = axis
  const segmentOf = (mhz: number) => axisSegment(axis, mhz)
  const at = (mhz: number, index: number) => axisAt(axis, mhz, index)

  const blocks: StripBlock[] = []
  // The fill is drawn at its real MHz coordinates; labels are placed on their own.
  const drawn: Array<{ from: number; to: number }> = []
  for (const { name, radio } of radios) {
    const current = currentOf(radio)
    if (!current) continue
    const index = segmentOf(current.mhz)
    if (index < 0) continue
    const span = occupiedSpan(band, current.mhz, radio.htmode)
    const { from, to } = span
    const same = blocks.find((block) => block.from === from && block.to === to && block.channel === current.channel)
    if (same) { same.users.push(name); continue }
    drawn.push({ from, to })
    blocks.push({
      users: [name], channel: current.channel, widthMHz: htmodeWidth(radio.htmode), from, to,
      sideUnknown: span.sideUnknown, left: at(from, index), width: (to - from) / length,
    })
  }

  const ticks = sorted.map(({ channel, mhz, states }) => {
    const index = segmentOf(mhz)
    return {
      channel, mhz, state: combine(states),
      covered: drawn.some((block) => mhz > block.from && mhz < block.to),
      edge: !drawn.some((block) => mhz > block.from && mhz < block.to) &&
        drawn.some((block) => mhz + spacing / 2 > block.from && mhz - spacing / 2 < block.to),
      left: at(mhz - spacing / 2, index), width: spacing / length,
    }
  })
  return { band, ticks, blocks, slots: length / spacing }
}

/** The radio's current primary channel, when it is observed and not ambiguous. */
export function currentOf(radio: RadioView): { channel: number; mhz: number } | null {
  if (radio.current_ambiguous || radio.current_channel == null || radio.current_mhz == null) return null
  return { channel: radio.current_channel, mhz: radio.current_mhz }
}
