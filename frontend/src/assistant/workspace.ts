import type { NodeTypeDescriptor, PipelineGraph, PipelineModelOption } from '../types'
import { nodeTypeFile, scriptConfig, unknownModels, withScript } from './graph.ts'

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
  private readonly models: PipelineModelOption[]
  /** The canvas the files were last written from. */
  private loaded: string | null = null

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
    const canvas = JSON.stringify(graph)
    if (canvas === this.loaded) return false
    await this.shell.exec(`rm -rf ${HOME}/scripts && mkdir -p ${HOME}/scripts`)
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
    const replaced = this.loaded !== null
    this.loaded = canvas
    return replaced
  }

  /** Tells that the canvas shows graph, which came from the files. */
  proposed(graph: PipelineGraph): void {
    this.loaded = JSON.stringify(graph)
  }

  async run(command: string, signal: AbortSignal): Promise<ShellResult> {
    try {
      const { stdout, stderr, exit_code, timed_out } = await this.shell.exec(command, { signal })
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
    const check = await this.run(`(cd ${HOME} && validate)`, signal)
    if (check.exit_code !== 0) return { problems: check.stdout + check.stderr }
    const graph = JSON.parse(await this.shell.readFile(`${HOME}/graph.json`)) as PipelineGraph
    const unknown = unknownModels(graph, this.models)
    if (unknown.length > 0) return { problems: unknown.join('\n') }
    const nodes = []
    for (const node of graph.nodes) {
      if (!scriptConfig(node)) {
        nodes.push(node)
        continue
      }
      const file = `scripts/${node.id}.tengo`
      const exists = (await this.shell.exec(`test -f ${quote(`${HOME}/${file}`)}`)).exit_code === 0
      nodes.push(exists ? withScript(node, await this.shell.readFile(`${HOME}/${file}`)) : node)
    }
    return { graph: { nodes, edges: graph.edges ?? [] } }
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
