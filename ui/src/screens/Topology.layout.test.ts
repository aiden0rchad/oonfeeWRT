import { describe, expect, it } from 'vitest'
import type { TopologyEdge, TopologyNode } from '../lib/api'
import { NODE_H, NODE_W, buildTopologyMap, topologyLinkRoute, type TopologyMap } from './Topology.layout'

const device = (id: string, name: string): TopologyNode => ({ id, kind: 'device', name, online: true, synthetic: false })
const client = (id: string, name: string): TopologyNode => ({ id, kind: 'client', name, mac: id.slice(7), online: true, synthetic: false })
let nextEdge = 1
const link = (parent: string, child: string, port: string, medium: TopologyEdge['medium'] = 'wired', confidence: TopologyEdge['confidence'] = 'measured'): TopologyEdge => ({
  id: nextEdge++, parent_id: parent, child_id: child, parent_port: port, medium, confidence,
  valid_from: 1, last_seen: 2, evidence: [], ambiguities: [],
})

/** 18 devices in four levels under the gateway, 60 clients, one second candidate parent, one unplaced device. */
function largeNetwork() {
  nextEdge = 1
  const nodes: TopologyNode[] = [{ id: 'synthetic:internet', kind: 'synthetic', name: 'Internet', synthetic: true }, device('gw', 'Gateway')]
  const edges: TopologyEdge[] = [link('synthetic:internet', 'gw', 'wan', 'uplink')]
  const aps: string[] = []
  for (let s = 1; s <= 3; s += 1) {
    nodes.push(device(`sw${s}`, `Switch ${s}`))
    edges.push(link('gw', `sw${s}`, `lan${s}`, 'wired', s === 2 ? 'inferred' : 'measured'))
    for (let a = 1; a <= 4; a += 1) {
      const id = `ap${s}-${a}`
      nodes.push(device(id, `Access point ${s}.${a}`))
      // Port names sort naturally: lan10 comes after lan9, not after lan1.
      edges.push(link(`sw${s}`, id, `lan${[10, 2, 9, 1][a - 1]}`))
      aps.push(id)
    }
  }
  nodes.push(device('mesh1', 'Mesh point 1'), device('mesh2', 'Mesh point 2'))
  edges.push(link('ap1-1', 'mesh1', 'phy1-mesh0', 'mesh'), link('ap1-1', 'mesh2', 'phy1-mesh0', 'mesh', 'ambiguous'))
  // mesh2 is also seen behind ap1-2: a second candidate, drawn as an extra link, never dropped.
  edges.push(link('ap1-2', 'mesh2', 'phy1-mesh0', 'mesh', 'ambiguous'))
  let c = 0
  for (const ap of [...aps, 'mesh1']) {
    const count = [5, 4, 6, 3, 1][c % 5]
    for (let i = 0; i < count && c < 60; i += 1) {
      const id = `client:02:00:00:00:00:${String(c).padStart(2, '0')}`
      nodes.push(client(id, `Client ${c}`))
      edges.push(link(ap, id, 'phy0-ap0', 'wireless'))
      c += 1
    }
  }
  while (c < 60) {
    const id = `client:02:00:00:00:01:${String(c).padStart(2, '0')}`
    nodes.push(client(id, `Wired ${c}`))
    edges.push(link('sw3', id, 'lan20', 'wired', 'inferred'))
    c += 1
  }
  nodes.push(device('spare', 'Spare switch'))
  return { nodes, edges }
}

const box = (map: TopologyMap, id: string) => {
  const p = map.positions.get(id)!
  return { left: p.x - NODE_W / 2, right: p.x + NODE_W / 2, top: p.y - NODE_H / 2, bottom: p.y + NODE_H / 2 }
}

function expectNoOverlap(map: TopologyMap) {
  const ids = [...map.positions.keys()]
  for (let i = 0; i < ids.length; i += 1) {
    const a = box(map, ids[i])
    expect(a.left).toBeGreaterThanOrEqual(0)
    expect(a.top).toBeGreaterThanOrEqual(0)
    expect(a.right).toBeLessThanOrEqual(map.width)
    expect(a.bottom).toBeLessThanOrEqual(map.height)
    for (let j = i + 1; j < ids.length; j += 1) {
      const b = box(map, ids[j])
      const overlap = a.left < b.right && b.left < a.right && a.top < b.bottom && b.top < a.bottom
      expect(overlap, `${ids[i]} overlaps ${ids[j]}`).toBe(false)
    }
  }
}

/** Every link the map draws, as the snapshot ids it stands for. An open group's line from its parent
 *  summarises its members' links, which each member then draws itself; it is counted through the members. */
function drawnEdgeIDs(map: TopologyMap) {
  const own = [...map.nodes.values()].filter((node) => node.parent && !(node.kind === 'clients' && node.children.length > 0))
  return [...own.flatMap((node) => node.edges.map((edge) => edge.id)), ...map.extraEdges.map((edge) => edge.id)]
}

describe('buildTopologyMap at the size of a real site', () => {
  const { nodes, edges } = largeNetwork()

  it('opens collapsed, top-down, in port order, without overlaps', () => {
    const map = buildTopologyMap(nodes, edges)
    // 1 upstream + 18 devices + one node per access point's clients (a single client stands alone).
    const groups = [...map.nodes.values()].filter((node) => node.kind === 'clients')
    expect(map.order.length).toBeLessThan(45)
    expect(groups.reduce((sum, group) => sum + group.members.length, 0) + [...map.nodes.values()].filter((node) => node.node?.kind === 'client').length).toBe(60)
    expect(map.roots).toEqual(['synthetic:internet'])
    expectNoOverlap(map)

    for (const node of map.nodes.values()) {
      if (!node.parent) continue
      expect(map.positions.get(node.id)!.y).toBeGreaterThan(map.positions.get(node.parent)!.y)
    }
    const under = (id: string) => map.nodes.get(id)!.children.filter((child) => map.nodes.get(child)!.kind === 'node')
      .sort((a, b) => map.positions.get(a)!.x - map.positions.get(b)!.x)
    expect(under('gw')).toEqual(['sw1', 'sw2', 'sw3'])
    expect(under('sw1')).toEqual(['ap1-4', 'ap1-2', 'ap1-3', 'ap1-1'])
    expect(map.unplaced.map((node) => node.id)).toEqual(['spare'])
    expect(map.positions.has('spare')).toBe(false)
  })

  it('draws each snapshot link once and nothing that is not in the snapshot', () => {
    for (const expanded of [new Set<string>(), new Set(nodes.map((node) => node.id))]) {
      const map = buildTopologyMap(nodes, edges, { expanded })
      const drawn = drawnEdgeIDs(map)
      expect(new Set(drawn).size).toBe(drawn.length)
      expect([...drawn].sort((a, b) => Number(a) - Number(b))).toEqual(edges.map((edge) => edge.id))
      // The ambiguous second parent stays visible as a second line into the same node.
      expect(map.extraEdges.map((edge) => [edge.parent_id, edge.child_id])).toEqual([['ap1-2', 'mesh2']])
    }
  })

  it('keeps expanded clients clear of every other node and every link label clear of nodes', () => {
    const map = buildTopologyMap(nodes, edges, { expanded: new Set(nodes.map((node) => node.id)) })
    expect([...map.nodes.values()].filter((node) => node.node?.kind === 'client')).toHaveLength(60)
    expectNoOverlap(map)
    const boxes = [...map.positions.keys()].map((id) => box(map, id))
    for (const node of map.nodes.values()) {
      if (!node.parent) continue
      const route = topologyLinkRoute(map.positions.get(node.parent)!, map.positions.get(node.id)!, { spineX: node.spineX })
      const inside = boxes.some((b) => route.label.x > b.left && route.label.x < b.right && route.label.y > b.top - 8 && route.label.y < b.bottom + 8)
      expect(inside, `label of ${node.id}`).toBe(false)
    }
  })

  it('breaks a cycle without dropping its links or inventing a parent', () => {
    nextEdge = 1
    const ring = [device('a', 'A'), device('b', 'B'), device('c', 'C')]
    const loop = [link('a', 'b', 'lan1', 'wired', 'ambiguous'), link('b', 'c', 'lan1', 'wired', 'ambiguous'), link('c', 'a', 'lan1', 'wired', 'ambiguous')]
    const map = buildTopologyMap(ring, loop)
    expect(map.roots).toHaveLength(1)
    expect(map.positions.size).toBe(3)
    expect(drawnEdgeIDs(map).sort()).toEqual([1, 2, 3])
    expectNoOverlap(map)
  })
})

const routeCrossings = (route: { path: string }, obstacles: { x: number; y: number }[]) => {
  const points = [...route.path.matchAll(/(-?[\d.]+) (-?[\d.]+)/g)].map((m) => ({ x: Number(m[1]), y: Number(m[2]) }))
  return points.slice(1).flatMap((b, i) => obstacles.filter((o) => {
    const a = points[i]
    return Math.max(a.x, b.x) > o.x - NODE_W / 2 && Math.min(a.x, b.x) < o.x + NODE_W / 2
      && Math.max(a.y, b.y) > o.y - NODE_H / 2 && Math.min(a.y, b.y) < o.y + NODE_H / 2
  }))
}

describe('competing parents and skipped rows', () => {
  it('keeps a client with a second candidate parent out of a closed group, so both links are drawn', () => {
    const nodes = [device('p', 'P'), device('q', 'Q'), client('client:02:00:00:00:00:01', 'one'), client('client:02:00:00:00:00:02', 'two'), client('client:02:00:00:00:00:03', 'three')]
    const edges = [
      link('p', 'client:02:00:00:00:00:01', 'wlan0', 'wireless'),
      link('p', 'client:02:00:00:00:00:02', 'wlan0', 'wireless'),
      link('p', 'client:02:00:00:00:00:03', 'wlan0', 'wireless'),
      link('q', 'client:02:00:00:00:00:01', 'wlan1', 'wireless', 'ambiguous'),
    ]
    const map = buildTopologyMap(nodes, edges)
    // The client with two parents is drawn as itself, and its second link is drawn.
    expect(map.shownAs.get('client:02:00:00:00:00:01')).toBe('client:02:00:00:00:00:01')
    const drawnInto = [...map.nodes.values()].filter((n) => n.edges.some((e) => e.child_id === 'client:02:00:00:00:00:01')).length + map.extraEdges.filter((e) => e.child_id === 'client:02:00:00:00:00:01').length
    expect(drawnInto).toBe(2)
  })

  it('routes a link that skips a row clear of the node in between', () => {
    const parent = { x: 200, y: 50 }
    const middle = { x: 200, y: 50 + 3 * NODE_H }
    const child = { x: 200, y: 50 + 6 * NODE_H }
    const route = topologyLinkRoute(parent, child, { lane: 1, obstacles: [middle] })
    // The label sits in the gap below the node in between, not on it.
    expect(route.label.y).toBeGreaterThan(middle.y + NODE_H / 2)
    expect(route.label.y).toBeLessThan(child.y - NODE_H / 2)
  })

  it('keeps a detour clear of the child\'s siblings and of other nodes in its band', () => {
    const row = NODE_H + 64
    const parent = { x: 200, y: 50 }
    const child = { x: 200, y: 50 + 2 * row }
    const obstacles = [
      { x: 200, y: 50 + row }, { x: 200 + NODE_W + 24, y: 50 + row }, // the node in between and its neighbour
      { x: 200 + NODE_W + 24, y: child.y }, { x: 200 - NODE_W - 24, y: child.y }, // the child's siblings
    ]
    const route = topologyLinkRoute(parent, child, { lane: 1, obstacles })
    const points = [...route.path.matchAll(/(-?[\d.]+) (-?[\d.]+)/g)].map((m) => ({ x: Number(m[1]), y: Number(m[2]) }))
    const crosses = (a: { x: number; y: number }, b: { x: number; y: number }, o: { x: number; y: number }) =>
      Math.max(a.x, b.x) > o.x - NODE_W / 2 && Math.min(a.x, b.x) < o.x + NODE_W / 2
      && Math.max(a.y, b.y) > o.y - NODE_H / 2 && Math.min(a.y, b.y) < o.y + NODE_H / 2
    for (let i = 1; i < points.length; i += 1) {
      for (const o of obstacles) expect(crosses(points[i - 1], points[i], o)).toBe(false)
    }
    // It ends on the child's top edge.
    expect(points.at(-1)).toEqual({ x: child.x + 24, y: child.y - NODE_H / 2 })
  })

  it('crosses back above a client comb that fills the gap over the child\'s row', () => {
    const row = NODE_H + 64
    const parent = { x: 200, y: 50 }
    const child = { x: 200, y: 50 + 3 * row }
    const obstacles = [
      { x: 200, y: 50 + row }, { x: 200, y: 50 + 2 * row }, // nodes straight above the child
      { x: 200 + NODE_W + 24, y: child.y - NODE_H / 2 - 10 }, // an expanded client hanging into the gap
    ]
    const route = topologyLinkRoute(parent, child, { lane: 1, obstacles })
    const points = [...route.path.matchAll(/(-?[\d.]+) (-?[\d.]+)/g)].map((m) => ({ x: Number(m[1]), y: Number(m[2]) }))
    const crosses = (a: { x: number; y: number }, b: { x: number; y: number }, o: { x: number; y: number }) =>
      Math.max(a.x, b.x) > o.x - NODE_W / 2 && Math.min(a.x, b.x) < o.x + NODE_W / 2
      && Math.max(a.y, b.y) > o.y - NODE_H / 2 && Math.min(a.y, b.y) < o.y + NODE_H / 2
    for (let i = 1; i < points.length; i += 1) {
      for (const o of obstacles) expect(crosses(points[i - 1], points[i], o)).toBe(false)
    }
  })

  it('leaves the parent below a client that lies across its usual bus', () => {
    const row = NODE_H + 64
    const parent = { x: 200, y: 50 }
    const child = { x: 640, y: 50 + 3 * row }
    const obstacles = [
      { x: 640, y: 50 + row }, { x: 640, y: 50 + 2 * row }, // nodes straight above the child
      { x: 420, y: 50 + NODE_H / 2 + 16 }, // an expanded client of a neighbour, across the bus
    ]
    expect(routeCrossings(topologyLinkRoute(parent, child, { lane: 0, obstacles }), obstacles)).toEqual([])
  })

  it('detours when only the usual bus is blocked, though the drop into the child is clear', () => {
    const parent = { x: 200, y: 50 }
    const child = { x: 640, y: 50 + 3 * (NODE_H + 64) }
    const obstacles = [{ x: 420, y: 50 + NODE_H / 2 + 16 }] // an expanded client across the bus
    expect(routeCrossings(topologyLinkRoute(parent, child, { lane: 0, obstacles }), obstacles)).toEqual([])
  })

  it('finds a clear lane on either side when the nearest one is blocked', () => {
    // From a random-layout search: the old right-only lane crossed a node here.
    const parent = { x: 516, y: 50 }
    const child = { x: 1140, y: 374 }
    const obstacles = [
      { x: 724, y: 50 }, { x: 308, y: 158 }, { x: 516, y: 158 }, { x: 100, y: 266 },
      { x: 516, y: 266 }, { x: 724, y: 266 }, { x: 1140, y: 104 }, { x: 724, y: 320 },
    ]
    expect(routeCrossings(topologyLinkRoute(parent, child, { lane: 0, obstacles }), obstacles)).toEqual([])
  })

  it('still finds the clear route on a modest map where many candidates share a blocked leg', () => {
    const parent = { x: 1348, y: 50 }
    const child = { x: 308, y: 1022 }
    const obstacles = [[516, 50], [1556, 50], [724, 158], [1348, 158], [1140, 374], [308, 698], [2180, 698], [2388, 806],
      [516, 914], [1556, 914], [1972, 914], [1764, 968], [932, 104], [100, 320], [2388, 104], [100, 536]].map(([x, y]) => ({ x, y }))
    expect(routeCrossings(topologyLinkRoute(parent, child, { lane: 1, obstacles }), obstacles)).toEqual([])
  })

  it('keeps a link to a node moved level with its parent clear of a node arranged between them', () => {
    // The case the design review measured: Hall AP at (200, 200), Desk switch at (700, 200), Printer at (450, 238).
    const obstacles = [{ x: 450, y: 238 }]
    const route = topologyLinkRoute({ x: 200, y: 200 }, { x: 700, y: 200 }, { obstacles })
    expect(routeCrossings(route, obstacles)).toEqual([])
    const o = obstacles[0]
    expect(Math.abs(route.label.x - o.x) < NODE_W / 2 && Math.abs(route.label.y - o.y) < NODE_H / 2).toBe(false)
  })

  it('leaves a comb for the ordinary route when a node is arranged on the spine', () => {
    const parent = { x: 300, y: 100 }
    const child = { x: 400, y: 400 }
    const spineX = 250
    const obstacles = [{ x: 250, y: 260 }]
    expect(routeCrossings(topologyLinkRoute(parent, child, { spineX, obstacles }), obstacles)).toEqual([])
  })
})
