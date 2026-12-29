import type { NodeTypeDescriptor, PipelineGraph, PipelineModelOption, PipelineNode } from '../types'

/** The settings of a script-processor node, when a node is one. */
export function scriptConfig(node: PipelineNode): { script?: string } | null {
  const data = node.data as { pluginName?: string; config?: { script?: string } } | undefined
  return node.type === 'plugin' && data?.pluginName === 'script-processor' ? (data.config ?? {}) : null
}

/** withScript returns a script-processor node with its script replaced, or taken out. */
export function withScript(node: PipelineNode, script: string | undefined): PipelineNode {
  const { script: _previous, ...config } = scriptConfig(node) ?? {}
  return { ...node, data: { ...node.data, config: script === undefined ? config : { ...config, script } } }
}

/** What a proposal changes, by node ID. */
export interface GraphChanges {
  added: string[]
  removed: string[]
  modified: string[]
  /** Nodes of the graph that only moved. */
  moved: string[]
  /** Links added or removed. */
  links: number
}

export function compareGraphs(before: PipelineGraph, after: PipelineGraph): GraphChanges {
  // Moving a node changes nothing it does.
  const content = (n: PipelineNode) => JSON.stringify([n.type, sorted(n.data ?? {})])
  const old = new Map(before.nodes.map(n => [n.id, content(n)]))
  const places = new Map(before.nodes.map(n => [n.id, n.position]))
  const now = new Set(after.nodes.map(n => n.id))
  const link = (e: PipelineGraph['edges'][number]) => JSON.stringify([e.source, e.sourcePort, e.target, e.targetPort])
  const oldLinks = new Set(before.edges.map(link))
  const newLinks = new Set(after.edges.map(link))
  return {
    added: after.nodes.filter(n => !old.has(n.id)).map(n => n.id),
    removed: before.nodes.filter(n => !now.has(n.id)).map(n => n.id),
    modified: after.nodes.filter(n => old.has(n.id) && old.get(n.id) !== content(n)).map(n => n.id),
    moved: after.nodes
      .filter(n => {
        const place = places.get(n.id)
        return place !== undefined && (place.x !== n.position?.x || place.y !== n.position?.y)
      })
      .map(n => n.id),
    links: [...newLinks].filter(l => !oldLinks.has(l)).length + [...oldLinks].filter(l => !newLinks.has(l)).length,
  }
}

export function isUnchanged(changes: GraphChanges): boolean {
  return changes.added.length + changes.removed.length + changes.modified.length + changes.links === 0
}

/** sameShape tells whether two graphs have the same nodes and the same links, whatever their settings. */
export function sameShape(before: PipelineGraph, after: PipelineGraph): boolean {
  const link = (e: PipelineGraph['edges'][number]) => JSON.stringify([e.source, e.sourcePort, e.target, e.targetPort])
  const old = new Map(before.nodes.map(n => [n.id, n.type]))
  const oldLinks = new Set(before.edges.map(link))
  const newLinks = new Set(after.edges.map(link))
  return (
    before.nodes.length === after.nodes.length &&
    after.nodes.every(n => old.get(n.id) === n.type) &&
    oldLinks.size === newLinks.size &&
    [...newLinks].every(l => oldLinks.has(l))
  )
}

/** samePlaces tells whether every node shared by two graphs sits at the same place. */
export function samePlaces(before: PipelineGraph, after: PipelineGraph): boolean {
  const places = new Map(before.nodes.map(n => [n.id, n.position]))
  return after.nodes.every(n => {
    const place = places.get(n.id)
    return place === undefined || (place.x === n.position?.x && place.y === n.position?.y)
  })
}

/** sorted orders the keys of a value, for two equal ones to print alike. */
function sorted(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(sorted)
  if (typeof value !== 'object' || value === null) return value
  return Object.fromEntries(
    Object.entries(value)
      .sort(([a], [b]) => (a < b ? -1 : 1))
      .map(([key, item]) => [key, sorted(item)])
  )
}

/**
 * layoutGraph places every node of a graph after what feeds it: each node
 * takes the column after the last of its sources, an order within the column
 * that keeps the links from crossing, and the height of what it connects to.
 * The nodes keep their ID and settings; only their position changes. height
 * and width give the room a node takes, a card of the default width when
 * width does not know it.
 */
export function layoutGraph(
  graph: PipelineGraph,
  height: (node: PipelineNode) => number,
  width?: (node: PipelineNode) => number | undefined
): PipelineGraph {
  const column = columns(graph)
  const byColumn = new Map<number, PipelineNode[]>()
  for (const node of graph.nodes) {
    const index = column.get(node.id)!
    byColumn.set(index, [...(byColumn.get(index) ?? []), node])
  }
  const indexes = [...byColumn.keys()].sort((a, b) => a - b)
  /** sources of a node, and the nodes it feeds. */
  const inbound = new Map<string, string[]>()
  const outbound = new Map<string, string[]>()
  for (const e of graph.edges ?? []) {
    inbound.set(e.target, [...(inbound.get(e.target) ?? []), e.source])
    outbound.set(e.source, [...(outbound.get(e.source) ?? []), e.target])
  }

  // The rank of a node in its column, for the barycentre of its neighbours.
  const rank = new Map<string, number>()
  const setRank = (index: number) => byColumn.get(index)!.forEach((n, i) => rank.set(n.id, i))
  indexes.forEach(setRank)
  const barycentre = (node: PipelineNode, neighbours: Map<string, string[]>): number => {
    const ranks = (neighbours.get(node.id) ?? [])
      .filter(id => column.has(id))
      .map(id => rank.get(id)!)
    if (ranks.length === 0) return rank.get(node.id)!
    return ranks.reduce((sum, r) => sum + r, 0) / ranks.length
  }
  /** A sweep orders each column by the mean rank of its neighbours, in or out. */
  const sweep = (order: number[], neighbours: Map<string, string[]>) => {
    for (const index of order) {
      const nodes = byColumn.get(index)!
      byColumn.set(
        index,
        [...nodes].sort((a, b) => barycentre(a, neighbours) - barycentre(b, neighbours))
      )
      setRank(index)
    }
  }
  // Four sweeps, right then left: the order settles on the links.
  for (let pass = 0; pass < 4; pass++) {
    sweep(indexes.slice(1), inbound)
    sweep([...indexes].reverse().slice(1), outbound)
  }

  // The middle of a node in its column, as the layout goes.
  const centre = new Map<string, number>()
  const median = (values: number[]): number => {
    const sorted = [...values].sort((a, b) => a - b)
    const middle = Math.floor(sorted.length / 2)
    return sorted.length % 2 === 0 ? (sorted[middle - 1] + sorted[middle]) / 2 : sorted[middle]
  }
  /**
   * stack gives each node of a column the height it wants, pushed down until
   * it clears the one before it: the order of the column is kept.
   */
  const stack = (index: number, neighbours: Map<string, string[]>): void => {
    let bottom = -Infinity
    for (const node of byColumn.get(index)!) {
      const wanted = (neighbours.get(node.id) ?? [])
        .filter(id => centre.has(id))
        .map(id => centre.get(id)!)
      const known = centre.get(node.id)
      const top =
        wanted.length > 0
          ? median(wanted) - height(node) / 2
          : known !== undefined
            ? // No neighbour on this side: stay where the other pass put it.
              known - height(node) / 2
            : Number.isFinite(bottom)
              ? bottom + GAP
              : 0
      const y = Number.isFinite(bottom) ? Math.max(top, bottom + GAP) : top
      centre.set(node.id, y + height(node) / 2)
      bottom = y + height(node)
    }
  }
  // Down after the sources, up after the targets, down again: the columns
  // settle on each other, starting from the first one.
  for (const index of indexes) stack(index, inbound)
  for (const index of [...indexes].reverse()) stack(index, outbound)
  for (const index of indexes) stack(index, inbound)

  const positions = new Map<string, Point>()
  // A column leaves room for its widest card: 280px by default, more when a
  // card is wider.
  let x = 80
  for (const index of indexes) {
    for (const node of byColumn.get(index)!) {
      positions.set(node.id, {
        x,
        y: Math.round(centre.get(node.id)! - height(node) / 2),
      })
    }
    x += Math.max(COLUMN, ...byColumn.get(index)!.map(n => (width?.(n) ?? COLUMN - GAP) + GAP))
  }
  return { ...graph, nodes: graph.nodes.map(n => ({ ...n, position: positions.get(n.id) ?? n.position })) }
}

const COLUMN = 280
const GAP = 40

type Point = { x: number; y: number }

/** hasPositions tells whether every node of a graph has a place on the canvas. */
export function hasPositions(graph: PipelineGraph): boolean {
  return graph.nodes.every(n => Number.isFinite(n.position?.x) && Number.isFinite(n.position?.y))
}

/**
 * placeProposal places a proposal on the canvas: its own places when the agent
 * laid it out and every node has one, the canvas and the links otherwise.
 */
export function placeProposal(
  graph: PipelineGraph,
  canvas: PipelineGraph,
  height: (node: PipelineNode) => number,
  laidOut: boolean,
  width?: (node: PipelineNode) => number | undefined
): PipelineGraph {
  return laidOut && hasPositions(graph) ? graph : placeNodes(graph, canvas, height, width)
}

/** restorePlaces puts the nodes of a canvas back where places says, by ID; the others stay. */
export function restorePlaces<T extends { id: string; position: Point }>(nodes: T[], places: Record<string, Point>): T[] {
  return nodes.map(n => (places[n.id] ? { ...n, position: places[n.id] } : n))
}

/**
 * placeNodes draws a proposal over the canvas it replaces: the agent works on
 * the graph, and the places it gives are not worth keeping. The nodes of the
 * canvas stay where they are and the new ones go to the right of what feeds
 * them, clear of the others. When most of the graph is new, all of it is laid
 * out in columns, following the links. height tells the room a node takes.
 */
export function placeNodes(
  graph: PipelineGraph,
  canvas: PipelineGraph,
  height: (node: PipelineNode) => number,
  width?: (node: PipelineNode) => number | undefined
): PipelineGraph {
  const places = new Map(canvas.nodes.map(n => [n.id, n.position]))
  const kept = graph.nodes.filter(n => places.has(n.id))
  if (graph.nodes.length - kept.length > kept.length) return layoutGraph(graph, height, width)
  const positions = insert(graph, places, height)
  return { ...graph, nodes: graph.nodes.map(n => ({ ...n, position: positions.get(n.id)! })) }
}

/** columns gives each node the column after the last of what feeds it. */
function columns(graph: PipelineGraph): Map<string, number> {
  const column = new Map<string, number>()
  const visit = (id: string, path: Set<string>): number => {
    const known = column.get(id)
    if (known !== undefined) return known
    // A cycle is refused before a graph is proposed: this only ends the walk.
    if (path.has(id)) return 0
    const next = new Set(path).add(id)
    const sources = graph.edges.filter(e => e.target === id).map(e => visit(e.source, next))
    const result = sources.length > 0 ? Math.max(...sources) + 1 : 0
    column.set(id, result)
    return result
  }
  for (const node of graph.nodes) visit(node.id, new Set())
  // A node nothing feeds, such as a model reference, sits by what it feeds.
  for (const node of graph.nodes) {
    if (node.type === 'generator' || graph.edges.some(e => e.target === node.id)) continue
    const targets = graph.edges.filter(e => e.source === node.id).map(e => column.get(e.target) ?? 0)
    if (targets.length > 0) column.set(node.id, Math.max(0, Math.min(...targets) - 1))
  }
  return column
}

function insert(graph: PipelineGraph, places: Map<string, Point>, height: (node: PipelineNode) => number): Map<string, Point> {
  const byId = new Map(graph.nodes.map(n => [n.id, n]))
  const positions = new Map<string, Point>()
  for (const { id } of graph.nodes) {
    const place = places.get(id)
    if (place) positions.set(id, place)
  }
  const column = columns(graph)
  const added = graph.nodes.filter(n => !positions.has(n.id)).sort((a, b) => column.get(a.id)! - column.get(b.id)!)
  for (const node of added) {
    const near = (from: 'source' | 'target', to: 'source' | 'target') =>
      graph.edges.flatMap(e => (e[to] === node.id && positions.has(e[from]) ? [positions.get(e[from])!] : []))
    const sources = near('source', 'target')
    const targets = near('target', 'source')
    const x =
      sources.length > 0
        ? Math.max(...sources.map(p => p.x)) + COLUMN
        : targets.length > 0
          ? Math.min(...targets.map(p => p.x)) - COLUMN
          : 80
    let y = Math.min(...(sources.length > 0 ? sources : targets).map(p => p.y), Infinity)
    if (!Number.isFinite(y)) y = 200
    // Down, until no node is in the way.
    for (;;) {
      const blocking = [...positions].find(
        ([id, p]) => Math.abs(p.x - x) < COLUMN - 20 && y < p.y + height(byId.get(id)!) + GAP && p.y < y + height(node) + GAP
      )
      if (!blocking) break
      y = blocking[1].y + height(byId.get(blocking[0])!) + GAP
    }
    positions.set(node.id, { x, y })
  }
  return positions
}

/** nodeHeight estimates the height of a node on the canvas, by its ports. */
export function nodeHeight(node: PipelineNode, types: NodeTypeDescriptor[]): number {
  const plugin = (node.data as { pluginName?: string } | undefined)?.pluginName
  const type = types.find(t => t.type === node.type && (node.type !== 'plugin' || t.pluginName === plugin))
  const ports = Math.max(type?.inputPorts.length ?? 1, type?.outputPorts.length ?? 1, 1)
  return 80 + ports * 22
}

/**
 * unknownModels tells the models a graph names that its pipeline cannot call:
 * the validation knows the graph, not the models of the organization.
 */
export function unknownModels(graph: PipelineGraph, options: PipelineModelOption[]): string[] {
  const known = new Set(options.map(o => o.proxyName))
  const problems: string[] = []
  for (const node of graph.nodes) {
    const data = (node.data ?? {}) as { proxyName?: string; passthrough?: boolean; models?: string[] }
    const names =
      node.type === 'model_fallback'
        ? (data.models ?? [])
        : (node.type === 'model' && !data.passthrough) || node.type === 'model_ref'
          ? [data.proxyName ?? '']
          : []
    for (const name of names) {
      if (name && !known.has(name)) problems.push(`${node.id}: there is no model named "${name}"; see models.json`)
    }
  }
  return problems
}

/**
 * renameNodes gives nodes their new name in renamed, unless another node of the
 * graph has it. It returns the names changed too.
 */
export function renameNodes(graph: PipelineGraph, renamed: Map<string, string>): { graph: PipelineGraph; names: Array<[string, string]> } {
  const ids = new Set(graph.nodes.map(n => n.id))
  const names = [...renamed].filter(([from, to]) => ids.has(from) && !ids.has(to))
  const changed = new Map(names)
  const name = (id: string) => changed.get(id) ?? id
  return {
    graph: {
      nodes: graph.nodes.map(n => ({ ...n, id: name(n.id) })),
      edges: (graph.edges ?? []).map(e => ({ ...e, source: name(e.source), target: name(e.target) })),
    },
    names,
  }
}

/** nodeTypeFile names the file describing a node type in the workspace. */
export function nodeTypeFile(type: NodeTypeDescriptor): string {
  return `nodes/${type.pluginName ?? type.type}.json`
}
