import { createContext, useContext } from 'react'
import type { Edge } from '@xyflow/react'

/**
 * A request laid over the graph, read-only: what each node did for it. The
 * server writes it on the mount element (data-overlay) when the editor opens
 * from a request's details; see common.PipelineOverlay.
 */
export interface PipelineOverlay {
  request_id: string
  created_at: string
  rejected: boolean
  /** The trace reached its span limit: an absent node may have run. */
  truncated: boolean
  /** The graph was modified after the request: it may have changed since. */
  changed: boolean
  nodes: Record<string, OverlayNode>
}

export interface OverlayNode {
  forward_us: number
  backward_us: number
  model_us?: number
  runs: number
  status: '' | 'ok' | 'error' | 'rejected' | 'skipped' | 'unfinished'
  error_class?: string
  http_status?: number
  /** Every input a select passed on: a node reached twice may take both. */
  branches?: Array<'when_true' | 'when_false'>
  /** Every decision of a sample node, for the same reason. */
  selected?: Array<'true' | 'false'>
  slowest?: boolean
}

/** readOverlay returns the overlay of the page, null for the editor itself. */
export function readOverlay(): PipelineOverlay | null {
  const raw = document.getElementById('pipeline-editor-root')?.dataset.overlay
  if (!raw) return null
  try {
    const overlay = JSON.parse(raw) as PipelineOverlay
    overlay.nodes ??= {}
    return overlay
  } catch {
    return null
  }
}

/** overlayBack is where the overlay banner leads back to. */
export function overlayBack(): string {
  return document.getElementById('pipeline-editor-root')?.dataset.overlayBack ?? ''
}

export const OverlayContext = createContext<PipelineOverlay | null>(null)

export function useOverlay(): PipelineOverlay | null {
  return useContext(OverlayContext)
}

/**
 * overlayEdges marks the edges the request took: both ends ran, and, into a
 * select node, the input it passed on. The others are dimmed.
 */
export function overlayEdges(edges: Edge[], overlay: PipelineOverlay, sinks: Set<string>): Edge[] {
  return edges.map(e => {
    const source = overlay.nodes[e.source]
    const target = overlay.nodes[e.target]
    // The sink is where the response leaves: the engine never runs it.
    const targetSeen = !!target || sinks.has(e.target)
    // A truncated trace dropped spans: an edge with an untraced end says
    // nothing either way.
    if (overlay.truncated && (!source || !targetSeen)) {
      return { ...e, className: undefined, animated: false }
    }
    let taken = !!source && targetSeen
    const branches = target?.branches ?? []
    if (taken && branches.length > 0 && (e.targetHandle === 'when_true' || e.targetHandle === 'when_false')) {
      taken = branches.includes(e.targetHandle)
    }
    return { ...e, className: taken ? 'pipeline-edge--taken' : 'pipeline-edge--idle', animated: taken }
  })
}

/** formatDuration renders microseconds as the panel does: µs, ms or s. */
export function formatDuration(us: number, locale: string): string {
  if (us < 1000) return us > 0 ? '< 1 ms' : '0 ms'
  if (us < 1_000_000) return `${new Intl.NumberFormat(locale).format(Math.round(us / 1000))} ms`
  return `${new Intl.NumberFormat(locale, { minimumFractionDigits: 2, maximumFractionDigits: 2 }).format(us / 1_000_000)} s`
}
