import { useEffect, useId, useRef, useState, type FormEvent, type KeyboardEvent, type ReactNode } from 'react'
import { t } from '../i18n'
import type { CallableModel } from './models'
import type { Turn } from './history'
import { Markdown } from './Markdown'
import type { Conversation } from './useConversation'

/**
 * ChatPanel is a conversation with a model of the gateway: it shows the
 * replies as they come and lets the member stop them. What the conversation
 * is for is up to the caller, which chooses the models on offer and the note
 * above them.
 */
export function ChatPanel({
  title,
  note,
  empty,
  conversation: { turns, busy, send, stop, reset },
  details,
  hidden,
  wide,
  page,
  model,
  models,
  onModelChange,
  onClose,
}: {
  title: string
  note?: ReactNode
  /** What the member reads before their first message. */
  empty: string
  conversation: Conversation
  /** What the caller shows of a reply below its text. */
  details?: (turn: Turn) => ReactNode
  /** Keeps the conversation out of sight without ending it. */
  hidden?: boolean
  /** Gives more room to what the replies hold, such as code. */
  wide?: boolean
  /** Fills the page it is alone on, rather than its side. */
  page?: boolean
  /** The model the messages are sent to, empty for none chosen. */
  model: string
  models: CallableModel[]
  onModelChange: (id: string) => void
  /** Absent when the conversation cannot be closed: it is the page. */
  onClose?: () => void
}) {
  const modelId = useId()
  const [draft, setDraft] = useState('')
  const input = useRef<HTMLTextAreaElement>(null)
  const log = useRef<HTMLDivElement>(null)

  useEffect(() => {
    if (!hidden) input.current?.focus()
  }, [hidden])

  // Follow the reply, unless the member scrolled up to read.
  const following = useRef(true)
  useEffect(() => {
    if (log.current && following.current) log.current.scrollTop = log.current.scrollHeight
  }, [turns])

  function submit(e?: FormEvent) {
    e?.preventDefault()
    const text = draft.trim()
    if (!text || busy || !model) return
    following.current = true
    setDraft('')
    send(text)
  }

  function onKeyDown(e: KeyboardEvent) {
    // Enter also validates a composed character: not a message then.
    if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing) submit(e as unknown as FormEvent)
  }

  return (
    <aside className={`chat-panel${wide ? ' chat-panel--wide' : ''}${page ? ' chat-panel--page' : ''}`} aria-label={title} hidden={hidden}>
      <header className="chat-panel__header">
        <span className="chat-panel__title">{title}</span>
        <button type="button" className="pipeline-editor__btn" onClick={reset} disabled={turns.length === 0}>
          {t('chat.reset')}
        </button>
        {onClose && (
          <button type="button" className="pipeline-editor__btn" onClick={onClose} aria-label={t('chat.close')} title={t('chat.close')}>
            ✕
          </button>
        )}
      </header>

      <div className="chat-panel__settings">
        <label className="chat-panel__label" htmlFor={modelId}>
          {t('chat.model')}
        </label>
        <select
          id={modelId}
          className="chat-panel__select"
          value={model}
          disabled={busy}
          onChange={e => onModelChange(e.target.value)}
        >
          {!model && <option value="">{t('chat.model.choose')}</option>}
          {models.map(m => (
            <option key={m.id} value={m.id}>
              {m.id}
            </option>
          ))}
        </select>
        {note}
      </div>

      <div
        ref={log}
        className="chat-panel__log"
        role="log"
        aria-busy={busy}
        onScroll={e => {
          const el = e.currentTarget
          following.current = el.scrollHeight - el.scrollTop - el.clientHeight < 40
        }}
      >
        {turns.length === 0 && <p className="chat-panel__empty">{empty}</p>}
        {turns.map(turn => (
          <Message key={turn.id} turn={turn} details={details?.(turn)} />
        ))}
      </div>

      <form className="chat-panel__form" onSubmit={submit}>
        <textarea
          ref={input}
          className="chat-panel__input"
          rows={3}
          value={draft}
          placeholder={t('chat.input.placeholder')}
          aria-label={t('chat.input.label')}
          onChange={e => setDraft(e.target.value)}
          onKeyDown={onKeyDown}
        />
        {busy ? (
          <button type="button" className="pipeline-editor__btn" onClick={stop}>
            {t('chat.stop')}
          </button>
        ) : (
          <button
            type="submit"
            className="pipeline-editor__btn pipeline-editor__btn--primary"
            disabled={!model || draft.trim() === ''}
          >
            {t('chat.send')}
          </button>
        )}
      </form>
    </aside>
  )
}

function Message({ turn, details }: { turn: Turn; details?: ReactNode }) {
  const cached = turn.usage?.prompt_tokens_details?.cached_tokens ?? 0
  return (
    <div className={`chat-panel__message chat-panel__message--${turn.role}`}>
      <div className="chat-panel__author">
        {turn.role === 'user' ? t('chat.role.user') : <span className="chat-panel__model">{turn.model}</span>}
      </div>
      {turn.content &&
        (turn.role === 'user' ? (
          <div className="chat-panel__content">{turn.content}</div>
        ) : (
          <Markdown text={turn.content} />
        ))}
      {turn.pending && !turn.content && (
        <div className="chat-panel__meta">{t(turn.reasoning ? 'chat.reasoning' : 'chat.waiting')}</div>
      )}
      {details}
      {turn.stopped && <div className="chat-panel__meta">{t('chat.stopped')}</div>}
      {turn.truncated && <div className="chat-panel__error">{t('chat.truncated')}</div>}
      {turn.error && (
        <div className="chat-panel__error" role="alert">
          {t('chat.error', { message: turn.error })}
        </div>
      )}
      {(turn.charged || turn.truncated) && <div className="chat-panel__meta">{t('chat.error.charged')}</div>}
      {turn.usage && (
        <div className="chat-panel__meta">
          {t('chat.usage', { prompt: turn.usage.prompt_tokens, completion: turn.usage.completion_tokens })}
          {cached > 0 && ` · ${t('chat.usage.cached', { count: cached })}`}
        </div>
      )}
    </div>
  )
}
