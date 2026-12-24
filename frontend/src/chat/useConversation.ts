import { useCallback, useEffect, useRef, useState } from 'react'
import { streamCompletion, type ChatMessage, type ChatUsage } from './completion'

export interface Turn {
  id: number
  role: 'user' | 'assistant'
  content: string
  /** The model a reply comes from: it can change during a conversation. */
  model?: string
  /** The reply is being written. */
  pending?: boolean
  /** The model reasons and has not started its reply. */
  reasoning?: boolean
  /** The member stopped the reply. */
  stopped?: boolean
  /** The reply ended without the model saying it was done. */
  truncated?: boolean
  /** Why the reply failed. */
  error?: string
  usage?: ChatUsage | null
}

export interface Conversation {
  turns: Turn[]
  busy: boolean
  send: (text: string) => void
  stop: () => void
  reset: () => void
}

/**
 * useConversation holds a conversation with a model of the gateway. It lives
 * in the memory of the page: nothing is stored.
 */
export function useConversation(baseUrl: string, model: string): Conversation {
  const [turns, setTurns] = useState<Turn[]>([])
  const running = useRef<AbortController | null>(null)
  const nextId = useRef(1)
  const [busy, setBusy] = useState(false)

  // A reply nobody will read still costs its tokens: stop it with the panel.
  useEffect(() => () => running.current?.abort(), [])

  const send = useCallback(
    (text: string) => {
      if (running.current || !model) return
      const controller = new AbortController()
      running.current = controller
      setBusy(true)

      const user: Turn = { id: nextId.current++, role: 'user', content: text }
      const reply: Turn = { id: nextId.current++, role: 'assistant', content: '', model, pending: true }
      const update = (patch: (t: Turn) => Turn) =>
        setTurns(ts => ts.map(t => (t.id === reply.id ? patch(t) : t)))
      const messages = [...history(turns), { role: 'user' as const, content: text }]
      setTurns(ts => [...ts, user, reply])

      streamCompletion({
        baseUrl,
        model,
        messages,
        signal: controller.signal,
        onText: delta => update(t => ({ ...t, content: t.content + delta, reasoning: false })),
        onReasoning: () => update(t => (t.reasoning || t.content ? t : { ...t, reasoning: true })),
      })
        .then(
          done => update(t => ({ ...t, usage: done.usage, truncated: done.finishReason === null })),
          (err: unknown) =>
            update(t => (controller.signal.aborted ? { ...t, stopped: true } : { ...t, error: message(err) }))
        )
        .finally(() => {
          update(t => ({ ...t, pending: false, reasoning: false }))
          // A conversation reset meanwhile may have started another reply.
          if (running.current === controller) {
            running.current = null
            setBusy(false)
          }
        })
    },
    [baseUrl, model, turns]
  )

  const stop = useCallback(() => running.current?.abort(), [])

  const reset = useCallback(() => {
    running.current?.abort()
    running.current = null
    setBusy(false)
    setTurns([])
  }, [])

  return { turns, busy, send, stop, reset }
}

/**
 * history is what the model is given of the turns so far. A question that got
 * no reply is left out with it: two user messages in a row are refused by some
 * models, and the failure was not the model's to remember.
 */
export function history(turns: Turn[]): ChatMessage[] {
  const out: ChatMessage[] = []
  for (let i = 0; i + 1 < turns.length; i += 2) {
    if (!turns[i + 1].content) continue
    out.push({ role: 'user', content: turns[i].content }, { role: 'assistant', content: turns[i + 1].content })
  }
  return out
}

function message(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}
