import { describe, expect, it } from 'vitest'
import type { TopologyEdge, TopologyNode } from '../lib/api'
import { rackPicture, rackProblems, type RackDraft } from './rackLayout'

const slot = (node_id: string, position_u: string, height_u: string) => ({ key: 0, node_id, label: '', position_u, height_u })
const problemsOf = (draft: RackDraft, stored: string[] = []) =>
  rackProblems(draft, (s) => s.node_id, (id) => id.startsWith('device:') && id !== 'device:gone', (id) => stored.includes(id))

describe('rack rules, as the controller applies them', () => {
  it('accepts a slot ending exactly at the top, one starting at U1 and neighbours sharing no U', () => {
    expect(problemsOf({ name: 'Studio rack', height_u: '12', slots: [slot('device:a', '11', '2'), slot('device:b', '1', '10')] })).toEqual([])
  })

  it('refuses one U past the top, U0, a shared U, a device twice and a half-typed number, naming the slots', () => {
    const cases: Array<[RackDraft, RegExp, number[]]> = [
      [{ name: 'R', height_u: '12', slots: [slot('device:a', '12', '2')] }, /goes past U12/, [0]],
      [{ name: 'R', height_u: '12', slots: [slot('device:a', '0', '1')] }, /below U1/, [0]],
      [{ name: 'R', height_u: '12', slots: [slot('device:a', '4', '2'), slot('device:b', '5', '1')] }, /device:b at U5 overlaps device:a at U4–5/, [0, 1]],
      [{ name: 'R', height_u: '12', slots: [slot('device:a', '1', '1'), slot('device:a', '5', '1')] }, /more than one slot/, [0, 1]],
      [{ name: 'R', height_u: '12', slots: [slot('device:a', '3.5', '1')] }, /whole number/, [0]],
      [{ name: 'R', height_u: '12', slots: [slot('device:a', '3', '0')] }, /at least 1/, [0]],
    ]
    for (const [draft, message, slots] of cases) {
      const problems = problemsOf(draft)
      expect(problems, String(message)).toHaveLength(1)
      expect(problems[0].message).toMatch(message)
      expect(problems[0].slots).toEqual(slots)
    }
  })

  it('refuses a bad name or height, and every overlap at once rather than the first', () => {
    expect(problemsOf({ name: ' R', height_u: '61', slots: [] }).map((p) => p.field)).toEqual(['name', 'height'])
    expect(problemsOf({ name: 'x'.repeat(65), height_u: '0', slots: [] }).map((p) => p.field)).toEqual(['name', 'height'])
    // The controller trims Unicode White_Space only: a leading U+FEFF is a character it keeps, a no-break space is not.
    expect(problemsOf({ name: '\uFEFFR', height_u: '12', slots: [] })).toEqual([])
    expect(problemsOf({ name: 'R\u00A0', height_u: '12', slots: [] }).map((p) => p.field)).toEqual(['name'])
    expect(problemsOf({ name: 'R\uD800', height_u: '12', slots: [] }).map((p) => p.field)).toEqual(['name'])
    const three = problemsOf({ name: 'R', height_u: '12', slots: [slot('device:a', '1', '6'), slot('device:b', '2', '1'), slot('device:c', '4', '1')] })
    expect(three.map((p) => p.slots)).toEqual([[0, 1], [0, 2]])
  })

  it('keeps a stored slot whose device was removed, but refuses a new one for it', () => {
    const draft = { name: 'R', height_u: '12', slots: [slot('device:gone', '2', '1')] }
    expect(problemsOf(draft, ['device:gone'])).toEqual([])
    expect(problemsOf(draft)[0].message).toMatch(/not an adopted device/)
  })
})

describe('rack picture', () => {
  const node = (id: string, kind: TopologyNode['kind'] = 'device'): TopologyNode =>
    ({ id, kind, name: id, synthetic: kind === 'synthetic', ...(kind === 'device' ? { device_id: id.length } : {}) })
  const edge = (id: number, parent: string, child: string, confidence: TopologyEdge['confidence'] = 'measured'): TopologyEdge => ({
    id, parent_id: parent, child_id: child, parent_port: `lan${id}`, medium: 'wired', confidence, valid_from: 0, evidence: [], ambiguities: [],
  })
  const nodes = ['device:gw', 'device:core', 'device:annex', 'device:ap'].map((id) => node(id))
    .concat(node('synthetic:internet', 'synthetic'), node('client:x', 'client'))
  const rack = { name: 'R', height_u: 12, slots: [
    { node_id: 'device:gw', label: 'Gateway', position_u: 11, height_u: 1 },
    { node_id: 'device:core', label: 'Core', position_u: 8, height_u: 2 },
    { node_id: 'device:annex', label: 'Annex', position_u: 3, height_u: 1 },
    { node_id: 'device:gone', label: 'Patch switch', position_u: 1, height_u: 1 },
  ] }

  it('keeps a draft device with no drawable place in the rack: its links are listed with the rack, not as leaving it', () => {
    const draftRack = { ...rack, slots: rack.slots.filter((s) => s.node_id !== 'device:gw') }
    const picture = rackPicture(draftRack, nodes, [edge(2, 'device:gw', 'device:core'), edge(1, 'synthetic:internet', 'device:gw')], ['device:gw'])
    expect(picture.unplaced.map((e) => e.id)).toEqual([2])
    expect(picture.inside).toEqual([])
    expect(picture.leaving.map(({ edge: e }) => e.id)).toEqual([1])
  })

  it('draws links between racked devices with their own confidence, lists links leaving the rack and leaves clients out', () => {
    const picture = rackPicture(rack, nodes, [
      edge(1, 'synthetic:internet', 'device:gw'),
      edge(2, 'device:gw', 'device:core'),
      edge(3, 'device:core', 'device:annex', 'ambiguous'),
      edge(4, 'device:gw', 'device:annex', 'inferred'),
      edge(5, 'device:annex', 'device:ap', 'inferred'),
      edge(6, 'device:core', 'client:x'),
    ])
    expect(picture.inside.map(({ edge: e }) => [e.id, e.confidence])).toEqual([[2, 'measured'], [3, 'ambiguous'], [4, 'inferred']])
    expect(picture.leaving.map(({ edge: e, inside, outside }) => [e.id, inside, outside]))
      .toEqual([[1, 'device:gw', 'synthetic:internet'], [5, 'device:annex', 'device:ap']])
    expect(picture.removed.map((s) => s.label)).toEqual(['Patch switch'])
    expect(picture.slots.map((s) => s.slot.node_id)).toEqual(['device:gw', 'device:core', 'device:annex', 'device:gone'])
  })

  it('treats a device node with no device behind it (a retained pin) as not adopted, and leaves its links to the map', () => {
    const pinnedOnly: TopologyNode = { id: 'device:core', kind: 'device', name: 'device:core', synthetic: false }
    const picture = rackPicture(rack, nodes.filter((n) => n.id !== 'device:core').concat(pinnedOnly), [
      edge(2, 'device:gw', 'device:core'), edge(3, 'device:core', 'device:annex', 'ambiguous'), edge(4, 'device:gw', 'device:annex', 'inferred'),
    ])
    expect(picture.removed.map((s) => s.label)).toEqual(['Core', 'Patch switch'])
    expect(picture.inside.map(({ edge: e }) => e.id)).toEqual([4])
    expect(picture.leaving).toEqual([])
  })

  it('leaves a link to an address tied to several devices to the map: it may be a racked device', () => {
    const unresolved: TopologyNode = { id: 'mac:02:00:00:00:00:99', kind: 'synthetic', name: '02:00:00:00:00:99', synthetic: true }
    const picture = rackPicture(rack, nodes.concat(unresolved), [edge(7, 'device:core', unresolved.id), edge(5, 'device:annex', 'device:ap', 'inferred')])
    expect(picture.leaving.map(({ edge: e }) => e.id)).toEqual([5])
  })

  it('names both numbers of a row left blank, each against its own field', () => {
    const problems = problemsOf({ name: 'R', height_u: '12', slots: [slot('device:a', '', '')] })
    expect(problems.map((p) => p.part)).toEqual(['position', 'size'])
  })

  it('gives overlapping links different lanes and lets disjoint ones share the nearest', () => {
    const lanes = Object.fromEntries(rackPicture(rack, nodes, [
      edge(2, 'device:gw', 'device:core'), edge(3, 'device:core', 'device:annex'), edge(4, 'device:gw', 'device:annex'),
    ]).inside.map(({ edge: e, lane }) => [e.id, lane]))
    // gw-core and core-annex meet at the core: each needs its own lane; the long gw-annex covers both.
    expect(new Set([lanes[2], lanes[3], lanes[4]]).size).toBe(3)
    expect(lanes[4]).toBe(2)
    const disjoint = rackPicture({ ...rack, slots: rack.slots.slice(0, 3).concat({ node_id: 'device:ap', label: 'AP', position_u: 1, height_u: 1 }) }, nodes,
      [edge(2, 'device:gw', 'device:core'), edge(5, 'device:annex', 'device:ap')])
    expect(disjoint.inside.map(({ lane }) => lane)).toEqual([0, 0])
  })
})
