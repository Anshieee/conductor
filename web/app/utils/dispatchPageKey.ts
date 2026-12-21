import { shallowReactive } from 'vue'

// A project's page is made again for its key when the key comes to name another project (issue 1323): Nuxt makes a page again when its
// key changes, as it does for a navigation to another project (whose address is another key), so the project's page takes its key from
// here (definePageMeta's `key`). The key is the page's address, as Nuxt's own would be, with the number of times the page was made again
// for that project's key after it, when there was one. Kept for the app, so that the page made again finds its number; made at its
// first use, never as the module loads: the app's routes, which hold the key, load before the modules they import have all run.

/** By a project's key (upper case), how many times its page was made again. */
let made: Map<string, number> | undefined
const counts = (): Map<string, number> => (made ??= shallowReactive(new Map<string, number>()))

/** The page's key for a project's address: `/dispatch/CND`, then `/dispatch/CND#1` once it was made again for CND, and so on. */
export function projectPageKey(route: { params: Record<string, unknown> }): string {
  const key = String(route.params.project ?? '')
  const n = counts().get(key.toUpperCase()) ?? 0
  return n ? `/dispatch/${key}#${n}` : `/dispatch/${key}`
}

/** The page of the project's key made again: the page shown for that key is unmounted, and a new one mounted in its place. */
export function makeProjectPageAgain(key: string): void {
  const k = key.toUpperCase()
  counts().set(k, (counts().get(k) ?? 0) + 1)
}
