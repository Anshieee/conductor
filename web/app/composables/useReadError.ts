import { ref, type Ref } from 'vue'
import { serverSaid } from './useApi'

/**
 * The connection to the server, as its owner (useAttention) tells it to what reads beside it: whether it is away with something read
 * before, and who is told as it goes. The bar at the foot says a lost connection for the whole app (#1413).
 */
export const connection = { away: (): boolean => false, dropped: new Set<() => void>() }

/**
 * Why a page's own read failed, for a page that reads again by itself. Over what it already shows (`shown`), a read that does not reach
 * the server while the connection is away is not said here, nor is one that failed just before the drop was noticed: a page that said it
 * would move, for a drop of a second too. The server's own words are said, and stay until a read succeeds; so is any failure while
 * nothing is shown. What a write puts in `error` is left alone.
 */
export function useReadError(shown: () => boolean, error: Ref<string> = ref('')) {
  /** The words last put here that a drop takes back: '' when none, or when they are the server's own. */
  let own = ''
  function drop() {
    if (own && shown() && error.value === own) error.value = ''
    own = ''
  }
  connection.dropped.add(drop)
  onBeforeUnmount(() => connection.dropped.delete(drop))
  function failed(e: unknown, words = (e as Error).message) {
    const told = serverSaid(e)
    if (!told && shown() && connection.away()) return drop()
    own = told ? '' : words
    error.value = words
  }
  return { error, failed }
}
