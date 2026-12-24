/** A model the member may call, as GET /api/v1/models lists it. */
export interface CallableModel {
  /** The name a request calls it by. */
  id: string
  /** Its name in its organization, without the organization nor the team. */
  localName: string
  /** It can be given tools. */
  tools: boolean
}

interface ListedModel {
  id: string
  supported_parameters?: string[]
  xolo?: { kind?: string; source?: { org?: { slug?: string }; team?: { slug?: string } } }
}

/** localName strips what qualifies a listed name: "<org>/" or "<org>/<team>/". */
function localName({ id, xolo }: ListedModel): string {
  const { org, team } = xolo?.source ?? {}
  const prefix = [org?.slug, team?.slug].filter(Boolean).join('/') + '/'
  return prefix !== '/' && id.startsWith(prefix) ? id.slice(prefix.length) : id
}

/** fetchChatModels lists the models of the member that hold a conversation. */
export async function fetchChatModels(baseUrl: string): Promise<CallableModel[]> {
  const res = await fetch(`${baseUrl}/api/v1/models`)
  if (!res.ok) throw new Error(`HTTP ${res.status}`)
  const { data } = (await res.json()) as { data?: ListedModel[] }
  return (data ?? [])
    .filter(m => (m.xolo?.kind ?? 'completion') === 'completion')
    .map(m => ({ id: m.id, localName: localName(m), tools: m.supported_parameters?.includes('tools') ?? false }))
    .sort((a, b) => a.id.localeCompare(b.id))
}

/**
 * The model last chosen for a use of the panel, kept by the browser. Storage
 * can be refused (private browsing, policy): the choice is then not kept.
 */
export function rememberedModel(key: string): string {
  try {
    return localStorage.getItem(`xolo.chat.model.${key}`) ?? ''
  } catch {
    return ''
  }
}

export function rememberModel(key: string, id: string): void {
  try {
    localStorage.setItem(`xolo.chat.model.${key}`, id)
  } catch {
    // The choice lasts as long as the page.
  }
}
