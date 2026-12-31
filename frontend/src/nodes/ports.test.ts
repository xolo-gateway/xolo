import assert from 'node:assert/strict'
import { test } from 'node:test'
import type { NodeTypeDescriptor } from '../types'
import { builtinPorts, pluginPorts } from './ports.ts'

const desc: NodeTypeDescriptor = {
  type: 'plugin',
  pluginName: 'fuzzy',
  label: 'fuzzy',
  description: '',
  inputPorts: [{ name: 'complexity', port_type: 'number', description: 'How hard the request is.' }],
  outputPorts: [{ name: 'power', port_type: 'number', description: 'The power to use.' }],
}

test('the ports keep the description of the catalog', () => {
  assert.equal(pluginPorts({ pluginName: 'fuzzy' }, desc).outputs[0].description, 'The power to use.')
  assert.equal(builtinPorts({}, desc).inputs[0].description, 'How hard the request is.')
})

test('a port the settings declare is described when the catalog knows it', () => {
  const config = { inputs: [{ name: 'complexity' }, { name: 'mood' }] }
  assert.deepEqual(
    pluginPorts({ pluginName: 'fuzzy', config }, desc).inputs.map(p => p.description),
    ['How hard the request is.', undefined]
  )
})
