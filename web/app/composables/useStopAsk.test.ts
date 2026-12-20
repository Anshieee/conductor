import { describe, expect, it } from 'vitest'
import { createStopAsk, lastInputWasKey, watchLastInput } from './useStopAsk'

describe('how the Stop question was asked', () => {
  const heard = new Map<string, () => void>()
  let added = 0
  const target = { addEventListener: (type: string, f: unknown) => (added++, heard.set(type, f as () => void)) } as unknown as Window
  const press = (...types: string[]) => types.forEach((t) => heard.get(t)!())

  // Once, for every test here, each of which runs alone too.
  watchLastInput(target)

  it('follows the last input, a key or a pointer, listening once', () => {
    watchLastInput(target)
    expect(added).toBe(4)
    expect(lastInputWasKey()).toBe(false)
    press('keydown')
    expect(lastInputWasKey()).toBe(true)
    press('pointerdown')
    expect(lastInputWasKey()).toBe(false)
    // A key while the pointer is down: its up, and so its click, are still the pointer's.
    press('pointerdown', 'keydown', 'pointerup')
    expect(lastInputWasKey()).toBe(false)
    press('pointerdown', 'keydown', 'pointercancel')
    expect(lastInputWasKey()).toBe(false)
  })

  it('takes what the control said over the last input, once, and remembers taking the focus', () => {
    const ask = createStopAsk()
    press('keydown')
    ask.note(false)
    expect(ask.ask()).toBe(false)
    expect(ask.took()).toBe(false)
    expect(ask.ask()).toBe(true)
    press('pointerup')
    ask.note(true)
    expect(ask.ask()).toBe(true)
    expect(ask.ask()).toBe(false)
    ask.take(null)
    expect(ask.took()).toBe(true)
    // The phone's sheet: the focus shown on Stop, nothing taken.
    let focused = 0
    ask.show({ focus: () => focused++ } as unknown as HTMLElement)
    expect([focused, ask.took()]).toEqual([1, false])
  })
})
