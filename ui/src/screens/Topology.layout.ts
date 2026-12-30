import type { TopologyEdge, TopologyNode } from '../lib/api'

/**
 * The topology map's geometry (design direction 4.6): a layered tree from the
 * root down, nodes 184 by 44 px, 24 px between siblings and 64 px between
 * levels. Pure functions, so the layout can be checked at any size without a
 * browser.
 */

/** The centre of a node, in map pixels. */
export interface Position {
  x: number
  y: number
}

export type SavedPositions = Record<string, Position>

export const NODE_W = 184
export const NODE_H = 44
export const SIBLING_GAP = 24
export const LEVEL_GAP = 64
/** The margin around the drawing, room for a focus ring and the first label. */
export const MAP_MARGIN = 32
/** Expanded clients hang off a vertical spine; each has a horizontal stub that carries its label. */
export const COMB_STUB = 160
export const COMB_ROW = NODE_H + 12
export const COMB_ROWS = 8
const COMB_INSET = 8
const COMB_COLUMN = COMB_INSET + COMB_STUB + NODE_W
/** From a parent's bottom edge to the line its children's links share. */
const BUS_DROP = 16
const CORNER = 4

type Confidence = TopologyEdge['confidence']
// 'pinned' is an operator's statement, not evidence: a summary that contains one claims no observation at all.
const confidenceRank: Record<Confidence, number> = { measured: 0, inferred: 1, ambiguous: 2, pinned: 3 }

/** The weaker of two kinds of evidence: a summary claims no more than its weakest member. */
export function weakestConfidence(edges: TopologyEdge[]): Confidence {
  return edges.reduce<Confidence>((worst, edge) =>
    confidenceRank[edge.confidence] > confidenceRank[worst] ? edge.confidence : worst, 'measured')
}

/** One thing drawn on the map: a snapshot node, or the collapsed clients of one parent. */
export interface MapNode {
  /** The snapshot node id, or `clients:<parent id>` for a collapsed group. */
  id: string
  kind: 'node' | 'clients'
  /** The snapshot node (kind 'node'). */
  node?: TopologyNode
  /** The clients a group stands for (kind 'clients'). */
  members: TopologyNode[]
  parent: string | null
  /** The link to the parent: the chosen one for a node, every member's for a group. */
  edges: TopologyEdge[]
  children: string[]
  depth: number
  /** Expanded clients of one parent are drawn as a comb; their link turns at this x. */
  spineX?: number
  /** True when the parent's clients can be collapsed back into one node. */
  collapsible?: boolean
}

export interface TopologyMap {
  nodes: Map<string, MapNode>
  /** Pre-order: the order of the tree for the keyboard and the indented list. */
  order: string[]
  roots: string[]
  /** Snapshot nodes that are on the map, alone or inside a group. */
  placed: Set<string>
  /** Snapshot node id -> the map node that shows it (itself or its group). */
  shownAs: Map<string, string>
  /** Snapshot nodes with no current link: the "Not currently placed" list. */
  unplaced: TopologyNode[]
  /** Snapshot links that are not a node's chosen parent link, drawn between nodes that are both on the map. */
  extraEdges: TopologyEdge[]
  positions: Map<string, Position>
  width: number
  height: number
}

const naturally = (a: string, b: string) => a.localeCompare(b, undefined, { numeric: true, sensitivity: 'base' })
const nameOf = (node: TopologyNode) => node.name || node.id

/** A child's own parent link wins in this order: stronger evidence, a parent that is not a client, then stable ids. */
function preferred(a: TopologyEdge, b: TopologyEdge, nodes: Map<string, TopologyNode>) {
  return confidenceRank[a.confidence] - confidenceRank[b.confidence]
    || Number(nodes.get(a.parent_id)?.kind === 'client') - Number(nodes.get(b.parent_id)?.kind === 'client')
    || naturally(a.parent_id, b.parent_id)
    || naturally(String(a.id), String(b.id))
}

/**
 * Builds the tree the map draws from a snapshot's nodes and the links current
 * at one instant. Every link drawn is one of `edges`: each child hangs under
 * its best-evidenced parent, and any other candidate parent is kept as an extra
 * link rather than dropped. A cycle is broken by making one of its nodes a root;
 * the link that closed it is still drawn. Nothing is invented: a node with no
 * link is listed as not placed instead of being attached anywhere.
 */
export function buildTopologyMap(
  allNodes: TopologyNode[],
  allEdges: TopologyEdge[],
  { showClients = true, expanded = new Set<string>() }: { showClients?: boolean; expanded?: ReadonlySet<string> } = {},
): TopologyMap {
  const byID = new Map(allNodes.map((node) => [node.id, node]))
  const isClient = (id: string) => byID.get(id)?.kind === 'client'
  const edges = allEdges.filter((edge) => edge.parent_id !== edge.child_id && byID.has(edge.parent_id) && byID.has(edge.child_id)
    && (showClients || (!isClient(edge.child_id) && !isClient(edge.parent_id))))

  const candidates = new Map<string, TopologyEdge[]>()
  for (const edge of edges) candidates.set(edge.child_id, [...(candidates.get(edge.child_id) ?? []), edge])
  const primary = new Map<string, TopologyEdge>()
  for (const [child, list] of candidates) primary.set(child, [...list].sort((a, b) => preferred(a, b, byID))[0])

  const linked = new Set(edges.flatMap((edge) => [edge.parent_id, edge.child_id]))
  const childrenOf = new Map<string, string[]>()
  for (const [child, edge] of primary) childrenOf.set(edge.parent_id, [...(childrenOf.get(edge.parent_id) ?? []), child])
  const rootOrder = (a: string, b: string) => {
    const left = byID.get(a)!
    const right = byID.get(b)!
    return Number(right.synthetic) - Number(left.synthetic) || naturally(nameOf(left), nameOf(right)) || naturally(a, b)
  }
  const roots = [...linked].filter((id) => !primary.has(id)).sort(rootOrder)

  // Walk from the roots; whatever a walk cannot reach sits on a cycle.
  const reached = new Set<string>()
  const brokenAt = new Set<string>()
  const walk = (id: string) => {
    const stack = [id]
    while (stack.length) {
      const next = stack.pop()!
      if (reached.has(next)) continue
      reached.add(next)
      for (const child of childrenOf.get(next) ?? []) if (!reached.has(child)) stack.push(child)
    }
  }
  roots.forEach(walk)
  for (const id of [...linked].sort(naturally)) {
    if (reached.has(id)) continue
    roots.push(id)
    brokenAt.add(id)
    walk(id)
  }

  const portOf = (id: string) => primary.get(id)?.parent_port || '\uffff'
  const nodes = new Map<string, MapNode>()
  const shownAs = new Map<string, string>()
  const order: string[] = []
  const placeNode = (id: string, parent: string | null, depth: number) => {
    const node = byID.get(id)!
    const edge = brokenAt.has(id) ? undefined : primary.get(id)
    const mapNode: MapNode = { id, kind: 'node', node, members: [], parent, edges: edge ? [edge] : [], children: [], depth }
    nodes.set(id, mapNode)
    shownAs.set(id, id)
    order.push(id)
    const kids = (childrenOf.get(id) ?? []).filter((child) => !brokenAt.has(child))
    // A client with a competing parent stays out of the group, so its second link is drawn too.
    const leafClient = (child: string) => isClient(child) && (candidates.get(child)?.length ?? 0) <= 1
      && (childrenOf.get(child) ?? []).every((grandchild) => brokenAt.has(grandchild))
    const clients = kids.filter(leafClient).sort((a, b) => naturally(nameOf(byID.get(a)!), nameOf(byID.get(b)!)))
    const others = kids.filter((child) => !leafClient(child))
      .sort((a, b) => naturally(portOf(a), portOf(b)) || naturally(nameOf(byID.get(a)!), nameOf(byID.get(b)!)))
    for (const child of others) {
      mapNode.children.push(child)
      placeNode(child, id, depth + 1)
    }
    if (clients.length >= 2) {
      // The group stays in the tree when it is open: it is the clients' parent
      // for the keyboard and for the drawing, and closing it is one key away.
      const groupID = `clients:${id}`
      const open = expanded.has(id)
      nodes.set(groupID, {
        id: groupID, kind: 'clients', members: clients.map((child) => byID.get(child)!), parent: id,
        edges: clients.map((child) => primary.get(child)!), children: open ? clients : [], depth: depth + 1,
      })
      mapNode.children.push(groupID)
      order.push(groupID)
      for (const child of clients) {
        shownAs.set(child, groupID)
        if (!open) continue
        placeNode(child, groupID, depth + 2)
        nodes.get(child)!.collapsible = true
      }
    } else {
      for (const child of clients) {
        mapNode.children.push(child)
        placeNode(child, id, depth + 1)
      }
    }
  }
  roots.forEach((id) => placeNode(id, null, 0))

  const extraEdges = edges.filter((edge) => {
    const chosen = primary.get(edge.child_id) === edge && !brokenAt.has(edge.child_id)
    return !chosen && shownAs.get(edge.child_id) === edge.child_id && shownAs.get(edge.parent_id) === edge.parent_id
  })
  const unplaced = allNodes.filter((node) => !linked.has(node.id) && (showClients || node.kind !== 'client'))
    .sort((a, b) => Number(a.kind === 'client') - Number(b.kind === 'client') || naturally(nameOf(a), nameOf(b)))

  const { positions, width, height } = placeTree(nodes, roots)
  return { nodes, order, roots, placed: new Set(shownAs.keys()), shownAs, unplaced, extraEdges, positions, width, height }
}

/** A tidy layered layout: each subtree takes the width of its widest level, and a parent sits over the middle of its children. */
function placeTree(nodes: Map<string, MapNode>, roots: string[]) {
  const levelTop = (depth: number) => MAP_MARGIN + depth * (NODE_H + LEVEL_GAP)
  const isCombMember = (id: string) => {
    const node = nodes.get(id)!
    return node.kind === 'node' && node.collapsible === true && node.children.length === 0
  }
  const split = (id: string) => {
    const children = nodes.get(id)!.children
    return { tree: children.filter((child) => !isCombMember(child)), comb: children.filter(isCombMember) }
  }
  const combShape = (count: number) => {
    const columns = Math.ceil(count / COMB_ROWS)
    return { columns, rows: Math.ceil(count / columns), width: columns * COMB_COLUMN + (columns - 1) * SIBLING_GAP }
  }
  const widths = new Map<string, number>()
  const widthOf = (id: string): number => {
    const known = widths.get(id)
    if (known != null) return known
    const { tree, comb } = split(id)
    const parts = [...tree.map(widthOf), ...(comb.length ? [combShape(comb.length).width] : [])]
    const children = parts.reduce((sum, part) => sum + part, 0) + Math.max(0, parts.length - 1) * SIBLING_GAP
    const width = Math.max(NODE_W, children)
    widths.set(id, width)
    return width
  }

  const positions = new Map<string, Position>()
  let bottom = 0
  const place = (id: string, left: number) => {
    const node = nodes.get(id)!
    const width = widthOf(id)
    const top = levelTop(node.depth)
    positions.set(id, { x: left + width / 2, y: top + NODE_H / 2 })
    bottom = Math.max(bottom, top + NODE_H)
    const { tree, comb } = split(id)
    const parts = [...tree.map(widthOf), ...(comb.length ? [combShape(comb.length).width] : [])]
    const children = parts.reduce((sum, part) => sum + part, 0) + Math.max(0, parts.length - 1) * SIBLING_GAP
    let cursor = left + (width - children) / 2
    for (const child of tree) {
      place(child, cursor)
      cursor += widthOf(child) + SIBLING_GAP
    }
    if (comb.length) {
      const { rows } = combShape(comb.length)
      const childTop = levelTop(node.depth + 1)
      comb.forEach((child, index) => {
        const column = Math.floor(index / rows)
        const row = index % rows
        const spineX = cursor + column * (COMB_COLUMN + SIBLING_GAP) + COMB_INSET
        nodes.get(child)!.spineX = spineX
        positions.set(child, { x: spineX + COMB_STUB + NODE_W / 2, y: childTop + NODE_H / 2 + row * COMB_ROW })
        bottom = Math.max(bottom, childTop + row * COMB_ROW + NODE_H)
      })
    }
  }
  let cursor = MAP_MARGIN
  for (const root of roots) {
    place(root, cursor)
    cursor += widthOf(root) + SIBLING_GAP
  }
  return {
    positions,
    width: Math.max(NODE_W + 2 * MAP_MARGIN, cursor - SIBLING_GAP + MAP_MARGIN),
    height: Math.max(NODE_H + 2 * MAP_MARGIN, bottom + MAP_MARGIN),
  }
}

/** An orthogonal polyline with 4 px rounded corners, as an SVG path. */
export function roundedPath(points: Position[]): string {
  const pts = points.filter((point, index) => index === 0 || point.x !== points[index - 1].x || point.y !== points[index - 1].y)
  if (pts.length < 2) return ''
  let path = `M ${pts[0].x} ${pts[0].y}`
  for (let i = 1; i < pts.length - 1; i += 1) {
    const [prev, corner, next] = [pts[i - 1], pts[i], pts[i + 1]]
    const inLength = Math.hypot(corner.x - prev.x, corner.y - prev.y)
    const outLength = Math.hypot(next.x - corner.x, next.y - corner.y)
    const r = Math.min(CORNER, inLength / 2, outLength / 2)
    const before = { x: corner.x - ((corner.x - prev.x) / inLength) * r, y: corner.y - ((corner.y - prev.y) / inLength) * r }
    const after = { x: corner.x + ((next.x - corner.x) / outLength) * r, y: corner.y + ((next.y - corner.y) / outLength) * r }
    path += ` L ${before.x} ${before.y} Q ${corner.x} ${corner.y} ${after.x} ${after.y}`
  }
  const last = pts[pts.length - 1]
  return `${path} L ${last.x} ${last.y}`
}

export interface LinkRoute {
  path: string
  /** Where the label is centred: on the part of the line that belongs to this link alone. */
  label: Position
}

/** Whether a straight leg from a to b passes within 4 px of any of the nodes centred at `obstacles`. */
function legBlocked(a: Position, b: Position, obstacles: readonly Position[]) {
  return obstacles.some((o) =>
    Math.max(a.x, b.x) > o.x - NODE_W / 2 - 4 && Math.min(a.x, b.x) < o.x + NODE_W / 2 + 4
    && Math.max(a.y, b.y) > o.y - NODE_H / 2 - 4 && Math.min(a.y, b.y) < o.y + NODE_H / 2 + 4)
}

function routeClear(points: Position[], obstacles: readonly Position[]) {
  return points.every((point, i) => i === 0 || !legBlocked(points[i - 1], point, obstacles))
}

/**
 * The route of a link from a parent to a child, both given by their centres.
 * A child below its parent is reached down a shared line 16 px under the
 * parent and its own drop, where the label sits. A comb member (`spineX`) is
 * reached along the spine and its own horizontal stub. A child moved level
 * with or above its parent is reached from underneath. `lane` separates a
 * second link into the same child. With `obstacles` (a hand-arranged map),
 * every route keeps clear of those nodes where it can.
 */
export function topologyLinkRoute(
  parent: Position,
  child: Position,
  options: { spineX?: number; lane?: number; obstacles?: readonly Position[] } = {},
): LinkRoute {
  const lane = options.lane ?? 0
  const parentBottom = parent.y + NODE_H / 2
  const childTop = child.y - NODE_H / 2
  const childLeft = child.x - NODE_W / 2
  if (options.spineX != null && childLeft > options.spineX && child.y > parentBottom + BUS_DROP) {
    const bus = parentBottom + BUS_DROP
    const spine = options.spineX
    const points = [{ x: parent.x, y: parentBottom }, { x: parent.x, y: bus }, { x: spine, y: bus }, { x: spine, y: child.y }, { x: childLeft, y: child.y }]
    if (routeClear(points, options.obstacles ?? [])) return { path: roundedPath(points), label: { x: (spine + childLeft) / 2, y: child.y } }
  }
  const endX = child.x + lane * 24
  if (childTop >= parentBottom + 2 * BUS_DROP) {
    const bus = parentBottom + BUS_DROP + lane * 8
    // A link that skips rows (a second parent higher up) must not run through the nodes
    // between. It leaves the parent at the highest clear height, drops in a lane clear of
    // the nodes, crosses back at the lowest clear height and enters the child from the top
    // (or, failing that, the side). Every leg is checked against every node it could meet.
    const obstacles = (options.obstacles ?? []).filter((o) => o.y + NODE_H / 2 > parent.y && o.y - NODE_H / 2 < child.y + NODE_H)
    // Bounded, so a crowded map being dragged stays smooth; past the bound the top entry is used.
    let budget = 4000
    const across = (a: Position, b: Position) => {
      budget -= 1
      return obstacles.some((o) =>
        Math.max(a.x, b.x) > o.x - NODE_W / 2 - 4 && Math.min(a.x, b.x) < o.x + NODE_W / 2 + 4
        && Math.max(a.y, b.y) > o.y - NODE_H / 2 - 4 && Math.min(a.y, b.y) < o.y + NODE_H / 2 + 4)
    }
    const from = { x: parent.x, y: parentBottom }
    const clear = (points: Position[]) => points.every((point, i) => i === 0 || !across(points[i - 1], point))
    if (!clear([from, { x: parent.x, y: bus }, { x: endX, y: bus }, { x: endX, y: childTop }])) {
      // Gaps beside the nodes in the route's rows are the only heights worth trying, and lanes
      // just clear of a node's side the only columns; nearer columns are tried first. A leg
      // found blocked rules out every route that shares it.
      const gaps = [...new Set(obstacles.flatMap((o) => [o.y - NODE_H / 2 - 8, o.y + NODE_H / 2 + 8]))]
        .filter((y) => y > parentBottom && y < childTop)
      const departures = [bus, ...gaps].sort((p, q) => p - q).filter((y) => !across(from, { x: parent.x, y }))
      const returns = [childTop - BUS_DROP, ...gaps].sort((p, q) => q - p)
        .filter((y) => !across({ x: endX, y }, { x: endX, y: childTop }))
      const gutter = 16 + lane * 8
      const lanes = [...new Set([endX, parent.x, ...obstacles.flatMap((o) => [o.x - NODE_W / 2 - gutter, o.x + NODE_W / 2 + gutter])])]
        .sort((p, q) => Math.abs(p - endX) - Math.abs(q - endX))
      const backRun = new Map<string, boolean>()
      const backClear = (x: number, y: number) => {
        const key = `${x} ${y}`
        if (!backRun.has(key)) backRun.set(key, !across({ x, y }, { x: endX, y }))
        return backRun.get(key)
      }
      search: for (const out of departures) {
        for (const x of lanes) {
          if (budget <= 0) break search
          if (across({ x: parent.x, y: out }, { x, y: out })) continue
          for (const back of returns) {
            if (budget <= 0) break search
            if (back <= out || !backClear(x, back) || across({ x, y: out }, { x, y: back })) continue
            const legs = [{ x: parent.x, y: out }, { x, y: out }, { x, y: back }, { x: endX, y: back }, { x: endX, y: childTop }]
            // Labelled on a run through a clear gap: the run back across, else the run out.
            return { path: roundedPath([from, ...legs]), label: x !== endX ? { x: (x + endX) / 2, y: back } : x !== parent.x ? { x: (x + parent.x) / 2, y: out } : { x, y: (out + back) / 2 } }
          }
          if (Math.abs(x - child.x) < NODE_W / 2) continue
          const edge = child.x + (x > child.x ? NODE_W / 2 : -NODE_W / 2)
          const side = [{ x, y: out }, { x, y: child.y }, { x: edge, y: child.y }]
          if (clear(side)) return { path: roundedPath([from, { x: parent.x, y: out }, ...side]), label: { x, y: (out + child.y) / 2 } }
        }
      }
      // Nothing is wholly clear (a crowded hand-arranged map): enter from the top through the gap.
      const back = childTop - BUS_DROP
      const x = lanes.find((l) => l !== endX) ?? endX
      return { path: roundedPath([from, { x: parent.x, y: bus }, { x, y: bus }, { x, y: back }, { x: endX, y: back }, { x: endX, y: childTop }]), label: { x: (x + endX) / 2, y: back } }
    }
    // Every drop is labelled at the same height, so the labels of siblings line up. A second
    // link into the same child (a lane) is labelled on its own horizontal run instead, or,
    // when that run is too short, lower on its own drop.
    const run = Math.abs(parent.x - endX)
    const label = lane === 0 ? { x: endX, y: (bus + childTop) / 2 }
      : run > NODE_W ? { x: (parent.x + endX) / 2, y: bus }
      : { x: endX, y: (bus + childTop) / 2 + 16 * lane }
    return {
      path: roundedPath([{ x: parent.x, y: parentBottom }, { x: parent.x, y: bus }, { x: endX, y: bus }, { x: endX, y: childTop }]),
      label,
    }
  }
  // Level with or above the parent: underneath both, below any node in the way, else over the top of both.
  const obstacles = options.obstacles ?? []
  const startY = Math.max(parentBottom, child.y + NODE_H / 2) + BUS_DROP + Math.abs(lane) * 8
  const left = Math.min(parent.x, endX)
  const right = Math.max(parent.x, endX)
  const inSpan = obstacles.filter((o) => o.x + NODE_W / 2 + 4 > left && o.x - NODE_W / 2 - 4 < right)
  const unders = [startY, ...inSpan.map((o) => o.y + NODE_H / 2 + 8 + Math.abs(lane) * 8)].filter((y) => y >= startY).sort((p, q) => p - q)
  for (const under of unders) {
    const points = [{ x: parent.x, y: parentBottom }, { x: parent.x, y: under }, { x: endX, y: under }, { x: endX, y: child.y + NODE_H / 2 }]
    if (routeClear(points, obstacles)) return { path: roundedPath(points), label: { x: (parent.x + endX) / 2, y: under } }
  }
  const over = Math.min(parent.y, child.y) - NODE_H / 2 - BUS_DROP - Math.abs(lane) * 8
  const top = [{ x: parent.x, y: parent.y - NODE_H / 2 }, { x: parent.x, y: over }, { x: endX, y: over }, { x: endX, y: childTop }]
  if (over > 0 && routeClear(top, obstacles)) return { path: roundedPath(top), label: { x: (parent.x + endX) / 2, y: over } }
  return {
    path: roundedPath([{ x: parent.x, y: parentBottom }, { x: parent.x, y: startY }, { x: endX, y: startY }, { x: endX, y: child.y + NODE_H / 2 }]),
    label: { x: (parent.x + endX) / 2, y: startY },
  }
}

/** The ids from a map node up to its root, the node first. */
export function pathToRoot(map: TopologyMap, id: string): string[] {
  const path: string[] = []
  for (let at: string | null | undefined = id; at && !path.includes(at); at = map.nodes.get(at)?.parent) path.push(at)
  return path
}

// ---- the shared layout's bounds, and the arrangements browsers kept before it ----

const maxCoordinate = 20_000
const maxNodes = 2_000
const maxIDLength = 512
const maxJSONBytes = 1_000_000

/**
 * The layout's size as the controller stores it: JSON.stringify's UTF-8, except that Go writes U+2028 and U+2029 as
 * six-byte escapes where JSON.stringify writes the three-byte characters.
 */
export function topologyLayoutBytes(positions: SavedPositions): number {
  const text = JSON.stringify(positions)
  return new TextEncoder().encode(text).length + 3 * (text.match(/[\u2028\u2029]/g)?.length ?? 0)
}

/**
 * Why the controller would refuse this layout, or null. The same bounds, measured the same way, as
 * `internal/store.ValidateTopologyLayout` (cases shared in internal/store/testdata/topology_layout_bounds.json):
 * at most 2,000 nodes; ids of 1 to 512 UTF-16 code units with no control character; coordinates from 0 to 20,000;
 * at most 1,000,000 bytes as stored (`topologyLayoutBytes`).
 */
export function topologyLayoutProblem(positions: SavedPositions): string | null {
  const entries = Object.entries(positions)
  if (entries.length > maxNodes) return `The shared layout can hold at most ${maxNodes.toLocaleString('en')} nodes.`
  for (const [id, { x, y }] of entries) {
    if (!id || id.length > maxIDLength || /\p{Cc}/u.test(id)) return `A node id must be 1 to ${maxIDLength} printable characters.`
    if (![x, y].every((value) => typeof value === 'number' && Number.isFinite(value) && value >= 0 && value <= maxCoordinate)) {
      return `Positions must be from 0 to ${maxCoordinate.toLocaleString('en')}.`
    }
  }
  if (topologyLayoutBytes(positions) > maxJSONBytes) {
    return 'The shared layout can be at most 1,000,000 bytes.'
  }
  return null
}

/**
 * Before layouts were shared (owner decision D28: one per site), each browser kept its own arrangement, keyed by
 * origin, account and mode (the controller slot in the key was always empty: earlier releases never filled it, so a
 * controller replaced at the same address, with an account of the same id and name, reads the same copy). Version 2
 * is the arrangement of the current geometry. Version 1 was made for 224 by 92 px nodes: its nodes were larger than
 * today's, so the same centres never overlap, and its placed nodes are moved over at the same centres (its unplaced
 * entries, kept beside the canvas, are not). A browser's arrangement becomes the shared one only by the reader's
 * choice. The copy moved is removed only once the shared layout has been saved from it, or the reader removes it;
 * and then only if it is still exactly the text that was read. A version 1 copy behind a version 2 one is another
 * arrangement: it is left alone, and offered once the version 2 copy is gone.
 */
export interface BrowserLayout {
  /** The key the positions were read from, and its exact text. */
  copy: { key: string; raw: string }
  version: 1 | 2
  /** The positions that can be moved over, kept within the drawing. */
  positions: SavedPositions
  /** How many entries could not be moved. */
  skipped: number
  /** Those entries, as read: once the rest is moved, they are all the browser keeps, so nothing is offered twice. */
  rest: Record<string, unknown>
}

function legacyKey(version: 1 | 2, userKey: string, mode: string) {
  return `oonfeewrt:topology-layout:v${version}:${JSON.stringify([window.location.origin, '', userKey, mode])}`
}

function parseLegacyPositions(raw: string, version: 1 | 2): { positions: SavedPositions; skipped: number; rest: Record<string, unknown> } | null {
  let value: unknown
  try {
    value = JSON.parse(raw)
  } catch {
    return null
  }
  if (!value || typeof value !== 'object' || Array.isArray(value)) return null
  const positions: SavedPositions = {}
  const rest: Record<string, unknown> = {}
  let skipped = 0
  for (const [id, item] of Object.entries(value)) {
    const { x, y, unplaced } = (item && typeof item === 'object' ? item : {}) as Partial<Position> & { unplaced?: unknown }
    const usable = typeof x === 'number' && Number.isFinite(x) && x >= 0 && x <= maxCoordinate
      && typeof y === 'number' && Number.isFinite(y) && y >= 0 && y <= maxCoordinate
      && (version === 2 || unplaced === false)
    if (!usable || !id || id.length > maxIDLength || /\p{Cc}/u.test(id)) {
      skipped++
      rest[id] = item
      continue
    }
    positions[id] = constrainTopologyPosition({ x, y })
  }
  return { positions, skipped, rest }
}

/**
 * The arrangement this browser kept for this account and mode, or null. Never read without an account. A copy with
 * nothing that can be moved is left as it is and not offered.
 */
export function readBrowserLayout(userKey?: string, mode = 'current'): BrowserLayout | null {
  if (!userKey) return null
  let found: BrowserLayout | null = null
  for (const version of [2, 1] as const) {
    const key = legacyKey(version, userKey, mode)
    let raw: string | null = null
    try {
      raw = localStorage.getItem(key)
    } catch {
      return null
    }
    if (raw == null) continue
    if (found) break
    const parsed = parseLegacyPositions(raw, version)
    if (parsed && Object.keys(parsed.positions).length > 0) found = { copy: { key, raw }, version, ...parsed }
  }
  return found
}

/** What removing the browser's copy did. */
export type BrowserLayoutRemoval = 'removed' | 'kept-partial' | 'kept-changed' | 'kept-denied'

/**
 * Removes the copy a confirmed save (or the reader) moved, but only while it still holds the text that was read: a
 * copy another tab changed meanwhile is newer than what was saved, and stays whole. After a save, entries that could
 * not be moved stay, rewritten as the copy's only content; the reader's removal takes them too. Another tab writing
 * between the comparison and the removal is not excluded: browser storage has no transaction.
 */
export function removeBrowserLayout(layout: BrowserLayout, chosen = false): BrowserLayoutRemoval {
  const keepRest = layout.skipped > 0 && !chosen
  try {
    if (localStorage.getItem(layout.copy.key) !== layout.copy.raw) return 'kept-changed'
    if (keepRest) localStorage.setItem(layout.copy.key, JSON.stringify(layout.rest))
    else localStorage.removeItem(layout.copy.key)
    if (!keepRest && localStorage.getItem(layout.copy.key) != null) return 'kept-denied'
  } catch {
    return 'kept-denied'
  }
  return keepRest ? 'kept-partial' : 'removed'
}

/** A moved node stays whole inside the drawing's margin; the drawing grows to the right and down to hold it. */
export function constrainTopologyPosition(position: Position): Position {
  return {
    x: Math.round(Math.max(MAP_MARGIN + NODE_W / 2, Math.min(maxCoordinate, position.x))),
    y: Math.round(Math.max(MAP_MARGIN + NODE_H / 2, Math.min(maxCoordinate, position.y))),
  }
}
