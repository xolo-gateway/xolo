import { StrictMode, type ReactNode } from 'react'
import { createRoot } from 'react-dom/client'
import { ReactFlowProvider } from '@xyflow/react'
import { ModelChat } from './ModelChat'
import { VirtualModelEditor } from './VirtualModelEditor'
import './style.css'

mount('pipeline-editor-root', () => (
  <ReactFlowProvider>
    <VirtualModelEditor />
  </ReactFlowProvider>
))
// xolo.js loads the bundle on the first click on a model to try, and leaves on
// the container the name of that model.
mount('model-chat-root', ({ dataset: { apiBaseUrl = '' }, triedModel }: ModelChatRoot) => (
  <ModelChat baseUrl={apiBaseUrl} initial={triedModel} />
))

interface ModelChatRoot extends HTMLElement {
  triedModel?: string
  mounted?: boolean
}

/** mount renders a screen of the bundle in the page that holds its container. */
function mount(id: string, screen: (container: HTMLElement) => ReactNode) {
  const container = document.getElementById(id) as ModelChatRoot | null
  if (!container || container.mounted) return
  container.mounted = true
  const root = createRoot(container)
  root.render(<StrictMode>{screen(container)}</StrictMode>)

  // L'écran vit dans #content, la seule région qu'échange hx-boost, et son
  // <script> est écrit là aussi. Quitter l'écran arrache donc le conteneur sans
  // que React ne l'apprenne : la racine reste montée, avec les écouteurs que
  // React Flow pose sur la fenêtre. Le bundle est un IIFE, réexécuté à chaque
  // insertion du <script> par l'échange, si bien que chaque retour sur l'écran
  // en empile une de plus. On démonte donc à la main, avant l'échange qui
  // détruit le conteneur.
  const dispose = () => {
    document.removeEventListener('htmx:beforeSwap', onBeforeSwap)
    document.removeEventListener('htmx:historyRestore', onHistoryRestore)
    root.unmount()
  }

  const onBeforeSwap = (event: Event) => {
    const target = (event as CustomEvent<{ target?: Node }>).detail?.target
    if (target && target.contains(container)) dispose()
  }

  // La restauration d'historique ne passe par aucun échange : HTMX réécrit le
  // `innerHTML` de <body>, le conteneur est déjà détaché quand l'événement part.
  const onHistoryRestore = () => {
    if (!container.isConnected) dispose()
  }

  document.addEventListener('htmx:beforeSwap', onBeforeSwap)
  document.addEventListener('htmx:historyRestore', onHistoryRestore)
}
