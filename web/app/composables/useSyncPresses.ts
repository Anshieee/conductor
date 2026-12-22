import { pressBegun, pressEnded } from '~/utils/tracker'

/**
 * The presses of Sync in flight (issue 1323), by the id of the project each was made for, kept for the app rather than in a project's
 * page: Nuxt makes the page again for each project it shows, the one left going with its state, and a press's answer can take minutes.
 * Each project's page reads its own project's alone (`has`), so a press of one project never spins, disables or holds back another's
 * Sync; the server syncs two projects at once. The set is replaced at each change (pressBegun, pressEnded), never changed in place.
 */
export function useSyncPresses() {
  const presses = useState<ReadonlySet<string>>('dispatchSyncPresses', () => new Set())
  return {
    /** Whether a press of the project, by its id, is in flight; false for none. */
    has: (projectId: string | undefined): boolean => !!projectId && presses.value.has(projectId),
    /** A press of the project begun. */
    begin: (projectId: string): void => void (presses.value = pressBegun(presses.value, projectId)),
    /** The project's press has its answer, or failed. */
    end: (projectId: string): void => void (presses.value = pressEnded(presses.value, projectId)),
  }
}
