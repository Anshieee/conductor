import { describe, expect, it } from 'vitest'
import { lastInputWasKey, watchLastInput } from './useStopAsk'

describe('how the Stop question was asked', () => {
  it('follows the last input, a key or a pointer, listening once', () => {
    const heard = new Map<string, () => void>()
    let added = 0
    const target = { addEventListener: (type: string, f: unknown) => (added++, heard.set(type, f as () => void)) } as unknown as Window
    watchLastInput(target)
    watchLastInput(target)
    expect(added).toBe(2)
    expect(lastInputWasKey()).toBe(false)
    heard.get('keydown')!()
    expect(lastInputWasKey()).toBe(true)
    heard.get('pointerdown')!()
    expect(lastInputWasKey()).toBe(false)
  })
})
