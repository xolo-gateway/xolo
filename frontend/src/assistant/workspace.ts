import type { NodeTypeDescriptor, PipelineGraph, PipelineModelOption, PipelineNode } from '../types'
import { compareGraphs, isUnchanged, layoutGraph, nodeTypeFile, renameNodes, samePlaces, scriptConfig, unknownModels, withScript } from './graph.ts'

/** What the workspace needs of a shell: HardnessWorker, or Hardness in tests. */
export interface Shell {
  exec: (script: string, options?: { signal?: AbortSignal }) => Promise<ShellResult> | ShellResult
  writeFile: (path: string, content: string) => Promise<unknown> | unknown
  readFile: (path: string) => Promise<string> | string
  terminate?: () => void
}

export interface ShellResult {
  stdout: string
  stderr: string
  exit_code: number
  timed_out?: boolean
}

/** The commands of the module built from cmd/pipeline-check. */
export const COMMANDS = ['validate', 'script-check', 'script-run', 'jq']

const HOME = '/home/user'
/** What the model is shown of an output, at most, in characters. */
const MAX_OUTPUT = 12_000

/**
 * startShell starts the shell in a Web Worker, from the files served under
 * assetsUrl. A script that never ends has its worker restarted by the shell
 * itself, the files kept.
 */
export async function startShell(assetsUrl: string): Promise<Shell> {
  const base = new URL(assetsUrl, location.href).href
  const { HardnessWorker } = (await import(/* @vite-ignore */ `${base}hardness-async.js`)) as {
    HardnessWorker: { start: (options: Record<string, unknown>) => Promise<Shell> }
  }
  const source = `${base}pipeline-check.wasm`
  return HardnessWorker.start({
    modules: Object.fromEntries(COMMANDS.map(name => [name, { source }])),
    config: { timeout_ms: 5000, max_output_bytes: 256 * 1024, max_file_bytes: 32 * 1024 * 1024, max_files: 2000 },
  })
}

/**
 * Workspace is the files the agent works on: the graph of the canvas, the
 * scripts of its nodes as files of their own, and what it may use to build
 * another. Nothing in it leads back to the canvas but `collect`.
 */
export class Workspace {
  private readonly shell: Shell
  /** The models the pipeline can call. */
  readonly models: PipelineModelOption[]
  /** The warnings the agent was last told about. */
  private warned = ''
  /** The canvas the files were last written from. */
  private loaded: PipelineGraph | null = null
  /** The graph last read from the files. */
  private collected: PipelineGraph | null = null
  /** The IDs the canvas gave to the nodes proposed, by those they had. */
  private readonly renamed = new Map<string, string>()
  /** The files hold a graph the agent laid out: its places are worth keeping. */
  laidOut = false
  /** The graph the last layout wrote, to see a later edit of its places. */
  private lastLaid: PipelineGraph | null = null

  private constructor(shell: Shell, models: PipelineModelOption[]) {
    this.shell = shell
    this.models = models
  }

  static async open(shell: Shell, types: NodeTypeDescriptor[], models: PipelineModelOption[]): Promise<Workspace> {
    await shell.writeFile(`${HOME}/node-types.json`, pretty(types))
    for (const type of types) {
      // The schema is JSON in a string: unfolded, it reads better.
      const schema = parse(type.configSchema)
      await shell.writeFile(`${HOME}/${nodeTypeFile(type)}`, pretty({ ...type, configSchema: schema }))
    }
    await shell.writeFile(`${HOME}/models.json`, pretty(models))
    return new Workspace(shell, models)
  }

  /**
   * load writes the canvas to the files, unless they come from it already: the
   * agent may have work of its own there, not proposed yet. It returns whether
   * it replaced files of an earlier canvas.
   */
  async load(graph: PipelineGraph): Promise<boolean> {
    // The canvas keeps the places of the nodes: moving one is no reason to lose
    // a draft.
    if (this.layoutGone(graph)) this.laidOut = false
    if (this.loaded && isUnchanged(compareGraphs(this.loaded, graph))) return false
    const replaced = this.loaded !== null
    this.renamed.clear()
    await this.write(graph)
    return replaced
  }

  /**
   * proposed tells that the canvas shows graph, which came from the files. They
   * are written again from it, as the canvas names new plugin nodes its own
   * way. The nodes are in the order they were collected in.
   */
  async proposed(graph: PipelineGraph, keepLayout = false): Promise<void> {
    this.collected?.nodes.forEach(({ id }, i) => {
      const shown = graph.nodes[i]?.id
      if (shown && shown !== id) this.renamed.set(id, shown)
    })
    await this.write(graph, keepLayout)
  }

  private async write(graph: PipelineGraph, keepLayout = false): Promise<void> {
    await this.shell.exec(`rm -rf ${HOME}/scripts ${HOME}/canvas.json && mkdir -p ${HOME}/scripts`)
    const nodes = []
    for (const node of graph.nodes) {
      const script = scriptConfig(node)?.script
      if (script === undefined) {
        nodes.push(node)
        continue
      }
      await this.shell.writeFile(`${HOME}/scripts/${node.id}.tengo`, script)
      nodes.push(withScript(node, undefined))
    }
    await this.shell.writeFile(`${HOME}/graph.json`, pretty({ ...graph, nodes }))
    this.loaded = graph
    if (!keepLayout) this.laidOut = false
    this.warned = ''
  }

  /**
   * layOut places the nodes of graph.json in columns after their links, and
   * keeps the places for the next proposal.
   */
  async layOut(
    height: (node: PipelineNode) => number,
    width?: (node: PipelineNode) => number | undefined
  ): Promise<number> {
    const graph = await this.readGraph()
    if (!graph) throw new Error('graph.json cannot be read: it is missing or not a JSON graph')
    const laid = layoutGraph(graph, height, width)
    await this.shell.writeFile(`${HOME}/graph.json`, pretty(laid))
    this.lastLaid = laid
    this.laidOut = true
    return laid.nodes.length
  }

  /** layoutGone tells whether a graph is no longer the one the layout was computed for. */
  private layoutGone(graph: PipelineGraph): boolean {
    if (!this.laidOut || !this.lastLaid) return false
    return !samePlaces(this.lastLaid, graph) || !isUnchanged(compareGraphs(this.lastLaid, graph))
  }

  /** readGraph reads graph.json, or tells by its absence that it is no graph. */
  private async readGraph(): Promise<PipelineGraph | null> {
    try {
      const graph = JSON.parse(await this.shell.readFile(`${HOME}/graph.json`)) as Partial<PipelineGraph> | null
      if (!graph || !Array.isArray(graph.nodes)) return null
      return { nodes: graph.nodes, edges: Array.isArray(graph.edges) ? graph.edges : [] }
    } catch {
      return null
    }
  }

  /** scriptsOf returns the scripts a command names, by file name, as they are now. */
  async scriptsOf(command: string): Promise<Record<string, string>> {
    // Whatever way the command quotes them, and whole names only.
    const bare = (text: string) => text.replace(/[\\'"]/g, '')
    const words = new Set(bare(command).split(/[\s;&|<>()/]+/))
    const { stdout } = await this.shell.exec(`ls ${HOME}/scripts`)
    const scripts: Record<string, string> = {}
    for (const file of stdout.split('\n')) {
      if (file.endsWith('.tengo') && words.has(bare(file))) {
        scripts[file] = await this.shell.readFile(`${HOME}/scripts/${file}`)
      }
    }
    return scripts
  }

  /** beside writes the canvas next to the graph of the agent, which it keeps. */
  async beside(graph: PipelineGraph): Promise<void> {
    await this.shell.writeFile(`${HOME}/canvas.json`, pretty(graph))
  }

  async run(command: string, signal: AbortSignal): Promise<ShellResult> {
    try {
      // Each command starts from the workspace: a model loses track of a
      // directory it changed several commands ago.
      const { stdout, stderr, exit_code, timed_out } = await this.shell.exec(`cd ${HOME}\n${command}`, { signal })
      return { stdout: clip(stdout), stderr: clip(stderr), exit_code, timed_out }
    } catch (err) {
      signal.throwIfAborted()
      // The shell had to be restarted: a script that never ended, most often.
      return { stdout: '', stderr: `${(err as Error).message}; the files are as they were before it, and the variables are lost`, exit_code: 124, timed_out: true }
    }
  }

  /**
   * collect reads the graph back, the scripts in the settings of their nodes,
   * or tells what keeps it from running.
   */
  async collect(signal: AbortSignal): Promise<{ graph: PipelineGraph } | { problems: string }> {
    await this.restoreNames(signal)
    const check = await this.run('validate', signal)
    if (check.exit_code !== 0) return { problems: check.stdout + check.stderr }
    // A warning may be wrong: it holds a graph back once.
    const warnings = check.stdout
      .split('\n')
      .filter(line => line.startsWith('warning: '))
      .join('\n')
    if (warnings && warnings !== this.warned) {
      this.warned = warnings
      return { problems: `${warnings}\nIf these settings are meant to be so, propose again.` }
    }
    const graph = JSON.parse(await this.shell.readFile(`${HOME}/graph.json`)) as PipelineGraph
    // An edit of graph.json, a jq command for one, undoes the layout.
    if (this.layoutGone(graph)) this.laidOut = false
    const unknown = unknownModels(graph, this.models)
    if (unknown.length > 0) return { problems: unknown.join('\n') }
    const nodes = []
    for (const node of graph.nodes) {
      if (!scriptConfig(node)) {
        nodes.push(node)
        continue
      }
      const file = `scripts/${node.id}.tengo`
      const exists = (await this.shell.exec(`test -f ${quote(`${HOME}/${file}`)}`, { signal })).exit_code === 0
      nodes.push(exists ? withScript(node, await this.shell.readFile(`${HOME}/${file}`)) : node)
    }
    this.collected = { nodes, edges: graph.edges ?? [] }
    return { graph: this.collected }
  }

  /**
   * restoreNames gives the nodes the names they have on the canvas. A model
   * that writes the whole graph again goes by the names it first gave, and
   * under another name a node is another one: its secrets would be lost.
   */
  private async restoreNames(signal: AbortSignal): Promise<void> {
    if (this.renamed.size === 0) return
    let graph: PipelineGraph
    try {
      graph = JSON.parse(await this.shell.readFile(`${HOME}/graph.json`)) as PipelineGraph
      if (!Array.isArray(graph.nodes)) return
    } catch {
      return // validate tells what is wrong with it.
    }
    const { graph: named, names } = renameNodes(graph, this.renamed)
    if (names.length === 0) return
    for (const [from, to] of names) {
      const file = (id: string) => quote(`${HOME}/scripts/${id}.tengo`)
      await this.shell.exec(`if test -f ${file(from)}; then mv ${file(from)} ${file(to)}; fi`, { signal })
    }
    await this.shell.writeFile(`${HOME}/graph.json`, pretty(named))
  }

  close(): void {
    this.shell.terminate?.()
  }
}

function quote(text: string): string {
  return `'${text.replace(/'/g, `'\\''`)}'`
}

function clip(text: string): string {
  if (text.length <= MAX_OUTPUT) return text
  const half = MAX_OUTPUT / 2
  return `${text.slice(0, half)}\n[… ${text.length - MAX_OUTPUT} characters left out …]\n${text.slice(-half)}`
}

function pretty(value: unknown): string {
  return JSON.stringify(value, null, 2) + '\n'
}

function parse(json: string | undefined): unknown {
  try {
    return json ? JSON.parse(json) : undefined
  } catch {
    return json
  }
}
