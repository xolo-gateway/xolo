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
