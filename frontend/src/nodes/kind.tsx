import type { PipelineNodeType } from '../types'
import { t } from '../i18n'

/**
 * The editor names a node's kind in three places — the palette, the card on the
 * canvas and the inspector — and the mockup shows the same glyph and the same
 * uppercase label in all three. Defining them once is what keeps those three
 * views from drifting apart.
 */

/** Uppercase kind label of the mockup ("GENERATOR", "PLUGIN"…). */
export const KIND_LABEL: Record<PipelineNodeType, string> = {
  generator: t('kind.generator'),
  sink: t('kind.sink'),
  model: t('kind.model'),
  model_ref: t('kind.model_ref'),
  model_fallback: t('kind.model_fallback'),
  compare: t('kind.compare'),
  select: t('kind.select'),
  math: t('kind.math'),
  sample: t('kind.sample'),
  context: t('kind.context'),
  date_range: t('kind.date_range'),
  trace: t('kind.trace'),
  block: t('kind.block'),
  note: t('kind.note'),
  value: t('kind.value'),
  plugin: t('kind.plugin'),
}

/** One-line description under a built-in kind in the palette. */
export const KIND_DESCRIPTION: Record<PipelineNodeType, string> = {
  generator: t('kind.description.generator'),
  sink: t('kind.description.sink'),
  model: t('kind.description.model'),
  model_ref: t('kind.description.model_ref'),
  model_fallback: t('kind.description.model_fallback'),
  compare: t('kind.description.compare'),
  select: t('kind.description.select'),
  math: t('kind.description.math'),
  sample: t('kind.description.sample'),
  context: t('kind.description.context'),
  date_range: t('kind.description.date_range'),
  trace: t('kind.description.trace'),
  block: t('kind.description.block'),
  note: t('kind.description.note'),
  value: t('kind.description.value'),
  plugin: t('kind.description.plugin'),
}

/**
 * Kind glyphs, as inline SVG rather than emoji: emoji render in the system font
 * at a size and weight nothing else in the design system uses, and they carry
 * their own colour, so they cannot follow the node's tint.
 */
export function NodeKindIcon({ kind }: { kind: PipelineNodeType }) {
  const common = {
    width: 12,
    height: 12,
    viewBox: '0 0 24 24',
    fill: 'none',
    stroke: 'currentColor',
    strokeWidth: 2,
    strokeLinecap: 'round' as const,
    strokeLinejoin: 'round' as const,
  }

  switch (kind) {
    case 'generator':
      return (
        <svg {...common} aria-hidden="true">
          <rect x="2" y="4" width="20" height="16" rx="2" />
          <path d="M2 10h20" />
        </svg>
      )
    case 'sink':
      return (
        <svg {...common} aria-hidden="true">
          <path d="M12 2 2 7l10 5 10-5-10-5Z" />
          <path d="m2 17 10 5 10-5M2 12l10 5 10-5" />
        </svg>
      )
    case 'model':
      return (
        <svg {...common} aria-hidden="true">
          <path d="M12 5a3 3 0 1 0-5.997.125A4 4 0 0 0 5 13a4 4 0 0 0 .8 6.4A3 3 0 0 0 12 19Z" />
          <path d="M12 5a3 3 0 1 1 5.997.125A4 4 0 0 1 19 13a4 4 0 0 1-.8 6.4A3 3 0 0 1 12 19Z" />
        </svg>
      )
    case 'model_ref':
      return (
        <svg {...common} aria-hidden="true">
          <path d="M12 5a3 3 0 1 0-5.997.125A4 4 0 0 0 5 13a4 4 0 0 0 .8 6.4A3 3 0 0 0 12 19Z" />
          <path d="M12 5a3 3 0 1 1 5.997.125A4 4 0 0 1 19 13a4 4 0 0 1-.8 6.4A3 3 0 0 1 12 19Z" />
          <path d="M15 12h7M19 9l3 3-3 3" />
        </svg>
      )
    case 'model_fallback':
      return (
        <svg {...common} aria-hidden="true">
          <path d="M4 6h8M4 12h8M4 18h8" />
          <path d="M16 6l4 6-4 6" />
        </svg>
      )
    case 'compare':
      return (
        <svg {...common} aria-hidden="true">
          <path d="M5 8h14M5 16h14" />
          <path d="M9 4l-4 4 4 4M15 12l4 4-4 4" />
        </svg>
      )
    case 'select':
      return (
        <svg {...common} aria-hidden="true">
          <path d="M4 12h6M10 12l6-6h4M10 12l6 6h4" />
        </svg>
      )
    case 'math':
      return (
        <svg {...common} aria-hidden="true">
          <path d="M5 7h6M8 4v6M13 7h6M5 17h6M13 15l6 4M19 15l-6 4" />
        </svg>
      )
    case 'sample':
      return (
        <svg {...common} aria-hidden="true">
          <circle cx="12" cy="12" r="9" />
          <path d="M12 3v9l6 6" />
        </svg>
      )
    case 'context':
      return (
        <svg {...common} aria-hidden="true">
          <circle cx="12" cy="8" r="4" />
          <path d="M4 21a8 8 0 0 1 16 0" />
        </svg>
      )
    case 'date_range':
      return (
        <svg {...common} aria-hidden="true">
          <rect x="3" y="5" width="18" height="16" rx="2" />
          <path d="M3 10h18M8 3v4M16 3v4M8 15h8" />
        </svg>
      )
    case 'trace':
      return (
        <svg {...common} aria-hidden="true">
          <path d="M3 12h4l3-8 4 16 3-8h4" />
        </svg>
      )
    case 'block':
      return (
        <svg {...common} aria-hidden="true">
          <path d="M20 13c0 5-3.5 7.5-7.66 8.95a1 1 0 0 1-.67-.01C7.5 20.5 4 18 4 13V6a1 1 0 0 1 1-1c2 0 4.5-1.2 6.24-2.72a1.17 1.17 0 0 1 1.52 0C14.51 3.81 17 5 19 5a1 1 0 0 1 1 1Z" />
          <path d="m9 9 6 6M15 9l-6 6" />
        </svg>
      )
    case 'note':
      return (
        <svg {...common} aria-hidden="true">
          <path d="M5 3h10l4 4v14H5Z" />
          <path d="M15 3v4h4M8 12h8M8 16h5" />
        </svg>
      )
    case 'value':
      return (
        <svg {...common} aria-hidden="true">
          <circle cx="12" cy="12" r="3" />
          <path d="M12 2v3M12 19v3M2 12h3M19 12h3" />
        </svg>
      )
    case 'plugin':
      return (
        <svg {...common} aria-hidden="true">
          <path d="M12 22v-5M9 8V2M15 8V2M18 8v5a4 4 0 0 1-4 4h-4a4 4 0 0 1-4-4V8Z" />
        </svg>
      )
  }
}
