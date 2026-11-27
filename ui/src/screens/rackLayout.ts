import type { Rack, RackSlot, TopologyEdge, TopologyNode } from '../lib/api'

/**
 * The physical rack drawing (Phase 39): the rules an entered rack must meet, the same ones the controller applies
 * (internal/store/rack_layout.go ValidateRack), and how a rack and the current topology are combined for drawing.
 * Everything about a slot was typed in by an operator; nothing here is observed. Links come from the topology
 * snapshot unchanged, each with its own confidence.
 */

export const RACK_NAME_MAX = 64
export const RACK_HEIGHT_MAX = 60

/** A slot as the editor holds it: numbers still as typed, so a half-typed field is a problem, not a zero. */
export interface DraftSlot {
  /** Stable for the row's life in the editor (React key, focus after add or remove); not sent. */
  key: number
  node_id: string
  /** The stored label: what a slot whose device is no longer adopted is called. */
  label: string
  position_u: string
  height_u: string
}

export interface RackDraft {
  name: string
  height_u: string
  slots: DraftSlot[]
}

/** One broken rule, with the slots (by index in the draft) it is about, and which of their fields it concerns. */
export interface RackProblem {
  message: string
  slots: number[]
  field?: 'name' | 'height'
  /** For a slot problem: its device choice, its bottom U, its height, or both numbers (overlap, past the top). */
  part?: SlotPart
}

export type SlotPart = 'device' | 'position' | 'size' | 'place'

/** Whether a problem about `part` concerns the control for `control`: a place problem concerns both numbers. */
export function partConcerns(part: SlotPart | undefined, control: 'device' | 'position' | 'size') {
  return part === control || (part === 'place' && control !== 'device')
}

/** An adopted device on the map. A retained pin can leave a device-kind node with no device behind it: not adopted. */
export function isAdoptedDevice(node: TopologyNode | undefined): node is TopologyNode {
  return node?.kind === 'device' && node.device_id != null
}

/** "U8" or "U8–9". */
export function rackSpan(position: number, height: number) {
  return height <= 1 ? `U${position}` : `U${position}\u2013${position + height - 1}`
}

const wholeNumber = (value: string) => /^\d+$/.test(value.trim()) ? Number(value.trim()) : NaN

/** The topology's internet node (internal/topology InternetNode). */
export const INTERNET_NODE = 'synthetic:internet'

let nextKey = 1
/** A key for a new editor row. */
export function slotKey() { return nextKey++ }

export function draftOf(rack: Rack | null): RackDraft {
  if (!rack) return { name: '', height_u: '', slots: [] }
  return {
    name: rack.name, height_u: String(rack.height_u),
    slots: rack.slots.map((slot) => ({ key: slotKey(), node_id: slot.node_id, label: slot.label, position_u: String(slot.position_u), height_u: String(slot.height_u) })),
  }
}

/**
 * Every rule the draft breaks, not only the first: a name of 1 to 64 printable characters with no space at either
 * end; a height of 1 to 60 U; each slot a device, at most once, taking at least 1 U, starting at U1 or above and
 * ending at the top of the rack or below; no two slots sharing a U. `nameOf` names a slot's device in the messages;
 * `adopted` says whether a node is an adopted device, and `stored` whether the saved rack already has that slot (a
 * slot whose device was removed may stay, but none can be added for it).
 */
export function rackProblems(draft: RackDraft, nameOf: (slot: DraftSlot) => string,
  adopted: (nodeID: string) => boolean, stored: (nodeID: string) => boolean): RackProblem[] {
  const problems: RackProblem[] = []
  const name = draft.name
  // As the controller checks it: code points, Unicode White_Space at either end (Go's strings.TrimSpace, which keeps
  // U+FEFF where String.prototype.trim drops it), control characters, and no unpaired surrogate (invalid UTF-8).
  if (name === '' || /^\p{White_Space}|\p{White_Space}$/u.test(name) || [...name].length > RACK_NAME_MAX || /[\p{Cc}\p{Cs}]/u.test(name)) {
    problems.push({ field: 'name', slots: [], message: `The rack name must be 1 to ${RACK_NAME_MAX} characters, with no space at either end.` })
  }
  const height = wholeNumber(draft.height_u)
  const heightOK = height >= 1 && height <= RACK_HEIGHT_MAX
  if (!heightOK) problems.push({ field: 'height', slots: [], message: `The rack height must be a whole number from 1 to ${RACK_HEIGHT_MAX} U.` })
  const seen = new Map<string, number>()
  const placed: Array<{ index: number; position: number; top: number }> = []
  draft.slots.forEach((slot, index) => {
    const who = nameOf(slot)
    if (!slot.node_id) {
      problems.push({ slots: [index], part: 'device', message: `Slot ${index + 1} has no device.` })
      return
    }
    if (seen.has(slot.node_id)) {
      problems.push({ slots: [seen.get(slot.node_id)!, index], part: 'device', message: `${who} is in more than one slot; a device can be in one slot only.` })
      return
    }
    seen.set(slot.node_id, index)
    if (!adopted(slot.node_id) && !stored(slot.node_id)) {
      problems.push({ slots: [index], part: 'device', message: `${who} is not an adopted device.` })
    }
    const position = wholeNumber(slot.position_u)
    const size = wholeNumber(slot.height_u)
    // Both numbers are judged, so a row with both blank names both.
    if (!(position >= 1)) {
      problems.push({ slots: [index], part: 'position', message: Number.isNaN(position)
        ? `${who}: the bottom U must be a whole number.` : `${who} starts below U1, the bottom of the rack.` })
    }
    if (!(size >= 1)) {
      problems.push({ slots: [index], part: 'size', message: `${who} must take a whole number of U, at least 1.` })
    }
    if (!(position >= 1) || !(size >= 1)) return
    if (heightOK && position + size - 1 > height) {
      problems.push({ slots: [index], part: 'place', message: `${who} at ${rackSpan(position, size)} goes past U${height}, the top of the rack.` })
    }
    placed.push({ index, position, top: position + size - 1 })
  })
  for (let i = 0; i < placed.length; i++) {
    for (let j = i + 1; j < placed.length; j++) {
      const [a, b] = [placed[i], placed[j]]
      if (a.position <= b.top && b.position <= a.top) {
        const [lower, upper] = a.position <= b.position ? [a, b] : [b, a]
        problems.push({ slots: [lower.index, upper.index], part: 'place', message: `${nameOf(draft.slots[upper.index])} at ${rackSpan(upper.position, upper.top - upper.position + 1)} overlaps ${nameOf(draft.slots[lower.index])} at ${rackSpan(lower.position, lower.top - lower.position + 1)}.` })
      }
    }
  }
  return problems
}

/** A draft with no problems, as the controller takes it. */
export function rackOfDraft(draft: RackDraft): Rack {
  return {
    name: draft.name, height_u: Number(draft.height_u.trim()),
    slots: draft.slots.map((slot) => ({ node_id: slot.node_id, label: slot.label, position_u: Number(slot.position_u.trim()), height_u: Number(slot.height_u.trim()) })),
  }
}

export interface DrawnSlot {
  slot: RackSlot
  /** The device's node on the current map; absent when the device is no longer adopted. */
  node?: TopologyNode
}

/** A link with both ends in the rack: drawn in the cable channel on lane `lane`, from the child to the parent. */
export interface RackLink {
  edge: TopologyEdge
  lane: number
}

/** A link with one end in the rack and the other a device or the internet outside it: listed, not drawn. */
export interface LeavingLink {
  edge: TopologyEdge
  /** The end in the rack. */
  inside: string
  /** The end outside it. */
  outside: string
}

export interface RackPicture {
  slots: DrawnSlot[]
  inside: RackLink[]
  leaving: LeavingLink[]
  /** Links between devices in the rack, one of which is in a draft row with no drawable place yet: listed only. */
  unplaced: TopologyEdge[]
  /** Slots whose device is no longer adopted: kept with the name they had, drawn without links. */
  removed: RackSlot[]
}

/**
 * The rack as drawn: each slot with its device node, or none when the device is no longer adopted (its slot keeps
 * its place and stored label, and has no links: the map no longer has the device). Links come from `edges` (the
 * current map's, so a pinned child has only its pin's link): a link between two devices in the rack is drawn; one
 * between a racked device and an adopted device or the internet outside the rack is listed as leaving it; links to
 * clients, to a device node that is not adopted (a retained pin's), and to an address the controller could not tie
 * to one device (a `mac:` node, which may be a racked device) are left to the map. Each in-rack link gets
 * the lowest lane no overlapping link uses, shortest links first, so a link between neighbours runs closest to the
 * rack. `unplacedIDs` are a draft's devices whose rows have no drawable place yet: still in the rack, so their links
 * are listed with the rack's (not drawn), never as leaving it.
 */
export function rackPicture(rack: Rack, nodes: TopologyNode[], edges: TopologyEdge[], unplacedIDs: string[] = []): RackPicture {
  const byID = new Map(nodes.map((node) => [node.id, node]))
  const slots: DrawnSlot[] = [...rack.slots].sort((a, b) => b.position_u - a.position_u)
    .map((slot) => {
      const node = byID.get(slot.node_id)
      return isAdoptedDevice(node) ? { slot, node } : { slot }
    })
  const present = new Map(slots.filter((drawn) => drawn.node).map((drawn) => [drawn.slot.node_id, drawn.slot]))
  const member = (id: string) => present.has(id) || (unplacedIDs.includes(id) && isAdoptedDevice(byID.get(id)))
  const insideEdges: TopologyEdge[] = []
  const unplaced: TopologyEdge[] = []
  const leaving: LeavingLink[] = []
  for (const edge of edges) {
    const child = byID.get(edge.child_id)
    const parent = byID.get(edge.parent_id)
    if (!child || !parent || child.kind === 'client' || parent.kind === 'client') continue
    if ((child.kind === 'device' && !isAdoptedDevice(child)) || (parent.kind === 'device' && !isAdoptedDevice(parent))) continue
    const [childIn, parentIn] = [member(edge.child_id), member(edge.parent_id)]
    if (childIn && parentIn) (present.has(edge.child_id) && present.has(edge.parent_id) ? insideEdges : unplaced).push(edge)
    else if (childIn || parentIn) {
      const outsideID = childIn ? edge.parent_id : edge.child_id
      if (isAdoptedDevice(byID.get(outsideID)) || outsideID === INTERNET_NODE) {
        leaving.push({ edge, inside: childIn ? edge.child_id : edge.parent_id, outside: outsideID })
      }
    }
  }
  const middle = (id: string) => {
    const slot = present.get(id)!
    return slot.position_u + slot.height_u / 2
  }
  const span = (edge: TopologyEdge) => {
    const [a, b] = [middle(edge.child_id), middle(edge.parent_id)]
    return [Math.min(a, b), Math.max(a, b)] as const
  }
  const lanes: Array<Array<readonly [number, number]>> = []
  const inside = [...insideEdges]
    .sort((a, b) => (span(a)[1] - span(a)[0]) - (span(b)[1] - span(b)[0]) || String(a.id).localeCompare(String(b.id)))
    .map((edge) => {
      const [low, high] = span(edge)
      let lane = lanes.findIndex((used) => used.every(([l, h]) => high < l || low > h))
      if (lane < 0) { lane = lanes.length; lanes.push([]) }
      lanes[lane].push([low, high])
      return { edge, lane }
    })
  return { slots, inside, leaving, unplaced, removed: slots.filter((drawn) => !drawn.node).map((drawn) => drawn.slot) }
}
