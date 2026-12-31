import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  ReactFlow,
  Background,
  Controls,
  MiniMap,
  addEdge,
  useNodesState,
  useEdgesState,
  useReactFlow,
  ConnectionLineType,
  type Node,
  type Edge,
  type Connection,
} from '@xyflow/react'
import '@xyflow/react/dist/style.css'

import { GeneratorNode } from './nodes/GeneratorNode'
import { SinkNode } from './nodes/SinkNode'
import { ModelNode } from './nodes/ModelNode'
import { ModelRefNode } from './nodes/ModelRefNode'
import { BuiltinNode } from './nodes/BuiltinNode'
import { NoteNode } from './nodes/NoteNode'
import { ValueNode } from './nodes/ValueNode'
import { PluginNode } from './nodes/PluginNode'
import { NodePalette } from './components/NodePalette'
import { NodeInspector, readPluginConfig } from './components/NodeInspector'
import { TestPanel } from './TestPanel'
import { AssistantPanel } from './assistant/AssistantPanel'
import { PORT_COLOR } from './nodes/PortRow'
import { newPluginConfig, withNewPluginConfig } from './pluginDefaults'
import { validateGraph } from './validate'
import { assistantUrl, editedKind, fetchPipelineModels, fetchVirtualModel, fetchNodeTypes, updateVirtualModel, vmId, orgSlug, isReadonly, backLink, callableName, pluginNodeConflict } from './api'
import type { NodeTypeDescriptor, PipelineGraph, PipelineNode, PipelineEdge, PipelineBundle, PipelineNodeType, PluginNodeData } from './types'
import { ReadonlyContext } from './ReadonlyContext'
import { OverlayContext, overlayBack, overlayEdges, readOverlay } from './overlay'
import { locale, plural, t } from './i18n'
import { layoutGraph, nodeHeight, restorePlaces } from './assistant/graph'

const SMOOTH = { type: 'smoothstep' } as const

const nodeTypes = {
  generator: GeneratorNode,
  sink: SinkNode,
  model: ModelNode,
  model_ref: ModelRefNode,
  model_fallback: BuiltinNode,
  compare: BuiltinNode,
  select: BuiltinNode,
  math: BuiltinNode,
  sample: BuiltinNode,
  context: BuiltinNode,
  date_range: BuiltinNode,
  trace: BuiltinNode,
  block: BuiltinNode,
  note: NoteNode,
  value: ValueNode,
  plugin: PluginNode,
} satisfies Record<PipelineNodeType, unknown>

// The legend under the canvas names every port type once, so the colours on the
// handles are readable without opening a node.
const PORT_LEGEND: Array<{ type: string; label: string }> = [
  { type: 'request', label: 'request' },
  { type: 'response', label: 'response' },
  { type: 'string', label: 'string' },
  { type: 'number', label: 'number' },
  { type: 'boolean', label: 'boolean' },
]

/** defaultNodeData seeds a new node so its card reads sensibly before any edit. */
function defaultNodeData(desc: NodeTypeDescriptor): Record<string, unknown> {
  switch (desc.type) {
    case 'plugin':
      return { pluginName: desc.pluginName, ...newPluginConfig(desc.configSchema) }
    case 'compare':
      return { op: 'gt', threshold: 0.5 }
    case 'math':
      return { op: 'sum' }
    case 'sample':
      return { percent: 10, key: 'user' }
    case 'date_range':
      return { ranges: [{}] }
    case 'model_fallback':
      return { models: [] }
    case 'trace':
      return { severity: 'info', inputs: [{ name: 'value', portType: 'number' }] }
    case 'block':
      return { message: '' }
    case 'note':
      return { text: '' }
    default:
      return {}
  }
}

let idCounter = 1
function nextId() {
  return `node-${Date.now()}-${idCounter++}`
}

function graphToFlow(graph: PipelineGraph | undefined, descriptors: NodeTypeDescriptor[]): { nodes: Node[]; edges: Edge[] } {
  if (!graph) {
    return {
      nodes: [
        { id: 'gen', type: 'generator', position: { x: 80, y: 200 }, data: {}, deletable: false },
        { id: 'sink', type: 'sink', position: { x: 600, y: 200 }, data: {}, deletable: false },
      ],
      edges: [],
    }
  }

  const descMap = new Map(descriptors.map(d => [d.pluginName ?? d.type, d]))

  // Every node carries its catalog descriptor, so cards can draw their ports
  // without a lookup and built-in kinds need no dedicated component.
  const nodes: Node[] = graph.nodes.map(n => ({
    id: n.id,
    type: n.type,
    position: n.position,
    deletable: n.type !== 'generator' && n.type !== 'sink',
    data: {
      ...(n.data ?? {}),
      __descriptor: descMap.get(n.type === 'plugin' ? (n.data as PluginNodeData)?.pluginName : n.type),
    },
  }))

  const edges: Edge[] = graph.edges.map(e => ({
    id: e.id,
    source: e.source,
    sourceHandle: e.sourcePort,
    target: e.target,
    targetHandle: e.targetPort,
    type: 'smoothstep',
  }))

  return { nodes, edges }
}

/**
 * ownPluginNodes gives a new ID to every plugin node of an imported graph that
 * the pipeline being edited does not already hold under the same plugin, and
 * rewrites the edges to follow. The secrets of a plugin node are stored by its
 * ID across the organization: kept as is, a node exported from another
 * pipeline would share that pipeline's secrets, and the server refuses to save
 * it. A bundle carries no secret, so a renamed node loses nothing, while a node
 * of the pipeline itself keeps its ID and its secrets.
 */
function ownPluginNodes(graph: PipelineGraph, current: Node[], newId: (id: string) => string = nextId): PipelineGraph {
  const placement = (type: string | undefined, data: unknown, id: string) =>
    type === 'plugin' ? `${(data as PluginNodeData | undefined)?.pluginName ?? ''}\u0000${id}` : null
  const held = new Set(current.map(n => placement(n.type, n.data, n.id)).filter(p => p !== null))
  const renamed = new Map<string, string>()
  for (const n of graph.nodes) {
    const p = placement(n.type, n.data, n.id)
    if (p !== null && !held.has(p)) renamed.set(n.id, newId(n.id))
  }
  if (renamed.size === 0) return graph
  return {
    nodes: graph.nodes.map(n => (renamed.has(n.id) ? { ...n, id: renamed.get(n.id)! } : n)),
    edges: graph.edges.map(e => ({
      ...e,
      source: renamed.get(e.source) ?? e.source,
      target: renamed.get(e.target) ?? e.target,
    })),
  }
}

function flowToGraph(nodes: Node[], edges: Edge[]): PipelineGraph {
  const pNodes: PipelineNode[] = nodes.map(n => ({
    id: n.id,
    type: n.type as PipelineNode['type'],
    position: n.position,
    data: (({ __descriptor: _d, ...rest }) => rest)(n.data as Record<string, unknown>),
  }))

  const pEdges: PipelineEdge[] = edges.map(e => ({
    id: e.id,
    source: e.source,
    sourcePort: e.sourceHandle ?? '',
    target: e.target,
    targetPort: e.targetHandle ?? '',
  }))

  return { nodes: pNodes, edges: pEdges }
}

export function VirtualModelEditor() {
  const id = vmId()
  const slug = orgSlug()
  const overlay = useMemo(() => readOverlay(), [])
  // A request laid over the graph is a view of the past: nothing is edited.
  const readonly = isReadonly() || overlay !== null

  const [vmName, setVmName] = useState('')
  const [vmDescription, setVmDescription] = useState('')
  const [loading, setLoading] = useState(true)
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [descriptors, setDescriptors] = useState<NodeTypeDescriptor[]>([])
  const importInputRef = useRef<HTMLInputElement>(null)

  const [nodes, setNodes, onNodesChange] = useNodesState<Node>([])
  const [edges, setEdges, onEdgesChange] = useEdgesState<Edge>([])
  const [selectedId, setSelectedId] = useState<string | null>(null)
  // The panel on show. The assistant stays mounted once opened: its work lasts
  // while the member tries the pipeline.
  const [panel, setPanel] = useState<'test' | 'assistant' | null>(null)
  const testing = panel === 'test'
  const [assistantOpened, setAssistantOpened] = useState(false)
  // The canvas a proposal replaced, and the proposal.
  const [undo, setUndo] = useState<{ proposal: number; nodes: Node[]; edges: Edge[] } | null>(null)
  // The graph as the server last had it, to tell whether a test would run it:
  // null until it is loaded.
  const [savedGraph, setSavedGraph] = useState<string | null>(null)

  const { fitView } = useReactFlow()
  // The canvas a layout replaced, to bring it back.
  // The places before a layout, by node ID, to bring them back.
  const [arrangeUndo, setArrangeUndo] = useState<Record<string, { x: number; y: number }> | null>(null)
  const canvasRef = useRef({ nodes, edges })
  canvasRef.current = { nodes, edges }

  const descriptorsRef = useRef<NodeTypeDescriptor[]>([])
  descriptorsRef.current = descriptors

  const baseUrl = document.getElementById('pipeline-editor-root')?.dataset.apiBaseUrl ?? ''
  const assistantAssets = readonly ? null : assistantUrl()

  useEffect(() => {
    async function load() {
      setArrangeUndo(null)
      try {
        const [nts] = await Promise.all([fetchNodeTypes()])
        setDescriptors(nts)

        if (id) {
          const vm = await fetchVirtualModel(id)
          setVmName(vm.name)
          setVmDescription(vm.description ?? '')
          const { nodes: n, edges: e } = graphToFlow(vm.graph, nts)
          setNodes(n)
          setSavedGraph(JSON.stringify(flowToGraph(n, e)))
          const sinks = new Set(n.filter(node => node.type === 'sink').map(node => node.id))
          setEdges(overlay ? overlayEdges(e, overlay, sinks) : e)
        }
      } catch (err) {
        setError(String(err))
      } finally {
        setLoading(false)
      }
    }
    load()
  }, [id, setNodes, setEdges, overlay])

  const onConnect = useCallback(
    (connection: Connection) => {
      setEdges(eds => addEdge(connection, eds))
    },
    [setEdges]
  )

  function addNode(desc: NodeTypeDescriptor) {
    const newId = nextId()
    const newNode: Node = {
      id: newId,
      type: desc.type,
      position: { x: 300 + Math.random() * 100, y: 200 + Math.random() * 100 },
      deletable: true,
      data: { ...defaultNodeData(desc), __descriptor: desc },
    }
    setNodes(nds => [...nds, newNode])
  }

  /**
   * flushPluginConfigs pulls back whatever the embedded plugin UIs have written
   * server-side, before the graph is serialised.
   *
   * The inspector reads a plugin's config back when the selection moves away,
   * but the node being edited at the moment Save is pressed has never been
   * deselected — without this its last changes would be dropped.
   *
   * Only plugins with an embedded UI go through that server-side exchange. A
   * plugin configured by the generated schema form writes straight into the
   * node, and the server-side slot for it is empty or stale: reading it back
   * would overwrite the form's edits with `{}` or an older configuration.
   */
  async function flushPluginConfigs(current: Node[]): Promise<Node[]> {
    const selected = current.find(n => n.id === selectedId && n.type === 'plugin')
    if (!selected) return current
    const descriptor = (selected.data as { __descriptor?: NodeTypeDescriptor }).__descriptor
    if (descriptor?.hasUI !== true) return current

    const cfg = await readPluginConfig((selected.data as PluginNodeData).pluginName, baseUrl)
    if (!cfg) return current

    return current.map(n => (n.id === selected.id ? { ...n, data: { ...n.data, config: cfg } } : n))
  }

  async function save() {
    if (!id) return
    setSaving(true)
    setError(null)
    try {
      const flushed = await flushPluginConfigs(nodes)
      if (flushed !== nodes) setNodes(flushed)
      const graph = flowToGraph(flushed, edges)
      await updateVirtualModel(id, { graph })
      setSavedGraph(JSON.stringify(graph))
    } catch (err) {
      const conflict = pluginNodeConflict(err)
      setError(conflict ? t('editor.save.pluginNodeConflict', { ...conflict }) : String(err))
    } finally {
      setSaving(false)
    }
  }

  /** currentGraph is the graph of the canvas, for the assistant to work on. */
  async function currentGraph(): Promise<PipelineGraph> {
    const flushed = await flushPluginConfigs(canvasRef.current.nodes)
    if (flushed !== canvasRef.current.nodes) setNodes(flushed)
    return flowToGraph(flushed, canvasRef.current.edges)
  }

  /**
   * applyProposal shows a graph of the assistant in place of the canvas, which
   * can be brought back. Like an import, its new plugin nodes get IDs of their
   * own, as another pipeline may use those the agent chose, which still show.
   */
  function applyProposal(proposal: number, graph: PipelineGraph): PipelineGraph {
    const before = canvasRef.current
    const { nodes: n, edges: e } = graphToFlow(
      ownPluginNodes(withNewPluginConfig(graph, before.nodes, descriptorsRef.current), before.nodes, id => `${id}-${crypto.getRandomValues(new Uint32Array(1))[0].toString(36)}`),
      descriptorsRef.current
    )
    setUndo({ proposal, ...before })
    setArrangeUndo(null)
    setNodes(n)
    setEdges(e)
    setSelectedId(null)
    // Once the new nodes are drawn, and so have a size.
    setTimeout(() => void fitView({ duration: 300 }), 100)
    return flowToGraph(n, e)
  }

  function undoProposal() {
    if (!undo) return
    setNodes(undo.nodes)
    setEdges(undo.edges)
    setUndo(null)
    setArrangeUndo(null)
  }

  /**
   * arrange lays the graph out in columns after its links, clear of each
   * other. The places are measured on the drawn nodes, whose size the render
   * gives them; a graph not drawn yet keeps the room its ports take.
   */
  function arrange() {
    const before = canvasRef.current
    const laid = layoutGraph(
      flowToGraph(before.nodes, before.edges),
      n => {
        const drawn = before.nodes.find(node => node.id === n.id)
        return drawn?.measured?.height ?? nodeHeight(n, descriptorsRef.current)
      },
      n => before.nodes.find(node => node.id === n.id)?.measured?.width
    )
    const { nodes: n, edges: e } = graphToFlow(laid, descriptorsRef.current)
    setArrangeUndo(places => places ?? Object.fromEntries(before.nodes.map(node => [node.id, node.position])))
    setNodes(n)
    setEdges(e)
    setSelectedId(null)
    setTimeout(() => void fitView({ duration: 300 }), 100)
  }

  function undoArrange() {
    if (!arrangeUndo) return
    // The places of the nodes still there come back: a node added, removed or
    // edited since stays as it is, a node moved by hand goes back too.
    setNodes(nds => restorePlaces(nds, arrangeUndo))
    setArrangeUndo(null)
    setTimeout(() => void fitView({ duration: 300 }), 100)
  }

  function exportPipeline() {
    if (!id) return
    const graph = flowToGraph(nodes, edges)
    const bundle: PipelineBundle = {
      version: '1',
      exportedAt: new Date().toISOString(),
      name: vmName,
      description: vmDescription,
      graph,
    }
    const blob = new Blob([JSON.stringify(bundle, null, 2)], { type: 'application/json' })
    const url = URL.createObjectURL(blob)
    const a = document.createElement('a')
    a.href = url
    a.download = `pipeline-${vmName.replace(/[/\\:*?"<>|]/g, '-')}.json`
    a.click()
    URL.revokeObjectURL(url)
  }

  async function handleImportFile(e: React.ChangeEvent<HTMLInputElement>) {
    const file = e.target.files?.[0]
    if (!file) return
    setError(null)
    try {
      const text = await file.text()
      const bundle = JSON.parse(text) as PipelineBundle
      if (!bundle.graph) {
        setError(t('editor.import.noGraph'))
        return
      }
      const { nodes: n, edges: ed } = graphToFlow(ownPluginNodes(bundle.graph, nodes), descriptorsRef.current)
      setArrangeUndo(null)
      setNodes(n)
      setEdges(ed)
    } catch {
      setError(t('editor.import.invalid'))
    } finally {
      // Reset so the same file can be re-imported if needed.
      e.target.value = ''
    }
  }

  const paletteTypes = useMemo(
    () => descriptors.filter(d => d.type !== 'generator' && d.type !== 'sink'),
    [descriptors]
  )

  const selectedNode = useMemo(
    () => nodes.find(n => n.id === selectedId) ?? null,
    [nodes, selectedId]
  )

  const validation = useMemo(
    () => validateGraph(nodes, edges, descriptors),
    [nodes, edges, descriptors]
  )

  const dirty = useMemo(
    () => testing && !readonly && JSON.stringify(flowToGraph(nodes, edges)) !== savedGraph,
    [testing, readonly, nodes, edges, savedGraph]
  )

  // The qualified name is the one callers use in their requests; showing the
  // bare name would not be the identifier that matters.
  const qualifiedName = slug ? `${slug}/${vmName}` : vmName

  const back = overlay ? { href: overlayBack(), label: t('overlay.back') } : backLink()

  // The nodes the request ran that the graph no longer has: it changed since.
  const missing = overlay ? Object.keys(overlay.nodes).filter(nodeId => !nodes.some(n => n.id === nodeId)).length : 0

  if (loading) return <div className="pipeline-loading">{t('common.loading')}</div>

  return (
    <ReadonlyContext.Provider value={readonly}>
     <OverlayContext.Provider value={overlay}>
      <div className="pipeline-editor">
        <header className="pipeline-editor__toolbar">
          <a className="pipeline-editor__back" href={back.href} title={t('editor.back.title', { label: back.label })}>
            ← {back.label}
          </a>

          <span className="pipeline-editor__vm-name">{qualifiedName}</span>

          <span className="pipeline-editor__counts">
            {plural('editor.counts.nodes', nodes.length)} · {plural('editor.counts.edges', edges.length)}
          </span>

          {error && <span className="pipeline-editor__error">{error}</span>}

          <span className="pipeline-editor__actions">
            {!readonly && (
              <>
                <input
                  ref={importInputRef}
                  type="file"
                  accept=".json,application/json"
                  style={{ display: 'none' }}
                  aria-label={t('editor.import.title')}
                  onChange={handleImportFile}
                />
                <button
                  className="pipeline-editor__btn"
                  onClick={() => importInputRef.current?.click()}
                  title={t('editor.import.title')}
                >
                  {t('editor.import.button')}
                </button>
                <button className="pipeline-editor__btn" onClick={arrange} title={t('editor.arrange.title')}>
                  {t('editor.arrange')}
                </button>
                {arrangeUndo && (
                  <button className="pipeline-editor__btn" onClick={undoArrange}>
                    {t('editor.arrange.undo')}
                  </button>
                )}
              </>
            )}
            {assistantAssets && (
              <button
                className="pipeline-editor__btn"
                onClick={() => {
                  setAssistantOpened(true)
                  setPanel(open => (open === 'assistant' ? null : 'assistant'))
                }}
                disabled={savedGraph === null}
                aria-pressed={panel === 'assistant'}
                title={t('assistant.open.title')}
              >
                {t('assistant.title')}
              </button>
            )}
            {!overlay && (
              <button
                className="pipeline-editor__btn"
                onClick={() => setPanel(open => (open === 'test' ? null : 'test'))}
                disabled={savedGraph === null}
                aria-pressed={testing}
                title={t('editor.test.title')}
              >
                {t('editor.test')}
              </button>
            )}
            <button
              className="pipeline-editor__btn"
              onClick={exportPipeline}
              disabled={!id}
              title={t('editor.export.title')}
            >
              {t('editor.export.button')}
            </button>
            {!readonly && (
              <button
                className="pipeline-editor__btn pipeline-editor__btn--primary"
                onClick={save}
                disabled={saving || !id}
              >
                {saving ? t('editor.saving') : t('editor.save')}
              </button>
            )}
          </span>
        </header>

        {overlay && (
          <div className={`pipeline-overlay-banner${overlay.rejected ? ' pipeline-overlay-banner--rejected' : ''}`} role="status">
            <span>
              {t('overlay.banner', {
                id: overlay.request_id,
                date: new Date(overlay.created_at).toLocaleString(locale),
              })}
            </span>
            {overlay.rejected && <span>{t('overlay.rejected')}</span>}
            {overlay.changed && <span className="pipeline-overlay-banner__warn">{t('overlay.changed')}</span>}
            {overlay.truncated && <span className="pipeline-overlay-banner__warn">{t('overlay.truncated')}</span>}
            {missing > 0 && <span className="pipeline-overlay-banner__warn">{plural('overlay.missing', missing)}</span>}
          </div>
        )}

        <div className="pipeline-editor__body">
          {!readonly && <NodePalette nodeTypes={paletteTypes} onAddNode={addNode} />}

          <div className="pipeline-editor__center">
            <div className="pipeline-editor__canvas">
              <ReactFlow
                nodes={nodes}
                edges={edges}
                nodeTypes={nodeTypes}
                onNodesChange={onNodesChange}
                onEdgesChange={onEdgesChange}
                onConnect={readonly ? undefined : onConnect}
                onSelectionChange={({ nodes: sel }) => setSelectedId(sel[0]?.id ?? null)}
                deleteKeyCode={readonly ? null : ['Backspace', 'Delete']}
                nodesDraggable={!readonly}
                nodesConnectable={!readonly}
                defaultEdgeOptions={SMOOTH}
                connectionLineType={ConnectionLineType.SmoothStep}
                fitView
                minZoom={0.2}
              >
                <Background />
                <Controls />
                <MiniMap />
              </ReactFlow>
            </div>

            <footer className="pipeline-editor__status">
              <span
                className={
                  validation.valid
                    ? 'pipeline-editor__status-text pipeline-editor__status-text--ok'
                    : 'pipeline-editor__status-text pipeline-editor__status-text--warn'
                }
              >
                <span className="pipeline-editor__status-dot" />
                {validation.message}
              </span>
              <span className="pipeline-editor__legend">
                {PORT_LEGEND.map(p => (
                  <span key={p.type} className="pipeline-editor__legend-item">
                    <span
                      className="pipeline-editor__legend-dot"
                      style={{ background: PORT_COLOR[p.type] }}
                    />
                    {p.label}
                  </span>
                ))}
              </span>
            </footer>
          </div>

          <NodeInspector
            node={selectedNode}
            descriptors={descriptors}
            readonly={readonly}
            baseUrl={baseUrl}
          />

          {assistantAssets && assistantOpened && (
            <AssistantPanel
              hidden={panel !== 'assistant'}
              baseUrl={baseUrl}
              assetsUrl={assistantAssets}
              orgSlug={slug}
              kind={editedKind()}
              name={vmName}
              types={descriptors}
              fetchModels={fetchPipelineModels}
              canvas={currentGraph}
              width={id => nodes.find(n => n.id === id)?.measured?.width}
              apply={applyProposal}
              undoable={undo?.proposal ?? null}
              onUndo={undoProposal}
              onClose={() => setPanel(null)}
            />
          )}

          {testing && (
            <TestPanel
              baseUrl={baseUrl}
              edited={callableName(vmName)}
              middlewareId={callableName(vmName) === null ? id : null}
              memoryKey={`test.${id}`}
              orgSlug={slug}
              dirty={dirty}
              onClose={() => setPanel(null)}
            />
          )}
        </div>
      </div>
     </OverlayContext.Provider>
    </ReadonlyContext.Provider>
  )
}
