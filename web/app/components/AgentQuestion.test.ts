import { readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'
import { MAX_PERMISSION_TEXT, permissionAnswerValid, type PermissionAnswer, type TranscriptEntry } from '../utils/protocol'
import { asksQuestion, entryValid, permissionEnd } from '../utils/transcript'

// A question a chat's agent asks with its own question tool (issue 1355). The app's vitest mounts no component: the rules are the
// functions AgentQuestion.vue draws from, and its source is checked for the bindings; what a browser shows is
// chat-question.spec.ts's.

const src = readFileSync(new URL('./AgentQuestion.vue', import.meta.url), 'utf8')
const ask = { words: 'Which colour?', choices: [{ label: 'Red', description: 'Warm' }, { label: 'Blue' }] }
const entry = (over: Partial<TranscriptEntry> = {}): TranscriptEntry => ({ seq: 1, mark: 1, rev: 0, at: '2026-12-28T00:00:00Z', kind: 'permission', turn: 1, state: 'open', ask, ...over })
const answer = (over: Partial<PermissionAnswer>) => permissionAnswerValid({ question: 'q1', call: 'c', sha256: '0'.repeat(64), choice: 'answer', ...over })

describe("the agent's question", () => {
  it('isDrawnFromItsTypedPart: an entry with a question is drawn as one; any other permission entry as the card it had', () => {
    expect(asksQuestion(entry())).toBe(true)
    expect(asksQuestion(entry({ ask: undefined }))).toBe(false)
    const view = readFileSync(new URL('./ChatView.vue', import.meta.url), 'utf8')
    expect(view.match(/<AgentQuestion v-else-if="asksQuestion\(it\.entry\)" :entry="it\.entry" :can-answer="canAnswer"[^>]*\/>\s*<PermissionQuestion v-else /g)).toHaveLength(2)
    // Never the call's raw input, its summary or its card.
    expect(src).not.toMatch(/entry\.(summary|head|tool|cardSha256)/)
  })

  it('takesAQuestionWithinItsBounds: 2 to 4 labelled choices, at most 5 KiB; anything else refuses the entry', () => {
    expect(entryValid(entry())).toBe(true)
    expect(entryValid(entry({ answer: 'x'.repeat(MAX_PERMISSION_TEXT) }))).toBe(true)
    expect(entryValid(entry({ answer: 'x'.repeat(MAX_PERMISSION_TEXT + 1) }))).toBe(false)
    const with_ = (a: unknown) => entryValid(entry({ ask: a as TranscriptEntry['ask'] }))
    expect(with_(null)).toBe(false)
    expect(with_({ ...ask, words: '' })).toBe(false)
    expect(with_({ ...ask, words: 'w'.repeat(5 * 1024) })).toBe(false)
    expect(with_({ ...ask, choices: [{ label: 'Red' }] })).toBe(false)
    expect(with_({ ...ask, choices: Array.from({ length: 5 }, (_, i) => ({ label: `c${i}` })) })).toBe(false)
    expect(with_({ ...ask, choices: [{ label: 'Red' }, { label: 7 }] })).toBe(false)
  })

  it('answersWithAPlaceOrWords: one of the two, with an answer alone, the words bounded in bytes', () => {
    expect(answer({ pick: 1 })).toBe(true)
    expect(answer({ pick: 4 })).toBe(true)
    expect(answer({ text: 'Green, please' })).toBe(true)
    for (const bad of [{}, { pick: 0 }, { pick: 5 }, { pick: 1.5 }, { pick: 1, text: 'Red' }, { text: ' ' }, { text: '\u65e5'.repeat(334) }, { pick: 1, message: 'no' }]) expect(answer(bad), JSON.stringify(bad)).toBe(false)
    expect(answer({ choice: 'allow_once', pick: 1 })).toBe(false)
    expect(answer({ choice: 'deny', text: 'a' })).toBe(false)
    // One press answers with the choice's place; the page sends no question back.
    expect(src).toContain("@click=\"canAnswer && send({ choice: 'answer', pick: i + 1 })\"")
    expect(src).not.toMatch(/questions|allow_once/)
  })

  it('saysHowItEnded: what was picked or said and by whom; a deny and a withdrawal as any request', () => {
    expect(permissionEnd(entry({ state: 'allowed', byName: 'Ada', answer: 'Blue' }))).toBe('Picked by Ada: Blue')
    expect(permissionEnd(entry({ state: 'allowed', answer: 'Blue' }))).toBe('Picked: Blue')
    expect(permissionEnd(entry({ state: 'allowed', byName: 'Ada', answer: 'Green, please' }))).toBe('Answered by Ada: Green, please')
    expect(permissionEnd(entry({ state: 'denied', byName: 'Ada' }))).toBe('Denied by Ada.')
    expect(permissionEnd(entry({ state: 'withdrawn', why: 'The turn was stopped.' }))).toBe('The turn was stopped.')
  })

  it('noButtonsForALink: anyone but the operator sees the choices as text and who answers', () => {
    expect(src).toContain(":is=\"canAnswer ? 'button' : 'div'\"")
    expect(src).toMatch(/<template v-if="canAnswer">[\s\S]*data-permission-deny[\s\S]*<\/template>\s*<p v-else-if="!answersElsewhere"[^>]*>Only the person who runs this server can answer\.<\/p>/)
  })
})
