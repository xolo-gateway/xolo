import { useEffect, useMemo, useState } from 'react'
import { ChatPanel } from './chat/ChatPanel'
import { fetchChatModels, rememberedModel, rememberModel, type CallableModel } from './chat/models'
import { useConversation } from './chat/useConversation'
import { fetchMiddlewareScope, fetchPipelineModels } from './api'
import { t } from './i18n'
import { targetNames } from './middlewareTargets'

/**
 * TestPanel tries the pipeline being edited, as saved: a virtual model is
 * called by its name, and a middleware through a model it applies to, which the
 * member picks: a request to any other would not run it, and look like a test.
 */
export function TestPanel({
  baseUrl,
  edited,
  middlewareId,
  memoryKey,
  orgSlug,
  dirty,
  onClose,
}: {
  baseUrl: string
  /** The name the edited virtual model is called by, null for a middleware. */
  edited: string | null
  /** The edited middleware, null for a model. */
  middlewareId: string | null
  /** What the model picked for a middleware is remembered under. */
  memoryKey: string
  orgSlug: string
  /** The canvas holds changes that are not saved. */
  dirty: boolean
  onClose: () => void
}) {
  const [listed, setListed] = useState<CallableModel[] | null>(null)
  const [failed, setFailed] = useState(false)
  // What the edited middleware runs on: undefined until known.
  const [enabled, setEnabled] = useState(true)
  const [untargeted, setUntargeted] = useState(false)
  const [targets, setTargets] = useState<Set<string> | null | undefined>(middlewareId ? undefined : null)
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

  // The settings are edited on another page: read when the panel opens.
  useEffect(() => {
    if (!middlewareId) return
    let live = true
    Promise.all([fetchMiddlewareScope(middlewareId), fetchPipelineModels()]).then(
      ([scope, options]) => {
        if (!live) return
        // Deleted meanwhile.
        if (!scope) return setFailed(true)
        setEnabled(scope.enabled)
        setUntargeted(!scope.appliesToAll && !scope.targets?.length)
        setTargets(targetNames(scope, options))
      },
      () => live && setFailed(true)
    )
    return () => {
      live = false
    }
  }, [middlewareId])

  // The other models of the organization serve as a comparison. The edited one
  // is always on offer: the list leaves out an unpublished model, and the
  // gateway then says why it refuses it.
  const models = useMemo(() => {
    if (targets === undefined) return []
    const out = (listed ?? []).filter(
      m => (!orgSlug || m.id.startsWith(`${orgSlug}/`)) && (targets === null || targets.has(m.localName))
    )
    return edited && !out.some(m => m.id === edited) ? [{ id: edited, localName: edited, tools: false }, ...out] : out
  }, [listed, orgSlug, edited, targets])

  // A remembered model may be gone, or withdrawn from the member.
  const current = model === edited || models.some(m => m.id === model) ? model : ''

  // It has targets, none of which the member can call: a disabled or
  // unpublished model, or one not granted to them.
  const unreachable =
    middlewareId !== null && listed !== null && targets !== undefined && !untargeted && models.length === 0

  const conversation = useConversation(baseUrl, current)

  return (
    <ChatPanel
      title={t('test.title')}
      empty={t('chat.empty')}
      conversation={conversation}
      model={current}
      models={models}
      onModelChange={id => {
        setModel(id)
        if (!edited) rememberModel(memoryKey, id)
      }}
      onClose={onClose}
      note={
        <>
          {middlewareId && <p className="chat-panel__note">{t('test.middleware')}</p>}
          {!enabled && <p className="chat-panel__note chat-panel__note--warn">{t('test.disabled')}</p>}
          {untargeted && <p className="chat-panel__note chat-panel__note--warn">{t('test.noTarget')}</p>}
          {unreachable && <p className="chat-panel__note chat-panel__note--warn">{t('test.noCallable')}</p>}
          <p className={`chat-panel__note${dirty ? ' chat-panel__note--warn' : ''}`}>
            {t(dirty ? 'test.unsaved' : 'test.saved')}
          </p>
          {failed && <p className="chat-panel__note chat-panel__note--warn">{t('test.modelsFailed')}</p>}
        </>
      }
    />
  )
}
