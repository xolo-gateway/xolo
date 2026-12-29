import { useCallback, useEffect, useRef, useState } from 'react'
import { CompletionError, streamCompletion, type ChatMessage } from '../chat/completion'
import type { Turn } from '../chat/history'
import type { Conversation } from '../chat/useConversation'
import type { NodeTypeDescriptor, PipelineGraph, PipelineModelOption } from '../types'
import { compareGraphs, isUnchanged, nodeHeight, placeProposal, samePlaces, scriptConfig, type GraphChanges } from './graph'
import { forget, runAgent, settle, type AgentTool } from './loop'
import { systemPrompt } from './prompt'
import { startShell, Workspace } from './workspace'

/** Requests to the model for one message of the member, at most. */
const MAX_TURNS = 30

/** A command the agent ran. */
export interface Step {
  command: string
  output: string
  exitCode: number
  /** The scripts it ran, by file name, as they were then. */
  scripts?: Record<string, string>
}

export interface Proposal {
  id: number
  summary: string
  changes: GraphChanges
  /** The scripts added or changed, by node ID. */
  scripts: Array<{ node: string; script: string }>
  /** The runs of its scripts, as it holds them. */
  tests: Step[]
}

/** What the agent did for a reply, by the ID of its turn. */
export interface Work {
  /** The shell and the files are being prepared. */
  preparing?: boolean
  steps: Step[]
  proposal?: Proposal
  /** The agent was stopped at MAX_TURNS. */
  exhausted?: boolean
}

export interface AssistantOptions {
  baseUrl: string
  assetsUrl: string
  model: string
  kind: string
  name: string
  types: NodeTypeDescriptor[]
  fetchModels: () => Promise<PipelineModelOption[]>
  /** The graph of the canvas, as it is now. */
  canvas: () => Promise<PipelineGraph>
  /** The drawn width of a node on the canvas, when it is drawn. */
  width: (id: string) => number | undefined
  /** Puts a graph on the canvas, and returns the graph it then shows. */
  apply: (proposal: number, graph: PipelineGraph) => PipelineGraph
}

export function useAssistant(options: AssistantOptions): Conversation & { work: Record<number, Work> } {
  const [turns, setTurns] = useState<Turn[]>([])
  const [work, setWork] = useState<Record<number, Work>>({})
  const [busy, setBusy] = useState(false)
  const running = useRef<AbortController | null>(null)
  const nextId = useRef(1)
  const transcript = useRef<ChatMessage[]>([])
  const workspace = useRef<Promise<Workspace> | null>(null)
  const current = useRef(options)
  current.current = options

  const close = useCallback(() => {
    running.current?.abort()
    workspace.current?.then(
      w => w.close(),
      () => undefined
    )
    workspace.current = null
  }, [])
  useEffect(() => close, [close])

  const send = useCallback((text: string) => {
    const { baseUrl, assetsUrl, model, kind, name, types, fetchModels, canvas, width, apply } = current.current
    if (running.current || !model) return
    const controller = new AbortController()
    running.current = controller
    const { signal } = controller
    setBusy(true)

    const user: Turn = { id: nextId.current++, role: 'user', content: text }
    const reply: Turn = { id: nextId.current++, role: 'assistant', content: '', model, pending: true }
    const update = (patch: (t: Turn) => Turn) => setTurns(ts => ts.map(t => (t.id === reply.id ? patch(t) : t)))
    const updateWork = (patch: (w: Work) => Work) =>
      setWork(all => ({ ...all, [reply.id]: patch(all[reply.id] ?? { steps: [] }) }))
    setTurns(ts => [...ts, user, reply])
    // What the model finds of a reply that ended without a word of its own.
    let ending = '[Interrupted.]'

    const run = async () => {
      if (!workspace.current) {
        updateWork(w => ({ ...w, preparing: true }))
        workspace.current = Promise.all([startShell(assetsUrl), fetchModels()]).then(([shell, models]) =>
          // A pipeline that calls itself never answers.
          Workspace.open(shell, types, models.filter(m => m.kind === 'model' || !isEdited(m.proxyName, name)))
        )
        // A failed start is tried again with the next message.
        workspace.current.catch(() => (workspace.current = null))
      }
      const files = await workspace.current
      let before = await canvas()
      const replaced = await files.load(before)
      updateWork(w => ({ ...w, preparing: false }))
      signal.throwIfAborted()

      if (transcript.current.length === 0) {
        transcript.current.push({ role: 'system', content: systemPrompt(kind, name, types, files.models) })
      }
      const note = replaced
        ? '\n\n[The member changed the canvas meanwhile: graph.json and scripts/ hold it as it is now.]'
        : ''
      forget(transcript.current)
      transcript.current.push({ role: 'user', content: text + note })

      const steps: Step[] = []
      const shell: AgentTool = {
        name: 'shell',
        description: 'Runs a script in the shell of the workspace, and returns what it printed. The files last between calls.',
        parameters: {
          type: 'object',
          properties: { command: { type: 'string', description: 'The script to run.' } },
          required: ['command'],
        },
        run: async args => {
          const command = String(args.command ?? '')
          if (!command.trim()) return { output: 'error: command is empty' }
          const result = await files.run(command, signal)
          const step: Step = { command, output: (result.stdout + result.stderr).trimEnd(), exitCode: result.exit_code }
          if (step.exitCode === 0 && /\bscript-run\b/.test(command)) step.scripts = await files.scriptsOf(command)
          steps.push(step)
          updateWork(w => ({ ...w, steps: [...w.steps, step] }))
          return { output: `${step.output || '(no output)'}\n[exit code ${step.exitCode}]` }
        },
      }
      const propose: AgentTool = {
        name: 'propose',
        description:
          'Checks graph.json and puts it on the canvas of the member, as a proposal they can save or undo. Refused, with the reasons, when the graph would not run.',
        parameters: {
          type: 'object',
          properties: {
            summary: {
              type: 'string',
              description: 'What changes and why, in the language of the member. Say why a script was needed, if there is one.',
            },
          },
          required: ['summary'],
        },
        run: async args => {
          const collected = await files.collect(signal)
          if ('problems' in collected) {
            return { output: `Not proposed: correct this first.\n${collected.problems}` }
          }
          const now = await canvas()
          const meanwhile = compareGraphs(before, now)
          const places = samePlaces(before, now)
          before = now
          if (!places) {
            await files.beside(now)
            return {
              output:
                'Not proposed: the member moved nodes on the canvas meanwhile. canvas.json holds it as it is now, scripts in the settings of their nodes. Bring these changes into graph.json, then propose again.',
            }
          }
          if (!isUnchanged(meanwhile)) {
            await files.beside(now)
            return {
              output:
                'Not proposed: the member changed the canvas meanwhile. canvas.json holds it as it is now, scripts in the settings of their nodes. Bring these changes into graph.json, then propose again.',
            }
          }
          // The canvas may give the new plugin nodes other IDs.
          const shown = apply(
            reply.id,
            placeProposal(collected.graph, before, n => nodeHeight(n, types), files.laidOut, n => width(n.id))
          )
          await files.proposed(shown, files.laidOut)
          const proposed = new Map(collected.graph.nodes.map(n => [`${n.id}.tengo`, scriptConfig(n)?.script]))
          // A script edited since was not run as proposed.
          const ran = (step: Step) => {
            const scripts = Object.entries(step.scripts ?? {})
            return scripts.length > 0 && scripts.every(([file, script]) => proposed.get(file) === script)
          }
          const scripts = shown.nodes.flatMap(n => {
            const script = scriptConfig(n)?.script
            const old = before.nodes.find(b => b.id === n.id)
            return script && script !== (old && scriptConfig(old)?.script) ? [{ node: n.id, script }] : []
          })
          updateWork(w => ({
            ...w,
            proposal: {
              id: reply.id,
              summary: String(args.summary ?? ''),
              changes: compareGraphs(before, shown),
              scripts,
              tests: steps.filter(ran),
            },
          }))
          ending = '[The graph was proposed.]'
          return { output: 'The graph is on the canvas of the member, who has not saved it yet. graph.json holds it as shown there: new plugin nodes, and their scripts, have other IDs.', final: true }
        },
      }

      const layout: AgentTool = {
        name: 'layout',
        description:
          'Places the nodes of graph.json in columns after their links, clear of each other. The places are kept when you propose: use it when the member asks for a tidier canvas, not to change the graph.',
        parameters: { type: 'object', properties: {} },
        run: async () => {
          try {
            const count = await files.layOut(
              n => nodeHeight(n, types),
              n => width(n.id)
            )
            return { output: `Laid out ${count} nodes in graph.json.` }
          } catch (err) {
            return { output: `error: ${(err as Error).message}` }
          }
        },
      }

      const outcome = await runAgent({
        transcript: transcript.current,
        tools: [shell, propose, layout],
        complete: req => streamCompletion({ ...req, baseUrl, model }),
        signal,
        maxTurns: MAX_TURNS,
        onText: delta => update(t => ({ ...t, content: t.content + delta, reasoning: false })),
        onReasoning: () => update(t => (t.reasoning ? t : { ...t, reasoning: true })),
        onTurn: () => update(t => (t.content && !t.content.endsWith('\n\n') ? { ...t, content: t.content + '\n\n' } : t)),
        onUsage: usage => update(t => ({ ...t, usage })),
      })
      if (outcome === 'truncated') update(t => ({ ...t, truncated: true }))
      if (outcome === 'limit') {
        ending = '[Stopped: too many steps for one message.]'
        updateWork(w => ({ ...w, exhausted: true }))
      }
    }

    run()
      .catch((err: unknown) => {
        update(t => {
          if (signal.aborted) return { ...t, stopped: true }
          const started = err instanceof CompletionError && err.status === 0
          return {
            ...t,
            error: err instanceof Error ? err.message : String(err),
            charged: started || t.reasoning === true || t.content !== '' || t.usage !== undefined,
          }
        })
      })
      .finally(() => {
        updateWork(w => ({ ...w, preparing: false }))
        update(t => ({ ...t, pending: false, reasoning: false, content: t.content.trimEnd() }))
        // A conversation reset meanwhile has a transcript of its own.
        if (running.current === controller) {
          settle(transcript.current, signal.aborted ? '[Stopped by the member.]' : ending)
          running.current = null
          setBusy(false)
        }
      })
  }, [])

  const stop = useCallback(() => running.current?.abort(), [])

  const reset = useCallback(() => {
    close()
    running.current = null
    transcript.current = []
    setBusy(false)
    setTurns([])
    setWork({})
  }, [close])

  return { turns, busy, send, stop, reset, work }
}

/** isEdited tells whether a virtual model on offer is the one being edited. */
function isEdited(proxyName: string, name: string): boolean {
  return proxyName === name || proxyName === `~/${name}`
}
