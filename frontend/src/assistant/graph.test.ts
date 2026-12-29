import assert from 'node:assert/strict'
import { test } from 'node:test'
import type { PipelineGraph, PipelineNode } from '../types.ts'
import { compareGraphs, isUnchanged, layoutGraph, placeNodes, samePlaces, sameShape, unknownModels } from './graph.ts'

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
  assert.deepEqual(compareGraphs(before, after), { added: ['new'], removed: ['gone'], modified: ['b'], links: 2, moved: ['a'] })
  assert.deepEqual(compareGraphs(before, after).moved, ['a'], 'a moved node is told apart from a changed one')
})

const height = () => 100
const overlapping = (nodes: PipelineNode[]) =>
  nodes.flatMap((a, i) =>
    nodes
      .slice(i + 1)
      .filter(b => Math.abs(a.position.x - b.position.x) < 200 && Math.abs(a.position.y - b.position.y) < 100)
      .map(b => `${a.id}/${b.id}`)
  )

test('placeNodes keeps the canvas and puts a few new nodes clear of it', () => {
  const canvas: PipelineGraph = {
    nodes: [
      node('gen', { type: 'generator', position: { x: 80, y: 200 } }),
      node('llm', { position: { x: 360, y: 200 } }),
      node('sink', { position: { x: 640, y: 200 } }),
    ],
    edges: [],
  }
  // The places the agent gives do not count.
  const added = [node('p', { position: { x: 361, y: 201 } }), { id: 'ref', type: 'model_ref' } as PipelineNode]
  const { nodes } = placeNodes({ nodes: [...canvas.nodes, ...added], edges: [edge('gen', 'p'), edge('ref', 'llm')] }, canvas, height)
  assert.deepEqual(nodes.slice(0, 3).map(n => n.position), canvas.nodes.map(n => n.position))
  assert.deepEqual(nodes[3].position, { x: 360, y: 340 }, 'after what feeds it, below the node in the way')
  assert.deepEqual(overlapping(nodes), [])
})

test('placeNodes lays a graph that is mostly new out in columns', () => {
  const canvas: PipelineGraph = { nodes: [node('gen', { type: 'generator' }), node('sink')], edges: [] }
  const names = ['a', 'b', 'c', 'llm']
  const { nodes } = placeNodes(
    {
      nodes: [...canvas.nodes, ...names.map(id => node(id)), node('ref', { type: 'model_ref' })],
      edges: [edge('gen', 'a'), edge('gen', 'b'), edge('a', 'c'), edge('b', 'c'), edge('c', 'llm'), edge('ref', 'llm'), edge('gen', 'llm'), edge('llm', 'sink')],
    },
    canvas,
    height
  )
  const x = Object.fromEntries(nodes.map(n => [n.id, n.position.x]))
  assert.ok(x.gen < x.a && x.a === x.b && x.b < x.c && x.c < x.llm && x.llm < x.sink)
  assert.equal(x.ref, x.c, 'a node nothing feeds sits by what it feeds')
  assert.deepEqual(overlapping(nodes), [])
})

test('layoutGraph puts each node after what feeds it, clear of the others', () => {
  const graph: PipelineGraph = {
    nodes: [
      node('sink', { position: { x: 9, y: 9 } }),
      node('a'),
      node('b'),
      node('c'),
      node('ref', { type: 'model_ref' }),
      node('gen', { type: 'generator' }),
    ],
    edges: [edge('gen', 'a'), edge('gen', 'b'), edge('a', 'c'), edge('b', 'c'), edge('c', 'ref'), edge('ref', 'sink')],
  }
  const laid = layoutGraph(graph, height)
  const x = Object.fromEntries(laid.nodes.map(n => [n.id, n.position.x]))
  assert.ok(x.gen < x.a && x.a === x.b && x.b < x.c && x.c < x.ref && x.ref < x.sink)
  assert.deepEqual(overlapping(laid.nodes), [])
  assert.equal(laid.nodes.length, graph.nodes.length, 'no node is lost or added')
  for (const before of graph.nodes) {
    const after = laid.nodes.find(n => n.id === before.id)!
    assert.equal(after.type, before.type)
    assert.deepEqual(after.data, before.data)
  }
  assert.deepEqual(laid.edges, graph.edges)
})

test('layoutGraph gives the room a node takes, and leaves it alone when it already fits', () => {
  const graph: PipelineGraph = {
    nodes: [node('a'), node('b'), node('c')],
    edges: [edge('a', 'c'), edge('b', 'c')],
  }
  const tall = (n: PipelineNode) => (n.id === 'a' ? 300 : 100)
  const laid = layoutGraph(graph, tall)
  const y = Object.fromEntries(laid.nodes.map(n => [n.id, n.position.y]))
  assert.ok(y.b >= y.a + 300, 'b clears the taller node above it')
  assert.deepEqual(overlapping(laid.nodes), [])
  assert.deepEqual(layoutGraph(laid, tall).nodes.map(n => n.position), laid.nodes.map(n => n.position))
})

test('layoutGraph spreads the branches of a node around it', () => {
  const graph: PipelineGraph = {
    nodes: [node('gen', { type: 'generator' }), node('a'), node('b'), node('c'), node('join'), node('sink')],
    edges: [
      edge('gen', 'a'), edge('gen', 'b'), edge('gen', 'c'),
      edge('a', 'join'), edge('b', 'join'), edge('c', 'join'),
      edge('join', 'sink'),
    ],
  }
  const laid = layoutGraph(graph, height)
  const y = Object.fromEntries(laid.nodes.map(n => [n.id, n.position.y]))
  assert.ok(y.a < y.b && y.b < y.c, 'the three branches keep an order and do not stack on one row')
  assert.ok(y.gen >= y.a && y.gen <= y.c && y.sink >= y.a && y.sink <= y.c)
  assert.deepEqual(overlapping(laid.nodes), [])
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

test('isUnchanged ignores a node that moved, not one that changed', () => {
  const before: PipelineGraph = { nodes: [node('a')], edges: [] }
  assert.ok(isUnchanged(compareGraphs(before, { nodes: [node('a', { position: { x: 9, y: 9 } })], edges: [] })))
  assert.ok(!isUnchanged(compareGraphs(before, { nodes: [node('a', { data: { op: 'gt' } })], edges: [] })))
  assert.ok(!isUnchanged(compareGraphs(before, { nodes: [node('a')], edges: [edge('a', 'a')] })))
})

test('layoutGraph keeps a source level with its targets', () => {
  // Two targets: the upward pass moves the source down its column, where the
  // old downward pass alone pinned it to y = 0 whatever its targets did.
  const graph: PipelineGraph = {
    nodes: [node('gen', { type: 'generator' }), node('a'), node('b'), node('sink')],
    edges: [edge('gen', 'a'), edge('gen', 'b'), edge('a', 'sink'), edge('b', 'sink')],
  }
  const maize = layoutGraph(graph, height)
  const y = Object.fromEntries(maize.nodes.map(n => [n.id, n.position.y]))
  assert.ok(y.a !== y.b, 'the two targets are stacked in their column')
  assert.ok(y.gen > 0, 'the source follows its targets instead of being pinned at the top')
  assert.ok(y.gen >= Math.min(y.a, y.b) && y.gen <= Math.max(y.a, y.b), 'the source sits within the span of the targets it feeds')
})

test('layoutGraph leaves room for the wider cards it is told about', () => {
  const graph: PipelineGraph = {
    nodes: [node('a'), node('b'), node('sink')],
    edges: [edge('a', 'sink'), edge('b', 'sink')],
  }
  const wide = (n: PipelineNode) => (n.id === 'a' ? 480 : undefined)
  const laid = layoutGraph(graph, height, wide)
  const x = Object.fromEntries(laid.nodes.map(n => [n.id, n.position.x]))
  assert.ok(x.sink - x.a >= 480, 'the column after a wide node leaves room for it')
  assert.equal(x.a, x.b, 'the nodes of one column stay aligned')
  const plain = layoutGraph(graph, height)
  assert.deepEqual(plain.nodes.map(n => n.position.x).sort((p, q) => p - q), [80, 80, 360], 'a card of the default width keeps the usual step')
})

test('sameShape ignores a script held inline on the canvas and kept beside graph.json', () => {
  const beside: PipelineGraph = {
    nodes: [node('a', { data: { pluginName: 'script-processor', config: {} } }), node('b')],
    edges: [edge('a', 'b')],
  }
  const canvas: PipelineGraph = {
    nodes: [
      node('a', { data: { pluginName: 'script-processor', config: { script: 'return { output: 1 }' } } }),
      node('b', { data: { title: 'renamed' } }),
    ],
    edges: [edge('a', 'b')],
  }
  assert.ok(sameShape(beside, canvas), 'a script and a renamed card do not change the shape')
  assert.ok(samePlaces(beside, canvas))
  assert.ok(!sameShape(beside, { ...canvas, edges: [] }), 'a removed link changes the shape')
  assert.ok(!sameShape(beside, { nodes: [node('a'), node('b'), node('c')], edges: beside.edges }), 'a new node changes the shape')
})
