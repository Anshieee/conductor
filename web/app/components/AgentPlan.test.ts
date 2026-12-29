import { describe, expect, it } from 'vitest'
import { reviseWords } from '../utils/permissionInput'
import { MAX_PERMISSION_REVISE, MAX_PLAN, permissionAnswerValid, type PermissionAnswer, type TranscriptEntry } from '../utils/protocol'
import { asksPlan, entryValid, permissionEnd } from '../utils/transcript'

// A plan a chat's agent asks approval for (issue 1371): the rules its card draws from. What a browser shows is chat-plan.spec.ts's.

const sha = 'a'.repeat(64)
const entry = (over: Partial<TranscriptEntry> = {}): TranscriptEntry => ({ seq: 1, mark: 1, rev: 0, at: '2026-12-29T00:00:00Z', kind: 'permission', turn: 1, state: 'open', plan: { bytes: 6, sha256: sha }, ...over })
const answer = (over: Partial<PermissionAnswer>) => permissionAnswerValid({ question: 'q1', call: 'c', sha256: sha, choice: 'deny', ...over })

describe("the agent's plan", () => {
  it('isMarkedByItsEntry: its size within the bound, its digest, and whether the agent then asks nobody', () => {
    expect(asksPlan(entry())).toBe(true)
    expect(asksPlan(entry({ plan: undefined }))).toBe(false)
    expect(entryValid(entry({ plan: { bytes: MAX_PLAN, sha256: sha, unasked: true } }))).toBe(true)
    for (const plan of [null, 'x', { bytes: 0, sha256: sha }, { bytes: MAX_PLAN + 1, sha256: sha }, { bytes: 1, sha256: 'A'.repeat(64) }, { bytes: 1 }, { bytes: 1, sha256: sha, unasked: 1 }]) expect(entryValid(entry({ plan: plan as never })), JSON.stringify(plan)).toBe(false)
  })

  it('saysHowItEnded: by whom, or why it went', () => {
    expect(permissionEnd(entry({ state: 'allowed', byName: 'Ada' }))).toBe('Plan approved by Ada.')
    expect(permissionEnd(entry({ state: 'denied', byName: 'Ada' }))).toBe('Sent back by Ada.')
    expect(permissionEnd(entry({ state: 'withdrawn', why: 'The turn was stopped.' }))).toContain('The turn was stopped.')
  })

  it('isSentBackInTheRoomOfAMessage: line breaks and all, with a deny alone and no message beside it', () => {
    expect(answer({ revise: 'Use tabs.\n\tNot spaces.' })).toBe(true)
    expect(answer({ revise: 'x'.repeat(MAX_PERMISSION_REVISE) })).toBe(true)
    for (const bad of [{ revise: 'x'.repeat(MAX_PERMISSION_REVISE + 1) }, { revise: ' \n' }, { revise: 'a', message: 'b' }, { revise: 'a', choice: 'allow_once' }] as Partial<PermissionAnswer>[]) expect(answer(bad)).toBe(false)
    expect(reviseWords(' a\r\nb\rc\td\u001b[2J\u0085 ')).toBe('a\nb\nc\td [2J')
  })
})
