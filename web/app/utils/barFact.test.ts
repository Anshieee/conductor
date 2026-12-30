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

  it('shows on its button that a press is being tried, its words the same', () => {
    const f = barFact({ lost: AT, trying: true })!
    expect(f.button).toBe('Trying…')
    expect(factSentence(f)).toBe(factSentence(barFact({ lost: AT })!))
  })
})
