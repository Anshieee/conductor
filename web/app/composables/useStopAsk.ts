import type { InjectionKey } from 'vue'

/**
 * How a list's Stop question was asked (#1292). Asked with a key (X, a menu's Stop… chosen with a key, the row's Stop button
 * pressed with one) it takes the focus, on its Stop, and gives it back to the row as it goes. Asked with the pointer it takes
 * nothing: a press meant to open a row must not leave the next Enter stopping its session. The phone's sheet shows the focus on
 * Stop (`show`: that brings the question into view, and a screen reader follows it) without taking the keyboard: a tap on its
 * Cancel or Stop gives nothing back.
 *
 * X and the row's Stop button say which they were (`note`; a click counts a pointer's clicks in `detail`). A menu's Stop… cannot:
 * the menu makes the click itself, so it alone falls to the last input.
 */
let byKey = false
let watching = false

/**
 * Starts noting whether the last input was a key or a pointer, ahead of whatever handles it. Once a page. A pointer's up (or its
 * cancel) says pointer again, so that a key pressed while it is down (a modifier held) does not make its click a key's.
 */
export function watchLastInput(target: Pick<Window, 'addEventListener'> | undefined = typeof window === 'undefined' ? undefined : window) {
  if (watching || !target) return
  watching = true
  target.addEventListener('keydown', () => (byKey = true), true)
  for (const type of ['pointerdown', 'pointerup', 'pointercancel'] as const) target.addEventListener(type, () => (byKey = false), true)
}
export const lastInputWasKey = () => byKey

/** One list's question: how it is being asked, and whether it took the focus. */
export function createStopAsk() {
  let noted: boolean | undefined
  let took = false
  return {
    /** What the next ask was made with, where the control pressed knows. */
    note(key: boolean) {
      noted = key
    },
    /** An ask begins: whether it was made with a key, and so takes the focus. */
    ask(): boolean {
      took = noted ?? byKey
      noted = undefined
      return took
    },
    /** Puts the focus on the question's Stop for a key's ask: it has taken the keyboard, and gives it back as it goes. */
    take(stop: HTMLElement | null | undefined) {
      took = true
      stop?.focus()
    },
    /** Puts the focus on the question's Stop for a touch's ask, which takes nothing to give back. */
    show(stop: HTMLElement | null | undefined) {
      took = false
      stop?.focus()
    },
    took: () => took,
  }
}

/** Kept by the list, read by its rows. */
const STOP_ASK: InjectionKey<ReturnType<typeof createStopAsk>> = Symbol('stopAsk')

export function provideStopAsk() {
  watchLastInput()
  const ask = createStopAsk()
  provide(STOP_ASK, ask)
  return ask
}
export function useStopAsk() {
  return inject(STOP_ASK, null) ?? createStopAsk()
}
