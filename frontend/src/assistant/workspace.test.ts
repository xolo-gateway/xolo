import assert from 'node:assert/strict'
import { test } from 'node:test'
import type { PipelineGraph } from '../types.ts'
import { hasPositions, placeProposal, restorePlaces } from './graph.ts'
import { Workspace, type Shell, type ShellResult } from './workspace.ts'

/** A shell over a map of files, enough for the workspace to read and write. */
function fakeShell(): Shell & { files: Map<string, string> } {
  const files = new Map<string, string>()
  const shell = {
    files,
    exec: (script: string): ShellResult => {
      if (script.startsWith('rm -rf')) {
        for (const path of [...files.keys()]) if (path.includes('/scripts')) files.delete(path)
        return { stdout: '', stderr: '', exit_code: 0 }
      }
      return { stdout: '', stderr: '', exit_code: 0 }
    },
    writeFile: (path: string, content: string) => void files.set(path, content),
    readFile: (path: string) => {
      const content = files.get(path)
      if (content === undefined) throw new Error(`no such file: ${path}`)
      return content
    },
  }
  return shell
}

const height = () => 100
const node = (id: string, rest: Record<string, unknown> = {}) => ({ id, type: 'note', position: { x: 0, y: 0 }, ...rest }) as never
const edge = (source: string, target: string) => ({ id: `${source}-${target}`, source, sourcePort: 'o', target, targetPort: 'i' })

test('layOut places graph.json and refuses one that is no graph', async () => {
  const shell = fakeShell()
  const workspace = await Workspace.open(shell, [], [])
  const graph: PipelineGraph = {
    nodes: [node('a'), node('b')],
    edges: [edge('a', 'b')],
  }
  await workspace.load(graph)
  assert.equal(await workspace.layOut(height), 2)
  const laid = JSON.parse(shell.files.get('/home/user/graph.json')!) as PipelineGraph
  assert.ok(laid.nodes[0].position.x < laid.nodes[1].position.x)
  assert.equal(workspace.laidOut, true)

  shell.files.set('/home/user/graph.json', '{ not json')
  await assert.rejects(workspace.layOut(height), /graph\.json cannot be read/)
  shell.files.delete('/home/user/graph.json')
  await assert.rejects(workspace.layOut(height), /graph\.json cannot be read/)
})

test('placeProposal keeps the places of a laid out graph only when every node has one', () => {
  const canvas: PipelineGraph = { nodes: [node('gen', { type: 'generator', position: { x: 80, y: 200 } }), node('sink', { position: { x: 640, y: 200 } })], edges: [] }
  const laid: PipelineGraph = {
    nodes: [node('gen', { type: 'generator', position: { x: 80, y: 200 } }), node('m', { position: { x: 360, y: 200 } }), node('sink', { position: { x: 640, y: 200 } })],
    edges: [edge('gen', 'm'), edge('m', 'sink')],
  }
  assert.equal(placeProposal(laid, canvas, height, true), laid, 'the laid out places are kept')
  const withoutPlace = { ...laid, nodes: laid.nodes.map((n, i) => (i === 1 ? { ...n, position: undefined as never } : n)) }
  assert.equal(hasPositions(withoutPlace), false)
  assert.notStrictEqual(placeProposal(withoutPlace, canvas, height, true), withoutPlace, 'a node without a place brings back the canvas placement')
  assert.deepEqual(
    placeProposal(withoutPlace, canvas, height, false).nodes.map(n => n.position),
    placeProposal(withoutPlace, canvas, height, true).nodes.map(n => n.position),
    'a laid out graph too recent to cover a node without a place is placed as a fresh proposal'
  )
  // Laid out but the agent added a node after layout: the canvas placement wins.
  const extended = { ...laid, nodes: [...laid.nodes, node('new', { position: undefined as never })] }
  assert.equal(hasPositions(extended), false)
  assert.deepEqual(placeProposal(extended, canvas, height, true).nodes.map(n => n.id), ['gen', 'm', 'sink', 'new'])
})

test('restorePlaces puts back the places of the nodes still there, and only them', () => {
  const places = { a: { x: 1, y: 2 }, gone: { x: 3, y: 4 } }
  const nodes = [
    { id: 'a', position: { x: 9, y: 9 } },
    { id: 'b', position: { x: 5, y: 6 } },
  ]
  assert.deepEqual(restorePlaces(nodes, places).map(n => n.position), [
    { x: 1, y: 2 },
    { x: 5, y: 6 },
  ])
})
