import type { InjectionKey, Ref } from 'vue'

/**
 * How a list's Stop question was asked (#1292). Asked with a key (X, a menu's Stop… chosen with a key, the row's Stop button
 * pressed with one) it takes the focus, on its Stop, and gives it back to the row as it goes. Asked with the pointer or a touch
 * it takes nothing: a press meant to open a row must not leave the next Enter stopping its session.
 */
let byKey = false
let watching = false

/** Starts noting whether the last input was a key or a pointer's press, ahead of whatever handles it. Once a page. */
export function watchLastInput(target: Pick<Window, 'addEventListener'> | undefined = typeof window === 'undefined' ? undefined : window) {
  if (watching || !target) return
  watching = true
  target.addEventListener('keydown', () => (byKey = true), true)
  target.addEventListener('pointerdown', () => (byKey = false), true)
}
export const lastInputWasKey = () => byKey

/** Whether the question a list shows took the focus: kept by the list, read by the row whose Cancel is pressed. */
const TOOK: InjectionKey<Ref<boolean>> = Symbol('stopTookFocus')

export function provideStopAsk(): Ref<boolean> {
  watchLastInput()
  const took = ref(false)
  provide(TOOK, took)
  return took
}
export function useStopAsk(): Ref<boolean> {
  return inject(TOOK, null) ?? ref(false)
}
