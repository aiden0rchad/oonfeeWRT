import type { ChannelPlanState, RadioChannel, RadioView } from './api'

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
  /** A 40 MHz 2.4 GHz channel whose secondary side is not reported: only the primary 20 MHz is drawn. */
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

/**
 * The MHz span of a channel in use. On 5 and 6 GHz a bonded channel is the aligned block of the standard
 * channelisation that holds the primary channel (5 GHz: from 5170 MHz below channel 149, from 5735 MHz above;
 * 6 GHz: from 5945 MHz). On 2.4 GHz a 40 MHz channel lies above or below the primary as "HT40+" or "HT40-" say;
 * a bare "HT40" does not say which, so only the primary 20 MHz is placed.
 */
export function occupiedSpan(band: string, mhz: number, htmode?: string): { from: number; to: number; sideUnknown: boolean } {
  const width = htmodeWidth(htmode) ?? 20
  if (width <= 20) return { from: mhz - 10, to: mhz + 10, sideUnknown: false }
  if (band === '2g') {
    if (htmode?.endsWith('+')) return { from: mhz - 10, to: mhz + width - 10, sideUnknown: false }
    if (htmode?.endsWith('-')) return { from: mhz - width + 10, to: mhz + 10, sideUnknown: false }
    return { from: mhz - 10, to: mhz + 10, sideUnknown: true }
  }
  const base = band === '6g' ? 5945 : mhz >= 5735 ? 5735 : 5170
  const from = base + Math.floor((mhz - base) / width) * width
  return { from, to: from + width, sideUnknown: false }
}

function combine(states: ChannelPlanState[]): TickState {
  if (states.includes('in-use')) return 'in-use'
  const restricted = states.filter((state) => state === 'restricted').length
  if (restricted === states.length) return 'restricted'
  if (restricted > 0) return 'mixed'
  if (states.every((state) => state === 'unknown')) return 'unknown'
  return 'enabled'
}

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

  // Segments in MHz, each from half a channel below its first centre to half a channel above its last.
  const segments: Array<{ from: number; to: number }> = []
  for (const { mhz } of sorted) {
    const last = segments.at(-1)
    const gap = last ? mhz - (last.to - spacing / 2) : 0
    if (last && gap <= breakOf(band) && gap % spacing === 0) last.to = mhz + spacing / 2
    else segments.push({ from: mhz - spacing / 2, to: mhz + spacing / 2 })
  }
  // A run reaches as far as the bandwidth in use does, so no fill is cut short at the run's edge.
  for (const { radio } of radios) {
    const current = currentOf(radio)
    if (!current) continue
    const span = occupiedSpan(band, current.mhz, radio.htmode)
    const home = segments.find((segment) => current.mhz >= segment.from && current.mhz <= segment.to)
    if (!home) continue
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
  segments.splice(0, segments.length, ...merged)
  const offsets: number[] = []
  let length = 0
  segments.forEach((segment, index) => {
    if (index > 0) length += spacing
    offsets.push(length)
    length += segment.to - segment.from
  })
  const segmentOf = (mhz: number) => segments.findIndex((segment) => mhz >= segment.from && mhz <= segment.to)
  const at = (mhz: number, index: number) => (offsets[index] + mhz - segments[index].from) / length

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
