import { effectScope, nextTick, shallowRef } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { SessionInfo } from './useSessions'
import { sidebarModel, type SidebarModel } from '~/utils/sidebar'
import { useHeldRows } from './useHeldRows'

const list = (...rows: Array<[id: string, state: 'working' | 'needs_input']>) =>
  sidebarModel(rows.map(([id, state], i) => ({ id, name: id, kind: 'server', agentId: 'claude', status: 'running', viewers: 0, createdAt: `2026-10-01T09:0${9 - i}:00Z`, attention: { state, since: `2026-10-01T09:0${9 - i}:00Z` } }) as unknown as SessionInfo))
const drawn = (m: SidebarModel) => `${m.needs.map((r) => r.id).join('')}|${m.working.map((r) => r.id).join('')}`
const pointer = (pointerType = 'mouse') => ({ pointerType }) as PointerEvent

describe('useHeldRows', () => {
  const column = new EventTarget()
  let scope: ReturnType<typeof effectScope>
  let now: ReturnType<typeof shallowRef<SidebarModel>>
  let h: ReturnType<typeof useHeldRows>
  const shown = () => drawn(h.model.value)
  /** The list read anew, and the hold's watch run. */
  const set = (m: SidebarModel) => ((now.value = m), nextTick())
  const press = (key: string, target: EventTarget = window) => {
    const e = Object.assign(new Event('keydown'), { key })
    Object.defineProperty(e, 'target', { value: target })
    window.dispatchEvent(e)
  }

  beforeEach(() => {
    vi.stubGlobal('window', new EventTarget())
    now = shallowRef(list(['a', 'working'], ['b', 'working']))
    scope = effectScope()
    h = scope.run(() => useHeldRows(now as Parameters<typeof useHeldRows>[0], (t) => t === column))!
  })
  afterEach(() => {
    scope.stop()
    vi.unstubAllGlobals()
  })

  it('holds the places while the pointer is over the column, and lets the rows move when it leaves', async () => {
    h.on.pointermove(pointer())
    await set(list(['a', 'working'], ['b', 'needs_input'], ['c', 'working']))
    expect([shown(), h.held.value]).toEqual(['|ab', true])
    await set(list(['b', 'needs_input'], ['c', 'working']))
    expect(shown()).toBe('|b')
    h.on.pointerleave(pointer())
    expect([shown(), h.held.value]).toEqual(['b|c', false])
  })

  it('ends at a key typed elsewhere, not at a bare modifier nor at a key of the list, and comes back as the pointer moves', async () => {
    h.on.pointermove(pointer())
    await set(list(['a', 'needs_input'], ['b', 'working']))
    press('Shift')
    press('j', column)
    expect(shown()).toBe('|ab')
    press('x')
    expect(shown()).toBe('a|b')
    await set(list(['a', 'needs_input'], ['b', 'needs_input']))
    expect(shown()).toBe('ab|')
    h.on.pointermove(pointer())
    await set(list(['a', 'working'], ['b', 'needs_input']))
    expect(shown()).toBe('ab|')
  })

  it('lets in what a press in the column asked for, though the pointer moves on it, and holds again once it has left', async () => {
    h.on.pointermove(pointer())
    h.free()
    h.on.pointermove(pointer())
    await set(list(['a', 'needs_input'], ['b', 'working']))
    expect(shown()).toBe('a|b')
    h.on.pointerleave(pointer())
    h.on.pointermove(pointer())
    await set(list(['a', 'working'], ['b', 'working']))
    expect(shown()).toBe('a|b')
  })

  /** A touch event as the browser sends it: to the element the touch began on, `changed` its touches, `all` the screen's. */
  const touch = (type: string, target: EventTarget, changed: number[], all: number[]) => {
    const of = (ids: number[]) => ids.map((identifier) => ({ identifier, target }))
    const e = Object.assign(new Event(type), { changedTouches: of(changed), touches: Object.assign(of(all), { length: all.length }) }) as unknown as TouchEvent
    if (type !== 'touchstart') target.dispatchEvent(e)
    else h.on.touchstartPassive(Object.defineProperty(e, 'target', { value: target }))
  }

  it('holds while a finger is on it, though the browser takes the pointer to scroll, and though its row goes', async () => {
    const row = new EventTarget()
    touch('touchstart', row, [1], [1])
    touch('touchstart', row, [2], [1, 2])
    h.on.pointerleave(pointer('touch'))
    await set(list(['a', 'needs_input'], ['b', 'working']))
    expect(shown()).toBe('|ab')
    // One finger of two lifted: still held. The last one's end is heard on the row, wherever it is by then.
    touch('touchend', row, [1], [2])
    expect(shown()).toBe('|ab')
    touch('touchend', row, [2], [])
    expect(shown()).toBe('a|b')
    // A touch's own pointer events hold nothing.
    h.on.pointermove(pointer('touch'))
    expect(h.held.value).toBe(false)
  })

  it('lets go as the finger on it lifts, another one still down elsewhere on the screen', async () => {
    const row = new EventTarget()
    touch('touchstart', row, [1], [1])
    await set(list(['a', 'needs_input'], ['b', 'working']))
    // The second finger's own events go to what it is on, never to the list.
    touch('touchend', row, [1], [2])
    expect([shown(), h.held.value]).toEqual(['a|b', false])
  })

  it('leaves no listener behind when the list goes under a finger', () => {
    const row = new EventTarget()
    const off = vi.spyOn(row, 'removeEventListener')
    const on = vi.spyOn(row, 'addEventListener')
    touch('touchstart', row, [1], [1])
    scope.stop()
    expect(on.mock.calls.length).toBeGreaterThan(0)
    expect(off.mock.calls).toEqual(on.mock.calls)
  })

  it('ends by itself when nothing that was held is left, and holds what is there at the next move', async () => {
    h.on.pointermove(pointer())
    await set(list(['c', 'working']))
    expect([shown(), h.held.value]).toEqual(['|c', false])
    h.on.pointermove(pointer())
    await set(list(['c', 'needs_input']))
    expect(shown()).toBe('|c')
  })

  it('holds nothing while the list has no row, so that the first one shows', async () => {
    await set(list())
    h.on.pointermove(pointer())
    await set(list(['a', 'working']))
    expect(shown()).toBe('|a')
  })
})
