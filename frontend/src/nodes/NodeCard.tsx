import { useEffect, type ReactNode } from 'react'
import { useNodeId, useUpdateNodeInternals } from '@xyflow/react'
import type { PipelineNodeType } from '../types'
import { KIND_LABEL, NodeKindIcon } from './kind'
import { InputPortRow, OutputPortRow } from './PortRow'
import { formatDuration, useOverlay, type OverlayNode } from '../overlay'
import { locale, t } from '../i18n'

export interface CardPort {
  name: string
  port_type: string
  label?: string
}

interface NodeCardProps {
  kind: PipelineNodeType
  /** The node's own name — a model proxy name, a plugin name, "requête"… */
  title: string
  /** The grey line under the title: a version, a role, a value type. */
  subtitle?: string
  inputs?: CardPort[]
  outputs?: CardPort[]
  /** Extra content between the title and the ports (the value editor). */
  children?: ReactNode
}

/**
 * NodeCard is the single shape every node on the canvas takes: a kind band in
 * small caps, the node's own name in monospace, an optional grey subtitle, then
 * the ports.
 *
 * The five node components used to each lay this out themselves, which is how
 * they ended up with different paddings and three different notions of what the
 * header holds. The kind band is what the mockup leads with — a reader scans the
 * canvas for "which of these is the model", not for a name they chose.
 */
export function NodeCard({ kind, title, subtitle, inputs = [], outputs = [], children }: NodeCardProps) {
  // The sink is where the response leaves: the engine never runs it, and it
  // has nothing to say about the request.
  const requestOverlay = useOverlay()
  const overlay = kind === 'sink' ? null : requestOverlay
  const nodeId = useNodeId()

  // React Flow measures the handles again only when the node changes size. A
  // port added on a row that already exists, or renamed, leaves the size alone:
  // without this, no edge can attach to it until the page is reloaded.
  const updateNodeInternals = useUpdateNodeInternals()
  const portNames = JSON.stringify([inputs.map(p => p.name), outputs.map(p => p.name)])
  useEffect(() => {
    if (nodeId) updateNodeInternals(nodeId)
  }, [nodeId, portNames, updateNodeInternals])

  const ran = overlay && nodeId ? overlay.nodes[nodeId] : undefined
  // A truncated trace dropped spans: an absent node may have run.
  const overlayClass = overlay
    ? ran
      ? ` pipeline-node--ran pipeline-node--status-${ran.status || 'ok'}${ran.slowest ? ' pipeline-node--slowest' : ''}`
      : overlay.truncated
        ? ''
        : ' pipeline-node--not-run'
    : ''
  return (
    <div className={`pipeline-node pipeline-node--${kind}${overlayClass}`}>
      <div className="pipeline-node__kind">
        <NodeKindIcon kind={kind} />
        {KIND_LABEL[kind]}
      </div>

      <div className="pipeline-node__identity">
        <div className="pipeline-node__title">{title}</div>
        {subtitle && <div className="pipeline-node__subtitle">{subtitle}</div>}
      </div>

      {children}

      {overlay && <OverlayBadges kind={kind} ran={ran} truncated={overlay.truncated} />}

      {(inputs.length > 0 || outputs.length > 0) && (
        <div className="pipeline-node__ports">
          <div className="pipeline-node__ports-col">
            {inputs.map(p => (
              <InputPortRow key={p.name} portId={p.name} label={p.label} portType={p.port_type} />
            ))}
          </div>
          <div className="pipeline-node__ports-col">
            {outputs.map(p => (
              <OutputPortRow key={p.name} portId={p.name} label={p.label} portType={p.port_type} />
            ))}
          </div>
        </div>
      )}
    </div>
  )
}

/** OverlayBadges says what the node did for the request laid over the graph. */
function OverlayBadges({ kind, ran, truncated }: { kind: PipelineNodeType; ran?: OverlayNode; truncated: boolean }) {
  if (!ran) {
    return (
      <div className="pipeline-node__overlay">
        <span className="pipeline-node__overlay-chip pipeline-node__overlay-chip--muted">
          {t(truncated ? 'overlay.notTraced' : 'overlay.notRun')}
        </span>
      </div>
    )
  }
  const chips: Array<{ label: string; tone?: string; title?: string }> = []
  chips.push({ label: formatDuration(ran.forward_us, locale), title: t('overlay.forward') })
  if (ran.backward_us > 0) chips.push({ label: `↩ ${formatDuration(ran.backward_us, locale)}`, title: t('overlay.backward') })
  if (ran.model_us) chips.push({ label: t('overlay.modelCall', { duration: formatDuration(ran.model_us, locale) }), tone: 'info' })
  if (ran.runs > 1) chips.push({ label: `×${ran.runs}`, title: t('overlay.runs', { count: ran.runs }) })
  for (const branch of ran.branches ?? []) {
    chips.push({ label: t(branch === 'when_true' ? 'overlay.branch.true' : 'overlay.branch.false'), tone: 'info' })
  }
  for (const selected of ran.selected ?? []) {
    chips.push({ label: t(selected === 'true' ? 'overlay.sample.selected' : 'overlay.sample.skipped'), tone: 'info' })
  }
  if (ran.status === 'rejected') chips.push({ label: t(kind === 'block' ? 'overlay.status.blocked' : 'overlay.status.rejected'), tone: 'negative' })
  else if (ran.status === 'error') chips.push({ label: ran.http_status ? `HTTP ${ran.http_status}` : errorClassLabel(ran.error_class), tone: 'negative' })
  else if (ran.status === 'skipped' || ran.status === 'unfinished') chips.push({ label: t(ran.status === 'skipped' ? 'overlay.status.skipped' : 'overlay.status.unfinished'), tone: 'warning' })
  if (ran.slowest) chips.push({ label: t('overlay.slowest'), tone: 'warning' })
  return (
    <div className="pipeline-node__overlay">
      {chips.map((c, i) => (
        <span key={i} title={c.title} className={`pipeline-node__overlay-chip${c.tone ? ` pipeline-node__overlay-chip--${c.tone}` : ''}`}>
          {c.label}
        </span>
      ))}
    </div>
  )
}

/** errorClassLabel names an error class, the class itself when it has no label. */
function errorClassLabel(errorClass?: string): string {
  switch (errorClass) {
    case 'timeout':
      return t('overlay.class.timeout')
    case 'canceled':
      return t('overlay.class.canceled')
    case 'truncated':
      return t('overlay.class.truncated')
    case 'access':
      return t('overlay.class.access')
    case undefined:
    case '':
    case 'error':
      return t('overlay.status.error')
    default:
      return errorClass
  }
}
