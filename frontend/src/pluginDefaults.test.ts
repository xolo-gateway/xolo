import assert from 'node:assert/strict'
import { test } from 'node:test'
import { newPluginConfig } from './pluginDefaults.ts'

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
