import { useEffect, useMemo, useState } from 'react'
import { ChatPanel } from './chat/ChatPanel'
import { fetchChatModels, type CallableModel } from './chat/models'
import { useConversation } from './chat/useConversation'
import { t } from './i18n'

/** ModelChat is the page trying a model: a conversation with it, or with another of the member's. */
export function ModelChat({ baseUrl, initial }: { baseUrl: string; initial: string }) {
  const [listed, setListed] = useState<CallableModel[]>([])
  const [failed, setFailed] = useState(false)
  const [model, setModel] = useState(initial)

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

  // The model asked for is always on offer: the gateway says why it refuses
  // one the member cannot call.
  const models = useMemo(
    () =>
      initial && !listed.some(m => m.id === initial)
        ? [{ id: initial, localName: initial, tools: false }, ...listed]
        : listed,
    [listed, initial]
  )

  const conversation = useConversation(baseUrl, model)

  return (
    <ChatPanel
      page
      title={t('try.title')}
      empty={t('chat.empty')}
      conversation={conversation}
      model={model}
      models={models}
      onModelChange={id => {
        setModel(id)
        // Reloading the page, or sharing it, keeps the model.
        const url = new URL(window.location.href)
        url.searchParams.set('model', id)
        window.history.replaceState(window.history.state, '', url)
      }}
      note={
        <>
          <p className="chat-panel__note">{t('try.note')}</p>
          {failed && <p className="chat-panel__note chat-panel__note--warn">{t('test.modelsFailed')}</p>}
        </>
      }
    />
  )
}
