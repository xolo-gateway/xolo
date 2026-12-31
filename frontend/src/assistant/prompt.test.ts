import assert from 'node:assert/strict'
import { test } from 'node:test'
import type { NodeTypeDescriptor } from '../types'
import { systemPrompt } from './prompt.ts'

const guard: NodeTypeDescriptor = {
  type: 'plugin',
  pluginName: 'guard',
  label: 'guard',
  description: 'Judges a request.',
  inputPorts: [{ name: 'request', port_type: 'request', required: true, description: 'The request to judge.' }],
  outputPorts: [
    { name: 'off_scope', port_type: 'boolean', description: 'True when the request leaves the role.' },
    { name: 'mystery', port_type: 'number' },
  ],
  configSchema: '{}',
}
const note: NodeTypeDescriptor = { type: 'note', label: 'Note', description: 'Free text.', inputPorts: [], outputPorts: [] }

test('systemPrompt tells what each port carries', () => {
  const prompt = systemPrompt('virtual model', 'support', [guard, note], [])
  assert.ok(
    prompt.includes(
      [
        '## plugin "guard"',
        'Judges a request.',
        '  inputs:',
        '  - request: request, required. The request to judge.',
        '  outputs:',
        '  - off_scope: boolean. True when the request leaves the role.',
        '  - mystery: number',
        '  settings in nodes/guard.json',
        '',
        '## note',
        'Free text.',
        '  inputs: none',
        '  outputs: none',
        '  no settings',
      ].join('\n')
    ),
    prompt
  )
})
