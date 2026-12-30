import { computed, onScopeDispose, shallowRef, watch, type Ref } from 'vue'
import { heldRows, typed } from '~/utils/heldRows'
import { LIST_SECTIONS, type SidebarModel } from '~/utils/sidebar'

/**
 * The list held still under a hand (#1400): from the moment the pointer moves over the column, or a finger is on it, the rows keep the
 * places they have (heldRows); they move when it leaves. A key typed elsewhere ends the hold too, until the pointer moves over the
 * column again: `own` says whether a key is the list's. A list with no row in it holds nothing, and one whose arrangement cannot be
 * kept is let go (heldRows). `on` goes on the column; `free` is for a press in it that asks for rows (Read again): they come in under the hand, and the hold waits until it has left.
 */
export function useHeldRows(now: Readonly<Ref<SidebarModel>>, own: (target: EventTarget | null) => boolean) {
  /** The list as it is drawn while held: each change goes over the one before (a question answered since stays away). */
  const drawn = shallowRef<SidebarModel | null>(null)
  const model = computed(() => drawn.value ?? now.value)
  watch(now, (next) => {
    if (drawn.value) drawn.value = heldRows(drawn.value, next)
  })
  let freed = false
  const hold = () => {
    if (!freed && !drawn.value && LIST_SECTIONS.some((key) => now.value[key].length)) drawn.value = now.value
  }
  const release = () => {
    drawn.value = null
  }
  const free = () => {
    freed = true
    release()
  }
  const leave = () => {
    freed = false
    release()
  }

  const mouse = (e: PointerEvent) => e.pointerType !== 'touch' && hold()
  /** The fingers on the list, by the touch's identifier: how each one's listeners go. Another finger on the screen is none of it. */
  const fingers = new Map<number, () => void>()
  function touchstart(e: TouchEvent) {
    freed = false
    hold()
    const target = e.target!
    for (const { identifier } of Array.from(e.changedTouches).filter((t) => t.target === target)) {
      // The end is heard where the touch began: a row that leaves the list under the finger takes its events with it.
      const end = (up: Event) => {
        if (!Array.from((up as TouchEvent).changedTouches).some((t) => t.identifier === identifier)) return
        fingers.get(identifier)?.()
        if (!fingers.size) release()
      }
      fingers.get(identifier)?.()
      for (const type of ['touchend', 'touchcancel']) target.addEventListener(type, end)
      fingers.set(identifier, () => {
        fingers.delete(identifier)
        for (const type of ['touchend', 'touchcancel']) target.removeEventListener(type, end)
      })
    }
  }
  onScopeDispose(() => fingers.forEach((off) => off()))
  // Never at pointerenter alone: after a tap the browser says the mouse entered a list drawn anew where the finger was, and no leave
  // follows, so a phone's list would stay held.
  const on = { pointermove: mouse, pointerleave: (e: PointerEvent) => e.pointerType !== 'touch' && leave(), touchstartPassive: touchstart }

  const key = (e: KeyboardEvent) => {
    if (typed(e) && !own(e.target)) release()
  }
  if (typeof window !== 'undefined') {
    window.addEventListener('keydown', key, true)
    onScopeDispose(() => window.removeEventListener('keydown', key, true))
  }
  return { model, held: computed(() => !!drawn.value), on, free }
}
