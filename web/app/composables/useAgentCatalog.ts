import type { AgentInfo } from '~/composables/useSessions'
import { opensChatOf } from '~/utils/terminalClipboard'

/** The read on its way, shared: one for the app however many views ask at once. */
let reading: Promise<void> | null = null

/**
 * The catalog's agents for the views of terminals that read none of their own (the Yard's focused terminal and tiles, the Roundhouse),
 * so that they know which agents open in Chat (TerminalView's `fresh`). Read once for the app, by the first view that asks, never per
 * tile, and never ahead of a terminal: null until it is read, while the views keep a pointer's moves back as though every agent could
 * open in Chat. A read that fails leaves it null, and the next view that asks reads it again.
 */
export function useAgentCatalog() {
  const agents = useState<AgentInfo[] | null>('agentCatalog', () => null)
  const api = useSessions()
  const admin = useWorkbenchToken()
  if (import.meta.client && agents.value === null && !reading && admin.hasToken.value) {
    reading = api
      .catalog()
      .then(
        (a) => {
          agents.value = a
        },
        () => undefined,
      )
      .finally(() => {
        reading = null
      })
  }
  /** The catalog's word on whether agentId opens in Chat: undefined until it is read, or for an agent it does not list. */
  const opensChat = (agentId: string): boolean | undefined => opensChatOf(agents.value, agentId)
  return { agents, opensChat }
}
