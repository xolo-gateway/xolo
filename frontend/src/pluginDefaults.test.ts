import assert from 'node:assert/strict'
import { test } from 'node:test'
import { newPluginConfig, withNewPluginConfig } from './pluginDefaults.ts'
import type { NodeTypeDescriptor, PipelineGraph } from './types.ts'

test('a new plugin node starts with the values its schema gives new nodes', () => {
  const schema = JSON.stringify({
    properties: { on_failure: { type: 'string', 'x-new-node': 'block' }, language: { type: 'string', default: 'auto' } },
  })
  assert.deepEqual(newPluginConfig(schema), { config: { on_failure: 'block' } })
})

test('without such a value, the node starts unconfigured', () => {
  for (const schema of [undefined, '', 'not json', '{}', '{"properties":{"language":{"default":"auto"}}}']) {
    assert.deepEqual(newPluginConfig(schema), {})
  }
})

test('the plugin nodes a graph adds start with those values, and the others are left alone', () => {
  const schema = '{"properties":{"on_failure":{"x-new-node":"block"}}}'
  const descriptors = [{ type: 'plugin', pluginName: 'pseudonymizer', configSchema: schema }] as unknown as NodeTypeDescriptor[]
  const node = (id: string, config?: object, pluginName = 'pseudonymizer') => ({ id, type: 'plugin', data: { pluginName, config } })
  const graph = {
    nodes: [node('old'), node('new'), node('set', { on_failure: 'allow', language: 'fr' }), node('other', undefined, 'other')],
    edges: [],
  } as unknown as PipelineGraph
  const configs = withNewPluginConfig(graph, [node('old'), node('new', undefined, 'other')], descriptors).nodes.map(n => (n.data as { config?: object }).config)
  assert.deepEqual(configs, [undefined, { on_failure: 'block' }, { on_failure: 'allow', language: 'fr' }, undefined])
})
