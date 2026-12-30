import { clockTime } from '~/utils/crewWords'

/**
 * The one thing to say of the app itself now, the worst first (a lost connection, else an update that is ready, #1414), as the bar at the foot says it for as long as it lasts (docs/design/system.md, The bar
 * at the foot, its third spot; #1413). It is a fact, not a message of the line's store: nothing said after it takes its place.
 */
export interface BarFact {
  kind: 'lost' | 'update'
  /** Amber for what is wrong, calm for the rest. */
  tone: 'warning' | 'calm'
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
  /** The version of an update that can be installed from here; '' or none while there is none. */
  update?: string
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
  if (s.update) return { kind: 'update', tone: 'calm', icon: 'i-lucide-circle-arrow-up', words: [`Version ${s.update}`, 'is ready'], button: 'Update' }
  return null
}

/** A fact's words as one sentence, for its tooltip and a screen reader: "No connection, as of 09:38; it tries again by itself". */
export function factSentence(f: BarFact): string {
  if (f.kind === 'update') return f.words.join(' ')
  const [what, when, then] = f.words
  return [what, when && `, ${when}`, then && `; ${then}`].filter((w) => w).join('')
}
