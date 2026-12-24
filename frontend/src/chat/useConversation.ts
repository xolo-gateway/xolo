import { useCallback, useEffect, useRef, useState } from 'react'
import { CompletionError, streamCompletion } from './completion'
import { history, type Turn } from './history'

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
            update(t => {
              if (controller.signal.aborted) return { ...t, stopped: true }
              const started = err instanceof CompletionError && err.status === 0
              return { ...t, error: message(err), charged: started || t.reasoning === true || t.content !== '' }
            })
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

function message(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}
