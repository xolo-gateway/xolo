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
  /** Links added or removed. */
  links: number
}

export function compareGraphs(before: PipelineGraph, after: PipelineGraph): GraphChanges {
  // Moving a node changes nothing it does.
  const content = (n: PipelineNode) => JSON.stringify([n.type, sorted(n.data ?? {})])
  const old = new Map(before.nodes.map(n => [n.id, content(n)]))
  const now = new Set(after.nodes.map(n => n.id))
  const link = (e: PipelineGraph['edges'][number]) => JSON.stringify([e.source, e.sourcePort, e.target, e.targetPort])
  const oldLinks = new Set(before.edges.map(link))
  const newLinks = new Set(after.edges.map(link))
  return {
    added: after.nodes.filter(n => !old.has(n.id)).map(n => n.id),
    removed: before.nodes.filter(n => !now.has(n.id)).map(n => n.id),
    modified: after.nodes.filter(n => old.has(n.id) && old.get(n.id) !== content(n)).map(n => n.id),
    links: [...newLinks].filter(l => !oldLinks.has(l)).length + [...oldLinks].filter(l => !newLinks.has(l)).length,
  }
}

export function isUnchanged(changes: GraphChanges): boolean {
  return changes.added.length + changes.removed.length + changes.modified.length + changes.links === 0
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

const COLUMN = 280
const GAP = 40

type Point = { x: number; y: number }

/**
 * placeNodes draws a proposal over the canvas it replaces: the agent works on
 * the graph, and the places it gives are not worth keeping. The nodes of the
 * canvas stay where they are and the new ones go to the right of what feeds
 * them, clear of the others. When most of the graph is new, all of it is laid
 * out in columns, following the links. height tells the room a node takes.
 */
export function placeNodes(graph: PipelineGraph, canvas: PipelineGraph, height: (node: PipelineNode) => number): PipelineGraph {
  const places = new Map(canvas.nodes.map(n => [n.id, n.position]))
  const kept = graph.nodes.filter(n => places.has(n.id))
  const positions = graph.nodes.length - kept.length > kept.length ? layout(graph, height) : insert(graph, places, height)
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

function layout(graph: PipelineGraph, height: (node: PipelineNode) => number): Map<string, Point> {
  const column = columns(graph)
  const positions = new Map<string, Point>()
  for (const index of new Set(column.values())) {
    const nodes = graph.nodes.filter(n => column.get(n.id) === index)
    const total = nodes.reduce((sum, n) => sum + height(n) + GAP, -GAP)
    // The columns share their middle, which keeps the links short.
    let y = 200 - total / 2
    for (const node of nodes) {
      positions.set(node.id, { x: 80 + index * COLUMN, y: Math.round(y) })
      y += height(node) + GAP
    }
  }
  return positions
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
