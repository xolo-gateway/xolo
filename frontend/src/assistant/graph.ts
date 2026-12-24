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
const ROW = 150

/**
 * placeNodes gives a position to the nodes that have none, to the right of
 * what feeds them and clear of the others: the agent works on the graph, not
 * on the drawing. The others stay where the member put them.
 */
export function placeNodes(graph: PipelineGraph): PipelineGraph {
  const positions = new Map<string, { x: number; y: number }>()
  for (const { id, position } of graph.nodes) {
    if (Number.isFinite(position?.x) && Number.isFinite(position?.y)) positions.set(id, position)
  }
  const free = (x: number, y: number) =>
    [...positions.values()].every(p => Math.abs(p.x - x) >= COLUMN - 20 || Math.abs(p.y - y) >= ROW - 10)

  const place = (id: string, path: Set<string>): { x: number; y: number } | undefined => {
    const known = positions.get(id)
    if (known || path.has(id)) return known
    path.add(id)
    const sources = graph.edges
      .filter(e => e.target === id)
      .map(e => place(e.source, path))
      .filter(p => p !== undefined)
    const x = sources.length > 0 ? Math.max(...sources.map(p => p.x)) + COLUMN : 80
    let y = sources.length > 0 ? Math.min(...sources.map(p => p.y)) : 200
    while (!free(x, y)) y += ROW
    const position = { x, y }
    positions.set(id, position)
    return position
  }
  return { ...graph, nodes: graph.nodes.map(n => ({ ...n, position: place(n.id, new Set())! })) }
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

/** nodeTypeFile names the file describing a node type in the workspace. */
export function nodeTypeFile(type: NodeTypeDescriptor): string {
  return `nodes/${type.pluginName ?? type.type}.json`
}
