import { computed, onScopeDispose, shallowRef, type Ref } from 'vue'
import { heldRows, typed } from '~/utils/heldRows'
import { LIST_SECTIONS, type SidebarModel } from '~/utils/sidebar'

/**
 * The list held still under a hand (#1400): from the moment the pointer moves over the column, or a finger is on it, the rows keep the
 * places they have (heldRows); they move when it leaves. A key typed elsewhere ends the hold too, until the pointer moves over the
 * column again: `own` says whether a key is the list's. A list with no row in it holds nothing. `on` goes on the column;
 * `free` is for a press in it that asks for rows (Read again): they come in under the hand, and the hold waits until it has left.
 */
export function useHeldRows(now: Readonly<Ref<SidebarModel>>, own: (target: EventTarget | null) => boolean) {
  const was = shallowRef<SidebarModel | null>(null)
  const model = computed(() => (was.value ? heldRows(was.value, now.value) : now.value))
  let freed = false
  const hold = () => {
    if (!freed && !was.value && LIST_SECTIONS.some((key) => now.value[key].length)) was.value = now.value
  }
  const release = () => {
    was.value = null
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
  function touchstart(e: TouchEvent) {
    freed = false
    hold()
    // The end is heard where the touch began: a row that leaves the list under the finger takes its events with it.
    const end = (up: TouchEvent) => {
      if (up.touches.length) return
      for (const type of ['touchend', 'touchcancel'] as const) e.target!.removeEventListener(type, end as EventListener)
      release()
    }
    for (const type of ['touchend', 'touchcancel'] as const) e.target!.addEventListener(type, end as EventListener)
  }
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
  return { model, held: computed(() => !!was.value), on, free }
}
