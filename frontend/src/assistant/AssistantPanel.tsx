import { useEffect, useMemo, useState } from 'react'
import { ChatPanel } from '../chat/ChatPanel'
import { Markdown } from '../chat/Markdown'
import { fetchChatModels, rememberedModel, rememberModel, type CallableModel } from '../chat/models'
import { plural, t } from '../i18n'
import { useAssistant, type AssistantOptions, type Proposal, type Work } from './useAssistant'

const MEMORY = 'assistant'

/**
 * AssistantPanel is the conversation with the design assistant of the editor:
 * the member describes what they want, and reviews on the canvas the graph the
 * agent proposes. The agent runs in the page, in the name of the member.
 */
export function AssistantPanel({
  hidden,
  orgSlug,
  undoable,
  onUndo,
  onClose,
  ...options
}: Omit<AssistantOptions, 'model'> & {
  hidden: boolean
  orgSlug: string
  /** The proposal the canvas shows, which can still be taken back. */
  undoable: number | null
  onUndo: () => void
  onClose: () => void
}) {
  const [listed, setListed] = useState<CallableModel[] | null>(null)
  const [failed, setFailed] = useState(false)
  const [picked, setPicked] = useState(() => rememberedModel(MEMORY))

  useEffect(() => {
    let live = true
    fetchChatModels(options.baseUrl).then(
      models => live && setListed(models),
      () => live && setFailed(true)
    )
    return () => {
      live = false
    }
  }, [options.baseUrl])

  // The agent works through tools, and charges the organization it works for. A
  // personal model has none: any model the member may call does.
  const models = useMemo(
    () => (listed ?? []).filter(m => m.tools && (!orgSlug || m.id.startsWith(`${orgSlug}/`))),
    [listed, orgSlug]
  )
  const model = models.some(m => m.id === picked) ? picked : ''
  const { work, ...conversation } = useAssistant({ ...options, model })

  return (
    <ChatPanel
      title={t('assistant.title')}
      empty={t('assistant.empty')}
      hidden={hidden}
      wide
      model={model}
      models={models}
      onModelChange={id => {
        setPicked(id)
        rememberModel(MEMORY, id)
      }}
      onClose={onClose}
      conversation={conversation}
      details={turn =>
        work[turn.id] && <WorkDetails work={work[turn.id]} undoable={undoable === turn.id} onUndo={onUndo} />
      }
      note={
        <>
          <p className="chat-panel__note">{t('assistant.note')}</p>
          {listed !== null && models.length === 0 && (
            <p className="chat-panel__note chat-panel__note--warn">{t('assistant.noModel')}</p>
          )}
          {failed && <p className="chat-panel__note chat-panel__note--warn">{t('test.modelsFailed')}</p>}
        </>
      }
    />
  )
}

function WorkDetails({ work, undoable, onUndo }: { work: Work; undoable: boolean; onUndo: () => void }) {
  return (
    <>
      {work.preparing && <div className="chat-panel__meta">{t('assistant.preparing')}</div>}
      {work.steps.length > 0 && (
        <details className="assistant__steps">
          <summary>{plural('assistant.steps', work.steps.length)}</summary>
          {work.steps.map((step, i) => (
            <details key={i} className="assistant__step">
              <summary className={step.exitCode === 0 ? undefined : 'assistant__step--failed'}>
                <code>{step.command.trim().split('\n')[0]}</code>
              </summary>
              <pre>{step.command.trim()}</pre>
              <pre>{step.output || t('assistant.noOutput')}</pre>
            </details>
          ))}
        </details>
      )}
      {work.proposal && <ProposalCard proposal={work.proposal} undoable={undoable} onUndo={onUndo} />}
      {work.exhausted && <div className="chat-panel__error">{t('assistant.exhausted')}</div>}
    </>
  )
}

function ProposalCard({ proposal, undoable, onUndo }: { proposal: Proposal; undoable: boolean; onUndo: () => void }) {
  const { added, removed, modified, moved, links } = proposal.changes
  const changes = [
    [t('assistant.added'), added],
    [t('assistant.modified'), modified],
    [t('assistant.removed'), removed],
    [t('assistant.moved'), moved],
  ] as const
  return (
    <section className="assistant__proposal" aria-label={t('assistant.proposal')}>
      <h3>{t('assistant.proposal')}</h3>
      <Markdown text={proposal.summary} />
      <ul>
        {changes.map(
          ([label, nodes]) =>
            nodes.length > 0 && (
              <li key={label}>
                {label} <code>{nodes.join(', ')}</code>
              </li>
            )
        )}
        {links > 0 && <li>{plural('assistant.links', links)}</li>}
      </ul>
      {proposal.scripts.map(({ node, script }) => (
        <details key={node} open>
          <summary>
            {t('assistant.script')} <code>{node}</code>
          </summary>
          <pre>{script}</pre>
        </details>
      ))}
      {proposal.tests.length > 0 && (
        <details>
          <summary>{plural('assistant.tests', proposal.tests.length)}</summary>
          {proposal.tests.map((run, i) => (
            <div key={i}>
              <pre>{run.command.trim()}</pre>
              <pre>{run.output}</pre>
            </div>
          ))}
        </details>
      )}
      {undoable ? (
        <>
          <p className="chat-panel__meta">{t('assistant.notSaved')}</p>
          <button type="button" className="pipeline-editor__btn" onClick={onUndo}>
            {t('assistant.undo')}
          </button>
        </>
      ) : (
        <p className="chat-panel__meta">{t('assistant.past')}</p>
      )}
    </section>
  )
}
