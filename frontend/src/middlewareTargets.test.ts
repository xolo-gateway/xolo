import assert from 'node:assert/strict'
import { test } from 'node:test'
import { targetNames } from './middlewareTargets.ts'
import type { PipelineModelOption } from './types.ts'

const options: PipelineModelOption[] = [
  { proxyName: 'gpt', id: '1', kind: 'model' },
  { proxyName: 'mistral', id: '2', kind: 'model' },
  { proxyName: 'router', id: '1', kind: 'virtual' },
]
const scope = { id: 'mw', enabled: true, appliesToAll: false }

test('targetNames resolves the targets by kind and ID', () => {
  assert.equal(targetNames({ ...scope, appliesToAll: true, targets: [] }, options), null)
  assert.deepEqual(targetNames({ ...scope, targets: [{ kind: 'llm', id: '1' }] }, options), new Set(['gpt']))
  assert.deepEqual(targetNames({ ...scope, targets: [{ kind: 'virtual', id: '1' }, { kind: 'llm', id: 'gone' }] }, options), new Set(['router']))
  assert.deepEqual(targetNames({ ...scope, targets: null }, options), new Set())
})
