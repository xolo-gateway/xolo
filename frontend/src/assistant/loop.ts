import type { ChatMessage, ChatUsage, Completion, CompletionRequest, ToolDefinition } from '../chat/completion'

/** A tool the agent can use, and what running it gives. */
export interface AgentTool extends ToolDefinition {
  run: (args: Record<string, unknown>, signal: AbortSignal) => Promise<ToolResult>
}

export interface ToolResult {
  /** What the model is told. */
  output: string
  /** The tool ends the work: the model is not asked to go on. */
  final?: boolean
}

export interface AgentRun {
  /** The conversation so far, which the run appends to. It stays one the model
   *  can be sent again, however the run ends. */
  transcript: ChatMessage[]
  tools: AgentTool[]
  complete: (req: Pick<CompletionRequest, 'messages' | 'tools' | 'signal' | 'onText' | 'onReasoning'>) => Promise<Completion>
  signal: AbortSignal
  maxTurns: number
  onText: (delta: string) => void
  onReasoning: () => void
  /** Called as the model is asked to go on after its tools ran. */
  onTurn: () => void
  onUsage: (total: ChatUsage) => void
}

export type AgentOutcome = 'done' | 'truncated' | 'limit'

/**
 * runAgent asks the model for its next step, runs the tools it calls and
 * hands it their results, until it answers without calling any, a tool ends
 * the work, or maxTurns requests were made.
 *
 * A step enters the transcript whole, the reply with the result of each of its
 * calls: an interrupted one is left out, as models refuse a call without a
 * result.
 */
export async function runAgent(run: AgentRun): Promise<AgentOutcome> {
  const total: ChatUsage = { prompt_tokens: 0, completion_tokens: 0, prompt_tokens_details: { cached_tokens: 0 } }
  const tools = run.tools.map(({ name, description, parameters }) => ({ name, description, parameters }))
  for (let turn = 0; turn < run.maxTurns; turn++) {
    if (turn > 0) run.onTurn()
    const reply = await run.complete({
      messages: run.transcript,
      tools,
      signal: run.signal,
      onText: run.onText,
      onReasoning: run.onReasoning,
    })
    if (reply.usage) {
      total.prompt_tokens += reply.usage.prompt_tokens
      total.completion_tokens += reply.usage.completion_tokens
      total.prompt_tokens_details!.cached_tokens! += reply.usage.prompt_tokens_details?.cached_tokens ?? 0
      run.onUsage({ ...total, prompt_tokens_details: { ...total.prompt_tokens_details } })
    }

    // Calls cut short by the token limit, or by the connection, would run on
    // arguments the model did not finish.
    const whole = reply.finishReason !== null && reply.finishReason !== 'length'
    if (reply.toolCalls.length === 0 || !whole) {
      if (reply.content) run.transcript.push({ role: 'assistant', content: reply.content })
      return whole ? 'done' : 'truncated'
    }

    const step: ChatMessage[] = [{ role: 'assistant', content: reply.content, tool_calls: reply.toolCalls }]
    let final = false
    for (const call of reply.toolCalls) {
      const result = await runTool(run, call.function.name, call.function.arguments)
      run.signal.throwIfAborted()
      final ||= result.final === true
      step.push({ role: 'tool', tool_call_id: call.id, content: result.output })
    }
    run.transcript.push(...step)
    if (final) return 'done'
  }
  return 'limit'
}

async function runTool(run: AgentRun, name: string, json: string): Promise<ToolResult> {
  const tool = run.tools.find(candidate => candidate.name === name)
  if (!tool) return { output: `error: there is no tool named "${name}"` }
  let args: unknown
  try {
    args = JSON.parse(json || '{}')
  } catch (err) {
    return { output: `error: the arguments are not valid JSON: ${(err as Error).message}` }
  }
  if (typeof args !== 'object' || args === null || Array.isArray(args)) {
    return { output: 'error: the arguments must be a JSON object' }
  }
  return tool.run(args as Record<string, unknown>, run.signal)
}

/**
 * settle makes a transcript one a model accepts another message after: a
 * question that got nothing is taken back, and results left without a reply
 * get one, as some models refuse a user message right after a tool's.
 */
export function settle(transcript: ChatMessage[], note: string): void {
  const last = transcript[transcript.length - 1]
  if (last?.role === 'user') transcript.pop()
  else if (last?.role === 'tool') transcript.push({ role: 'assistant', content: note })
}

/** What a transcript may hold before it is lightened, in characters. */
const MAX_TRANSCRIPT = 60_000
const FORGOTTEN = '[Output left out since: run the command again if you need it.]'

/**
 * forget leaves the long outputs of earlier messages out of a transcript that
 * has grown: each request sends it whole, and the files may have changed since.
 */
export function forget(transcript: ChatMessage[]): void {
  const size = transcript.reduce((sum, m) => sum + JSON.stringify(m).length, 0)
  if (size <= MAX_TRANSCRIPT) return
  transcript.forEach((message, i) => {
    if (message.role === 'tool' && (message.content ?? '').length > 500) {
      transcript[i] = { ...message, content: FORGOTTEN }
    }
  })
}
