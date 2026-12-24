import type { ChatMessage, ChatUsage } from './completion'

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
  /** The failed reply had started: its tokens are charged. */
  charged?: boolean
  usage?: ChatUsage | null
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
