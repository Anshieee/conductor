import { effectScope, shallowRef } from 'vue'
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

  it('holds the places while the pointer is over the column, and lets the rows move when it leaves', () => {
    h.on.pointermove(pointer())
    now.value = list(['a', 'working'], ['b', 'needs_input'], ['c', 'working'])
    expect([shown(), h.held.value]).toEqual(['|ab', true])
    now.value = list(['b', 'needs_input'], ['c', 'working'])
    expect(shown()).toBe('|b')
    h.on.pointerleave(pointer())
    expect([shown(), h.held.value]).toEqual(['b|c', false])
  })

  it('ends at a key typed elsewhere, not at a bare modifier nor at a key of the list, and comes back as the pointer moves', () => {
    h.on.pointermove(pointer())
    now.value = list(['a', 'needs_input'], ['b', 'working'])
    press('Shift')
    press('j', column)
    expect(shown()).toBe('|ab')
    press('x')
    expect(shown()).toBe('a|b')
    now.value = list(['a', 'needs_input'], ['b', 'needs_input'])
    expect(shown()).toBe('ab|')
    h.on.pointermove(pointer())
    now.value = list(['a', 'working'], ['b', 'needs_input'])
    expect(shown()).toBe('ab|')
  })

  it('lets in what a press in the column asked for, though the pointer moves on it, and holds again once it has left', () => {
    h.on.pointermove(pointer())
    h.free()
    h.on.pointermove(pointer())
    now.value = list(['a', 'needs_input'], ['b', 'working'])
    expect(shown()).toBe('a|b')
    h.on.pointerleave(pointer())
    h.on.pointermove(pointer())
    now.value = list(['a', 'working'], ['b', 'working'])
    expect(shown()).toBe('a|b')
  })

  it('holds while a finger is on it, though the browser takes the pointer to scroll, and though its row goes', () => {
    const row = new EventTarget()
    const touch = (type: string, touches: number) => Object.assign(new Event(type), { touches: { length: touches } }) as unknown as TouchEvent
    let start!: TouchEvent
    row.addEventListener('touchstart', (e) => (start = e as TouchEvent), { once: true })
    row.dispatchEvent(touch('touchstart', 1))
    h.on.touchstartPassive(Object.defineProperty(touch('touchstart', 1), 'target', { value: start.target }))
    h.on.pointerleave(pointer('touch'))
    now.value = list(['a', 'needs_input'], ['b', 'working'])
    expect(shown()).toBe('|ab')
    // One finger of two lifted: still held. The last one's end is heard on the row, wherever it is by then.
    row.dispatchEvent(touch('touchend', 1))
    expect(shown()).toBe('|ab')
    row.dispatchEvent(touch('touchend', 0))
    expect(shown()).toBe('a|b')
    // A touch's own pointer events hold nothing.
    h.on.pointermove(pointer('touch'))
    expect(h.held.value).toBe(false)
  })

  it('holds nothing while the list has no row, so that the first one shows', () => {
    now.value = list()
    h.on.pointermove(pointer())
    now.value = list(['a', 'working'])
    expect(shown()).toBe('|a')
  })
})
