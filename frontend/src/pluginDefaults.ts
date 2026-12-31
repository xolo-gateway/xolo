import type { NodeTypeDescriptor, PipelineGraph } from './types'

/** newPluginConfig returns the configuration a plugin node starts with, as
 *  node data: the settings whose schema gives an "x-new-node" value. It is not
 *  their "default", which the nodes saved without the setting keep: a plugin
 *  can so choose a safer value for new nodes without changing existing ones. */
export function newPluginConfig(configSchema: string | undefined): { config?: Record<string, unknown> } {
  if (!configSchema) return {}
  let properties: Record<string, { 'x-new-node'?: unknown }>
  try {
    properties = JSON.parse(configSchema)?.properties ?? {}
  } catch {
    return {}
  }
  const config: Record<string, unknown> = {}
  for (const [name, property] of Object.entries(properties)) {
    if (property?.['x-new-node'] !== undefined) config[name] = property['x-new-node']
  }
  return Object.keys(config).length > 0 ? { config } : {}
}

/** withNewPluginConfig gives the plugin nodes a graph adds to a pipeline the
 *  same starting values as the ones placed by hand, under the settings the
 *  graph already gives them. A node is one of the pipeline when existing holds
 *  its ID under the same plugin, as in ownPluginNodes. */
export function withNewPluginConfig(
  graph: PipelineGraph,
  existing: { id: string; data?: unknown }[],
  descriptors: NodeTypeDescriptor[]
): PipelineGraph {
  const pluginOf = (data: unknown) => (data as { pluginName?: string } | undefined)?.pluginName
  return {
    ...graph,
    nodes: graph.nodes.map(node => {
      if (node.type !== 'plugin' || existing.some(n => n.id === node.id && pluginOf(n.data) === pluginOf(node.data))) return node
      const data = (node.data ?? {}) as { pluginName?: string; config?: Record<string, unknown> }
      const { config } = newPluginConfig(descriptors.find(d => d.type === 'plugin' && d.pluginName === data.pluginName)?.configSchema)
      return config ? { ...node, data: { ...data, config: { ...config, ...data.config } } } : node
    }),
  }
}
