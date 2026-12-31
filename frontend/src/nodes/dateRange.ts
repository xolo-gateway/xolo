/** Mirrors Go model.DateRangeNodeData. */
export interface DateRangeData {
  timezone?: string
  ranges?: DateRange[]
}

export interface DateRange {
  start?: string
  end?: string
  yearly?: boolean
}

export type DateRangeProblem = 'empty' | 'unbounded' | 'invalid' | 'reversed' | 'yearlyBounds' | 'yearlyLength' | 'timezone'

/**
 * dateRangeProblem tells what the engine would refuse, null when the node can
 * run. It follows model.DateRangeNodeData.Check, and checks the time zone too.
 */
export function dateRangeProblem({ ranges, timezone }: DateRangeData): DateRangeProblem | null {
  if (!Array.isArray(ranges) || ranges.length === 0) return 'empty'
  for (const range of ranges) {
    // An imported graph may hold anything, a null period included.
    const { start, end, yearly }: DateRange = range ?? {}
    if (!start && !end) return 'unbounded'
    if ((start && !isDate(start)) || (end && !isDate(end))) return 'invalid'
    if (!start || !end) {
      if (yearly) return 'yearlyBounds'
      continue
    }
    // Written alike, dates sort as text.
    if (end < start) return 'reversed'
    if (yearly && end >= `${String(Number(start.slice(0, 4)) + 1).padStart(4, '0')}${start.slice(4)}`) return 'yearlyLength'
  }
  if (timezone) {
    try {
      new Intl.DateTimeFormat('en', { timeZone: timezone })
    } catch {
      return 'timezone'
    }
  }
  return null
}

function isDate(day: string): boolean {
  if (!/^\d{4}-\d{2}-\d{2}$/.test(day)) return false
  const time = Date.parse(`${day}T00:00:00Z`)
  return !Number.isNaN(time) && new Date(time).toISOString().startsWith(day)
}

/** rangesSummary writes the first period in a few characters, and counts the others. */
export function rangesSummary(ranges: DateRange[] | undefined, locale: string): string {
  const set = (Array.isArray(ranges) ? ranges : []).filter(r => r?.start || r?.end)
  if (set.length === 0) return ''
  const { start, end, yearly } = set[0]
  const show = (day: string | undefined) => {
    if (!day) return '…'
    if (!isDate(day)) return day
    const parts: Intl.DateTimeFormatOptions = { day: '2-digit', month: '2-digit', timeZone: 'UTC' }
    if (!yearly) parts.year = 'numeric'
    return new Date(`${day}T00:00:00Z`).toLocaleDateString(locale, parts)
  }
  const first = start && start === end ? show(start) : `${show(start)} → ${show(end)}`
  return `${first}${yearly ? ' ↻' : ''}${set.length > 1 ? ` +${set.length - 1}` : ''}`
}
