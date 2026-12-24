import type { MiddlewareScope, PipelineModelOption } from './types'

/**
 * targetNames gives the names, in the organization, of the models a middleware
 * applies to, null for all of them. The settings designate models by their
 * kind and ID.
 */
export function targetNames(scope: MiddlewareScope, options: PipelineModelOption[]): Set<string> | null {
  if (scope.appliesToAll) return null
  const kind = { model: 'llm', virtual: 'virtual', personal: undefined }
  return new Set(
    options
      .filter(o => (scope.targets ?? []).some(target => target.id === o.id && target.kind === kind[o.kind]))
      .map(o => o.proxyName)
  )
}
