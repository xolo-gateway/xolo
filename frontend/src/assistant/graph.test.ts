import assert from 'node:assert/strict'
import { test } from 'node:test'
import type { PipelineGraph, PipelineNode } from '../types.ts'
import { compareGraphs, placeNodes, unknownModels } from './graph.ts'

const node = (id: string, rest: Partial<PipelineNode> = {}): PipelineNode => ({ id, type: 'note', position: { x: 0, y: 0 }, ...rest })
const edge = (source: string, target: string) => ({ id: `${source}-${target}`, source, sourcePort: 'o', target, targetPort: 'i' })

test('compareGraphs tells what a proposal changes, not what it moves', () => {
  const before: PipelineGraph = {
    nodes: [node('a', { data: { x: 1, y: { b: 1, c: 2 } } }), node('b', { data: { x: 1 } }), node('gone')],
    edges: [edge('a', 'b'), edge('b', 'gone')],
  }
  const after: PipelineGraph = {
    nodes: [node('a', { position: { x: 9, y: 9 }, data: { y: { c: 2, b: 1 }, x: 1 } }), node('b', { data: { x: 2 } }), node('new')],
    edges: [{ ...edge('a', 'b'), id: 'other' }, edge('b', 'new')],
  }
  assert.deepEqual(compareGraphs(before, after), { added: ['new'], removed: ['gone'], modified: ['b'], links: 2 })
})

test('placeNodes places the new nodes only, clear of the others', () => {
  const bare = (id: string) => ({ id, type: 'note' }) as PipelineNode
  const placed = placeNodes({
    nodes: [node('gen', { position: { x: 80, y: 200 } }), node('sink', { position: { x: 360, y: 200 } }), bare('p'), bare('q'), bare('alone')],
    edges: [edge('gen', 'p'), edge('p', 'q'), edge('q', 'p')],
  }).nodes
  assert.deepEqual(placed[0].position, { x: 80, y: 200 })
  assert.deepEqual(placed[1].position, { x: 360, y: 200 })
  const seen = new Set(placed.map(n => `${n.position.x},${n.position.y}`))
  assert.equal(seen.size, placed.length, 'no two nodes at the same place')
  assert.ok(placed[2].position.x > 80 || placed[3].position.x > 80, 'to the right of what feeds them')
})

test('unknownModels names the models the pipeline cannot call', () => {
  const graph: PipelineGraph = {
    nodes: [
      node('m', { type: 'model', data: { proxyName: 'gpt' } }),
      node('p', { type: 'model', data: { passthrough: true, proxyName: 'x' } }),
      node('r', { type: 'model_ref', data: { proxyName: 'nope' } }),
      node('f', { type: 'model_fallback', data: { models: ['gpt', 'gone', ''] } }),
    ],
    edges: [],
  }
  assert.deepEqual(unknownModels(graph, [{ proxyName: 'gpt', id: '1', kind: 'model' }]), [
    'r: there is no model named "nope"; see models.json',
    'f: there is no model named "gone"; see models.json',
  ])
})
