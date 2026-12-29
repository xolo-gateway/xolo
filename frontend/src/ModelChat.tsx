import { useEffect, useMemo, useState } from 'react'
import { ChatPanel } from './chat/ChatPanel'
import { fetchChatModels, type CallableModel } from './chat/models'
import { useConversation } from './chat/useConversation'
import { t } from './i18n'

/**
 * ModelChat opens a conversation beside a page listing or editing models. The
 * page names a model on each of its buttons (data-try-model). The clicks are
 * caught on the document: the page may swap its buttons. The click that loaded
 * this bundle came before it: its model is the initial one.
 */
export function ModelChat({ baseUrl, initial }: { baseUrl: string; initial?: string }) {
  const [tried, setTried] = useState<string | null>(initial ?? null)

  useEffect(() => {
    const onClick = (event: MouseEvent) => {
      const button = event.target instanceof Element ? event.target.closest<HTMLElement>('[data-try-model]') : null
      if (!button?.dataset.tryModel) return
      setTried(button.dataset.tryModel)
    }
    document.addEventListener('click', onClick)
    return () => document.removeEventListener('click', onClick)
  }, [])

  if (tried === null) return null
  return (
    // Another model starts another conversation.
    <TryPanel
      key={tried}
      baseUrl={baseUrl}
      tried={tried}
      onClose={() => {
        setTried(null)
        document.querySelector<HTMLElement>(`[data-try-model="${CSS.escape(tried)}"]`)?.focus()
      }}
    />
  )
}

function TryPanel({ baseUrl, tried, onClose }: { baseUrl: string; tried: string; onClose: () => void }) {
  const [listed, setListed] = useState<CallableModel[]>([])
  const [failed, setFailed] = useState(false)
  const [model, setModel] = useState(tried)

  useEffect(() => {
    let live = true
    fetchChatModels(baseUrl).then(
      models => live && setListed(models),
      () => live && setFailed(true)
    )
    return () => {
      live = false
    }
  }, [baseUrl])

  // The model tried is always on offer: the gateway says why it refuses one
  // the member cannot call.
  const models = useMemo(
    () => (listed.some(m => m.id === tried) ? listed : [{ id: tried, localName: tried, tools: false }, ...listed]),
    [listed, tried]
  )

  const conversation = useConversation(baseUrl, model)

  return (
    <ChatPanel
      title={t('try.title')}
      empty={t('chat.empty')}
      conversation={conversation}
      model={model}
      models={models}
      onModelChange={setModel}
      onClose={onClose}
      note={
        <>
          <p className="chat-panel__note">{t('try.note')}</p>
          {failed && <p className="chat-panel__note chat-panel__note--warn">{t('test.modelsFailed')}</p>}
        </>
      }
    />
  )
}
