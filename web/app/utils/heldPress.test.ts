import { describe, expect, it } from 'vitest'
import { heldPress } from './heldPress'

const down = (code: string, repeat = false) => ({ type: 'keydown', code, repeat })
const up = (code: string) => ({ type: 'keyup', code, repeat: false })

describe('a press that moves the cursor (#1285)', () => {
  it('drops the repeats of its key until it is let go, and nothing after', () => {
    const h = heldPress()
    expect(h.drops(down('Enter'))).toBe(false)
    h.use()
    expect([1, 2, 3].map(() => h.drops(down('Enter', true)))).toEqual([true, true, true])
    expect(h.drops(up('Enter'))).toBe(false)
    expect(h.drops(down('Enter'))).toBe(false)
    expect(h.drops(down('Enter', true)), 'a later Enter held is typed').toBe(false)
  })

  it('drops no repeat of a key that moved nothing, nor another key pressed while the first is held', () => {
    const h = heldPress()
    h.drops(down('KeyA'))
    expect(h.drops(down('KeyA', true))).toBe(false)
    h.drops(down('Enter'))
    h.use()
    expect(h.drops(down('KeyB'))).toBe(false)
    expect(h.drops(down('KeyB', true))).toBe(false)
    // Shift let go beside it lets nothing of it through.
    h.drops(up('ShiftLeft'))
    expect(h.drops(down('Enter', true))).toBe(true)
  })

  it('made while a key used up is still held does not let that key go: by the pointer, after another key was tapped', () => {
    const h = heldPress()
    h.drops(down('Enter'))
    h.use()
    h.drops(down('ShiftLeft'))
    h.drops(up('ShiftLeft'))
    // The pointer's press of Shell: no key but Enter is down.
    h.use()
    expect(h.drops(down('Enter', true))).toBe(true)
    h.drops(up('Enter'))
    h.drops(down('Enter'))
    expect(h.drops(down('Enter', true)), 'let go, it is typed again').toBe(false)
  })

  it('made by another key while one used up is still held drops the repeats of both, each until its own release', () => {
    const h = heldPress()
    h.drops(down('Enter'))
    h.use()
    h.drops(down('Backquote'))
    h.use()
    expect(h.drops(down('Enter', true))).toBe(true)
    expect(h.drops(down('Backquote', true))).toBe(true)
    h.drops(up('Backquote'))
    expect(h.drops(down('Enter', true))).toBe(true)
    h.drops(down('Backquote'))
    expect(h.drops(down('Backquote', true))).toBe(false)
    h.drops(up('Enter'))
    h.drops(down('Enter'))
    expect(h.drops(down('Enter', true))).toBe(false)
  })

  it('uses up every key down at the press, not the last pressed alone', () => {
    const h = heldPress()
    h.drops(down('KeyJ'))
    h.drops(down('ShiftLeft'))
    h.use()
    expect(h.drops(down('KeyJ', true))).toBe(true)
  })

  it('a key down from before another key was tapped is still down at the press', () => {
    const h = heldPress()
    h.drops(down('KeyJ'))
    h.drops(down('ShiftLeft'))
    h.drops(up('ShiftLeft'))
    h.use()
    expect(h.drops(down('KeyJ', true))).toBe(true)
  })

  it('of the pointer, with no key down, drops nothing', () => {
    const h = heldPress()
    h.drops(down('Enter'))
    h.drops(up('Enter'))
    h.use()
    expect(h.drops(down('Enter'))).toBe(false)
    expect(h.drops(down('Enter', true))).toBe(false)
  })

  it('takes a fresh press as the key let go, its keyup lost with the window', () => {
    const h = heldPress()
    h.drops(down('Enter'))
    h.use()
    expect(h.drops(down('Enter'))).toBe(false)
    expect(h.drops(down('Enter', true))).toBe(false)
  })

  it('a key with no code (an on-screen keyboard) is never dropped', () => {
    const h = heldPress()
    h.drops(down(''))
    h.use()
    expect(h.drops(down('', true))).toBe(false)
  })
})
