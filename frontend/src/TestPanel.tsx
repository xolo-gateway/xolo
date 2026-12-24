import { useEffect, useMemo, useState } from 'react'
import { ChatPanel } from './chat/ChatPanel'
import { fetchChatModels, rememberedModel, rememberModel, type CallableModel } from './chat/models'
import { t } from './i18n'

/**
 * TestPanel tries the pipeline being edited, as saved: a virtual model is
 * called by its name, and a middleware through the models of its organization
 * it may apply to, which the member picks.
 */
export function TestPanel({
  baseUrl,
  edited,
  memoryKey,
  orgSlug,
  dirty,
  onClose,
}: {
  baseUrl: string
  /** The name the edited virtual model is called by, null for a middleware. */
  edited: string | null
  /** What the model picked for a middleware is remembered under. */
  memoryKey: string
  orgSlug: string
  /** The canvas holds changes that are not saved. */
  dirty: boolean
  onClose: () => void
}) {
  const [listed, setListed] = useState<CallableModel[]>([])
  const [failed, setFailed] = useState(false)
  const [model, setModel] = useState(edited ?? rememberedModel(memoryKey))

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

  // The other models of the organization serve as a comparison. The edited one
  // is always on offer: the list leaves out an unpublished model, and the
  // gateway then says why it refuses it.
  const models = useMemo(() => {
    const out = orgSlug ? listed.filter(m => m.id.startsWith(`${orgSlug}/`)) : listed
    return edited && !out.some(m => m.id === edited) ? [{ id: edited }, ...out] : out
  }, [listed, orgSlug, edited])

  // A remembered model may be gone, or withdrawn from the member.
  const current = model === edited || models.some(m => m.id === model) ? model : ''

  return (
    <ChatPanel
      title={t('test.title')}
      baseUrl={baseUrl}
      model={current}
      models={models}
      onModelChange={id => {
        setModel(id)
        if (!edited) rememberModel(memoryKey, id)
      }}
      onClose={onClose}
      note={
        <>
          {!edited && <p className="chat-panel__note">{t('test.middleware')}</p>}
          <p className={`chat-panel__note${dirty ? ' chat-panel__note--warn' : ''}`}>
            {t(dirty ? 'test.unsaved' : 'test.saved')}
          </p>
          {failed && <p className="chat-panel__note chat-panel__note--warn">{t('test.modelsFailed')}</p>}
        </>
      }
    />
  )
}
