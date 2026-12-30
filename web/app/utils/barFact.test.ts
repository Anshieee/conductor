import { describe, expect, it } from 'vitest'
import { barFact, factSentence } from './barFact'

const AT = new Date(2026, 11, 29, 9, 38).getTime()

describe("the bar's one fact", () => {
  it('is none while nothing is wrong', () => {
    expect(barFact({ lost: null })).toBeNull()
  })

  it('says a lost connection in amber, as of when, that it tries again by itself, with Try now', () => {
    const f = barFact({ lost: AT })!
    expect(f).toMatchObject({ kind: 'lost', tone: 'warning', button: 'Try now' })
    expect(factSentence(f)).toBe('No connection, as of 09:38; it tries again by itself')
  })

  it('says a ready update, calm, with Update; a lost connection stands before it', () => {
    const f = barFact({ lost: null, update: '1.5' })!
    expect(f).toMatchObject({ kind: 'update', tone: 'calm', button: 'Update' })
    expect(factSentence(f)).toBe('Version 1.5 is ready')
    expect(f.words[0], 'what is kept where there is no room').toBe('Version 1.5')
    expect(barFact({ lost: AT, update: '1.5' })!.kind).toBe('lost')
    expect(barFact({ lost: null, update: '' })).toBeNull()
  })

  it('shows on its button that a press is being tried, its words the same', () => {
    const f = barFact({ lost: AT, trying: true })!
    expect(f.button).toBe('Trying…')
    expect(factSentence(f)).toBe(factSentence(barFact({ lost: AT })!))
  })
})
