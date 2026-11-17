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
const confidenceRank: Record<Confidence, number> = { measured: 0, inferred: 1, ambiguous: 2 }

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

/**
 * The route of a link from a parent to a child, both given by their centres.
 * A child below its parent is reached down a shared line 16 px under the
 * parent and its own drop, where the label sits. A comb member (`spineX`) is
 * reached along the spine and its own horizontal stub. A child moved level
 * with or above its parent is reached from underneath. `lane` separates a
 * second link into the same child.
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
    return {
      path: roundedPath([{ x: parent.x, y: parentBottom }, { x: parent.x, y: bus }, { x: spine, y: bus }, { x: spine, y: child.y }, { x: childLeft, y: child.y }]),
      label: { x: (spine + childLeft) / 2, y: child.y },
    }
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
  const under = Math.max(parentBottom, child.y + NODE_H / 2) + BUS_DROP + Math.abs(lane) * 8
  return {
    path: roundedPath([{ x: parent.x, y: parentBottom }, { x: parent.x, y: under }, { x: endX, y: under }, { x: endX, y: child.y + NODE_H / 2 }]),
    label: { x: (parent.x + endX) / 2, y: under },
  }
}

/** The ids from a map node up to its root, the node first. */
export function pathToRoot(map: TopologyMap, id: string): string[] {
  const path: string[] = []
  for (let at: string | null | undefined = id; at && !path.includes(at); at = map.nodes.get(at)?.parent) path.push(at)
  return path
}

// ---- the arrangement saved in this browser ----

const maxCoordinate = 20_000

/**
 * Origin is the controller boundary; a site UUID additionally distinguishes
 * controllers restored or replaced at the same address. Never persist without
 * an authenticated account key. Current and historical arrangements are separate.
 *
 * Version 2: arrangements saved by version 1 were made for 224 by 92 px nodes
 * on a different grid, with unplaced nodes inside the canvas and every client
 * drawn on its own; they are not read, and are removed (`discardLegacyTopologyLayout`).
 */
export function topologyLayoutKey(userKey?: string, controllerKey?: string, mode = 'current') {
  return userKey
    ? `oonfeewrt:topology-layout:v2:${JSON.stringify([window.location.origin, controllerKey ?? '', userKey, mode])}`
    : null
}

/** Removes the version 1 arrangement of this account, controller and mode. */
export function discardLegacyTopologyLayout(userKey?: string, controllerKey?: string, mode = 'current') {
  if (!userKey) return
  try {
    localStorage.removeItem(`oonfeewrt:topology-layout:v1:${JSON.stringify([window.location.origin, controllerKey ?? '', userKey, mode])}`)
  } catch {
    // Storage denied: there is nothing this view can remove.
  }
}

export function parseTopologyPositions(raw: string | null): SavedPositions {
  if (!raw || raw.length > 1_000_000) return {}
  try {
    const value: unknown = JSON.parse(raw)
    if (!value || typeof value !== 'object' || Array.isArray(value)) return {}
    const entries = Object.entries(value)
    if (entries.length > 2_000) return {}
    return Object.fromEntries(entries.filter(([id, position]) => {
      if (!id || id.length > 512 || !position || typeof position !== 'object' || Array.isArray(position)) return false
      const { x, y } = position as Position
      return typeof x === 'number' && Number.isFinite(x) && x >= 0 && x <= maxCoordinate
        && typeof y === 'number' && Number.isFinite(y) && y >= 0 && y <= maxCoordinate
    }).map(([id, position]) => [id, { x: position.x, y: position.y }]))
  } catch {
    return {}
  }
}

export function readTopologyPositions(key: string | null): SavedPositions {
  if (!key) return {}
  try {
    return parseTopologyPositions(localStorage.getItem(key))
  } catch {
    return {}
  }
}

/** A moved node stays whole inside the drawing's margin; the drawing grows to the right and down to hold it. */
export function constrainTopologyPosition(position: Position): Position {
  return {
    x: Math.round(Math.max(MAP_MARGIN + NODE_W / 2, Math.min(maxCoordinate, position.x))),
    y: Math.round(Math.max(MAP_MARGIN + NODE_H / 2, Math.min(maxCoordinate, position.y))),
  }
}
