import { clockTime } from '~/utils/crewWords'

/**
 * The one thing that is wrong with the app now, as the bar at the foot says it for as long as it lasts (docs/design/system.md, The bar
 * at the foot, its third spot; #1413). It is a fact, not a message of the line's store: nothing said after it takes its place.
 */
export interface BarFact {
  kind: 'lost'
  tone: 'warning'
  icon: string
  /**
   * Its words in pieces, the most needed first, each with what stands before it when it follows another: where there is no room a
   * whole piece goes, from the last.
   */
  words: string[]
  /** Its button, and what the button shows while its press is under way. */
  button: string
}

export interface AppState {
  /** The connection is lost, as of when (useAttention); null while it is not. */
  lost: number | null
  /** Try now was pressed and is being tried. */
  trying?: boolean
}

export function barFact(s: AppState): BarFact | null {
  if (s.lost !== null) {
    return {
      kind: 'lost',
      tone: 'warning',
      icon: 'i-lucide-unplug',
      words: ['No connection', `as of ${clockTime(s.lost)}`, 'it tries again by itself'],
      button: s.trying ? 'Trying…' : 'Try now',
    }
  }
  return null
}

/** A fact's words as one sentence, for its tooltip and a screen reader: "No connection, as of 09:38; it tries again by itself". */
export function factSentence(f: BarFact): string {
  const [what, when, then] = f.words
  return [what, when && `, ${when}`, then && `; ${then}`].filter((w) => w).join('')
}
