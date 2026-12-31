import type { Node } from '@xyflow/react'
import type { NodeTypeDescriptor, PipelineNodeType } from '../types'
import { locale, plural, t } from '../i18n'
import { rangesSummary, type DateRangeData } from './dateRange'

/**
 * builtinTitle names a built-in logic node: the author's label when there is
 * one, the node type otherwise. The type is what a reader recognises first on
 * a canvas; how the node is configured is the subtitle's job (see
 * builtinSummary).
 */
export function builtinTitle(kind: PipelineNodeType, data: Record<string, unknown>): string {
  const label = typeof data.label === 'string' ? data.label.trim() : ''
  return label || kind
}

/**
 * builtinSummary condenses a node's configuration into a few characters, the
 * way a reader would say it: "> 0.6" for a comparison, "avg" for a math node,
 * "10 % par utilisateur" for a sample. Empty when there is nothing to say.
 */
export function builtinSummary(kind: PipelineNodeType, data: Record<string, unknown>): string {
  switch (kind) {
    case 'compare': {
      const op = (data.op as string) ?? 'gt'
      const sym: Record<string, string> = { gt: '>', gte: '≥', lt: '<', lte: '≤', eq: '=', ne: '≠' }
      const expected = typeof data.expected === 'string' ? data.expected.trim() : ''
      // The summary cannot see the wiring, so a residual expected string
      // with an ordering operator falls back to the numeric reading; the
      // validation banner is where a wrong text setup gets reported.
      if (expected && (op === 'eq' || op === 'ne')) return `${sym[op]} "${expected}"`
      return `${sym[op] ?? op} ${data.threshold ?? 0.5}`
    }
    case 'select':
      return 'condition ? when_true : when_false'
    case 'math':
      return (data.op as string) || 'sum'
    case 'sample': {
      const key = (data.key as string) ?? 'user'
      const by: Record<string, string> = {
        user: t('summary.sample.user'),
        token: t('summary.sample.token'),
        random: t('summary.sample.random'),
      }
      return t('summary.sample', { percent: String(data.percent ?? 10), by: by[key] ?? key })
    }
    case 'context':
      return (data.timezone as string) || 'UTC'
    case 'date_range':
      return rangesSummary((data as DateRangeData).ranges, locale) || t('node.unconfigured')
    case 'trace': {
      const inputs = (data.inputs as Array<{ name?: string }> | undefined) ?? []
      return plural('summary.trace.ports', inputs.length)
    }
    case 'block': {
      const message = ((data.message as string) ?? '').trim()
      if (!message) return t('summary.block.default')
      return message.length > 32 ? message.slice(0, 32) + '…' : message
    }
    case 'note': {
      const text = ((data.text as string) ?? '').trim()
      const first = text.split('\n')[0]
      return first ? (first.length > 32 ? first.slice(0, 32) + '…' : first) : ''
    }
    case 'model_fallback': {
      const models = (data.models as string[] | undefined)?.filter(Boolean) ?? []
      if (models.length === 0) return t('node.unconfigured')
      return models.length > 1 ? `${models[0]} +${models.length - 1}` : models[0]
    }
    default:
      return ''
  }
}

/** LABELLED_KINDS are the built-in kinds whose title can be set by hand. */
export const LABELLED_KINDS: ReadonlySet<PipelineNodeType> = new Set<PipelineNodeType>([
  'model',
  'model_ref',
  'model_fallback',
  'value',
  'compare',
  'select',
  'math',
  'sample',
  'context',
  'date_range',
  'trace',
  'block',
])

/** descriptorOf reads the catalog descriptor the editor attached to a node. */
export function descriptorOf(node: Node): NodeTypeDescriptor | undefined {
  return (node.data as { __descriptor?: NodeTypeDescriptor }).__descriptor
}
