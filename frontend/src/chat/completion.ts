/**
 * A streamed chat completion on the gateway, in the name of the signed-in
 * member: the request carries the session cookie of the page, so the budgets,
 * the usage and the pipelines apply as for any other request of theirs.
 *
 * This module knows neither React nor the pipeline editor.
 */

export interface ChatMessage {
  role: 'system' | 'user' | 'assistant'
  content: string
}

export interface ChatUsage {
  prompt_tokens: number
  completion_tokens: number
  prompt_tokens_details?: { cached_tokens?: number }
}

export interface CompletionRequest {
  /** Path the application is served under, empty at the root. */
  baseUrl: string
  model: string
  messages: ChatMessage[]
  signal?: AbortSignal
  /** Receives the text of the reply as it comes. */
  onText?: (delta: string) => void
  /** Tells that the model reasons before its reply. */
  onReasoning?: () => void
}

export interface Completion {
  content: string
  finishReason: string | null
  usage: ChatUsage | null
}

/** CompletionError is a request the gateway refused, or a reply it cut short. */
export class CompletionError extends Error {
  /** HTTP status, 0 when the reply had started. */
  readonly status: number

  constructor(message: string, status: number) {
    super(message)
    this.status = status
  }
}

interface Chunk {
  choices?: Array<{ delta?: { content?: string | null; reasoning_content?: string | null }; finish_reason?: string | null }>
  usage?: ChatUsage | null
  error?: { message?: string } | string
}

export async function streamCompletion(req: CompletionRequest): Promise<Completion> {
  const res = await fetch(`${req.baseUrl}/api/v1/chat/completions`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({
      model: req.model,
      messages: req.messages,
      stream: true,
      stream_options: { include_usage: true },
    }),
    signal: req.signal,
  })
  if (!res.ok || !res.body) throw new CompletionError(errorText(await res.text()) || res.statusText, res.status)

  const out: Completion = { content: '', finishReason: null, usage: null }
  for await (const data of sseData(res.body)) {
    if (data === '[DONE]') break
    const chunk = JSON.parse(data) as Chunk
    if (chunk.error) throw new CompletionError(errorText(data) || data, 0)
    if (chunk.usage) out.usage = chunk.usage
    const choice = chunk.choices?.[0]
    if (!choice) continue
    if (choice.finish_reason) out.finishReason = choice.finish_reason
    if (choice.delta?.reasoning_content) req.onReasoning?.()
    if (choice.delta?.content) {
      out.content += choice.delta.content
      req.onText?.(choice.delta.content)
    }
  }
  return out
}

/** sseData yields the data of each server-sent event of a stream. */
export async function* sseData(body: ReadableStream<Uint8Array>): AsyncGenerator<string> {
  const reader = body.getReader()
  const decoder = new TextDecoder()
  let buffer = ''
  let lines: string[] = []
  try {
    for (;;) {
      const { done, value } = await reader.read()
      buffer += done ? decoder.decode() : decoder.decode(value, { stream: true })
      // A CR at the end of a read may be the first half of a CRLF.
      const parts = buffer.split(/\r\n|\n|\r(?!$)/)
      buffer = done ? '' : (parts.pop() ?? '')
      for (const line of parts) {
        if (line.startsWith('data:')) {
          lines.push(line.slice(line.startsWith('data: ') ? 6 : 5))
        } else if (line === '' && lines.length > 0) {
          yield lines.join('\n')
          lines = []
        }
      }
      if (done) {
        if (lines.length > 0) yield lines.join('\n')
        return
      }
    }
  } finally {
    // Stops the download when the caller leaves the loop early.
    reader.cancel().catch(() => undefined)
  }
}

/** errorText reads the message of an error body, whichever shape it has. */
export function errorText(body: string): string {
  try {
    const parsed = JSON.parse(body) as { error?: { message?: string } | string }
    if (typeof parsed.error === 'string') return parsed.error
    return parsed.error?.message ?? ''
  } catch {
    return body.trim().slice(0, 300)
  }
}
