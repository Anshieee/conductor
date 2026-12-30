import { readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'
import { parseAsk } from '../utils/cardTree'
import { answerWords } from '../utils/permissionInput'
import { MAX_ASKED, permissionAnswerValid, type CardHead, type PermissionAnswer, type TranscriptEntry } from '../utils/protocol'
import { asksQuestion, entryValid, permissionEnd } from '../utils/transcript'

// A question a chat's agent asks with its own question tool (issue 1355). The app's vitest mounts no component: the rules are the
// functions AgentQuestion.vue draws from, and its source is checked for the bindings; what a browser shows is
// chat-question.spec.ts's.

const src = readFileSync(new URL('./AgentQuestion.vue', import.meta.url), 'utf8')
/** A question's text as the session makes it, each leaf one plain piece. */
const asked = (...leaves: Array<[string, string]>): CardHead => ({ tree: leaves.map(([k, s]) => [k, ...(s ? [['plain', new TextEncoder().encode(s).length]] : [])]), text: leaves.map((l) => l[1]).join('\n'), hidden: false })
const ask = asked(['ask', 'Which colour?'], ['label', 'Red'], ['line', 'Warm'], ['label', 'Blue'])
const entry = (over: Partial<TranscriptEntry> = {}): TranscriptEntry => ({ seq: 1, mark: 1, rev: 0, at: '2026-12-28T00:00:00Z', kind: 'permission', turn: 1, state: 'open', ask, ...over })
const answer = (over: Partial<PermissionAnswer>) => permissionAnswerValid({ question: 'q1', call: 'c', sha256: '0'.repeat(64), choice: 'answer', ...over })

describe("the agent's question", () => {
  it('isDrawnFromItsTypedPart: an entry with a question is drawn as one; any other permission entry as the card it had', () => {
    expect(asksQuestion(entry())).toBe(true)
    expect(asksQuestion(entry({ ask: undefined }))).toBe(false)
    const view = readFileSync(new URL('./ChatView.vue', import.meta.url), 'utf8')
    expect(view.match(/<AgentQuestion v-else-if="asksQuestion\(it\.entry\)" :entry="it\.entry" :can-answer="canReply"[^>]*\/>\s*<PermissionQuestion v-else /g)).toHaveLength(2)
    // Never the call's raw input, its summary or its card.
    expect(src).not.toMatch(/entry\.(summary|head|tool|cardSha256)/)
  })

  it('takesAQuestionWithinItsBounds: its words, then 2 to 4 labels, each with a description or none; anything else refuses the entry', () => {
    expect(entryValid(entry())).toBe(true)
    const q = parseAsk(ask)!
    expect([q.words.text, ...q.choices.map((c) => [c.label.text, c.description?.text])]).toEqual(['Which colour?', ['Red', 'Warm'], ['Blue', undefined]])
    const w: [string, string] = ['ask', 'Which?']
    const l = (n: number) => Array.from({ length: n }, (_, i): [string, string] => ['label', `c${i}`])
    expect(parseAsk(asked(w, ...l(4)))?.choices).toHaveLength(4)
    const bad: unknown[] = [null, { ...ask, words: 'x' }, { ...ask, text: `${ask.text}x` }, asked(w, ...l(1)), asked(w, ...l(5)), asked(...l(3)), asked(['ask', ''], ...l(2)), asked(w, ['line', 'd'], ...l(2)), asked(w, ['label', 'a'], ['line', 'd'], ['line', 'd'], ['label', 'b']), asked(w, ['tool', 'x'], ...l(2)), asked(['ask', 'w'.repeat(MAX_ASKED)], ...l(2))]
    for (const a of bad) expect(entryValid(entry({ ask: a as CardHead })), JSON.stringify(a)?.slice(0, 80)).toBe(false)
    expect(entryValid(entry({ picked: 4 }))).toBe(true)
    expect(entryValid(entry({ picked: 5 }))).toBe(false)
  })

  it('drawsNoDenyWhereNoCallWaits: a question asked while the turn goes on takes an answer alone', () => {
    expect(src).toContain("const denies = computed(() => !!props.entry.choices?.includes('deny'))")
    expect(src).toContain('<form v-if="denies" class="flex items-center gap-2" @submit.prevent="deny">')
    expect(entryValid(entry({ choices: ['answer'], call: undefined }))).toBe(true)
    expect(permissionAnswerValid({ question: 'q1', call: '', sha256: '0'.repeat(64), choice: 'answer', pick: 1 })).toBe(true)
  })

  it("drawsTheSessionsText: every word of the question a leaf of a card's stretch, the page marking nothing itself", () => {
    expect(src).not.toMatch(/markHidden|MarkedText/)
    const stretch = src.slice(src.indexOf('<div v-if="asked" class="contents" data-card-text>'), src.indexOf('<template v-if="open">'))
    for (const leaf of ['asked.words', 'c.label', 'c.description']) expect(stretch).toContain(`:leaf="${leaf}"`)
    expect(stretch).not.toContain('{{')
    expect(src).toContain('<span class="contents" data-card-text><CardLeafView :leaf="picked" /></span>')
    // Above the field too, at most two lines of it.
    const view = readFileSync(new URL('./ChatView.vue', import.meta.url), 'utf8')
    expect(view).toContain(`:class="openAskWords && 'line-clamp-2'"`)
    expect(view).toContain('<span v-if="openAskWords" class="contents" data-card-text><CardLeafView :leaf="openAskWords" /></span>')
  })

  it('answersWithAPlaceOrWords: one of the two, with an answer alone, the words bounded in bytes', () => {
    expect(answer({ pick: 1 })).toBe(true)
    expect(answer({ pick: 4 })).toBe(true)
    expect(answer({ text: 'Green, please' })).toBe(true)
    for (const bad of [{}, { pick: 0 }, { pick: 5 }, { pick: 1.5 }, { pick: 1, text: 'Red' }, { text: ' ' }, { text: '\u65e5'.repeat(334) }, { pick: 1, message: 'no' }]) expect(answer(bad), JSON.stringify(bad)).toBe(false)
    // A pasted tab, which the server refuses in an answer, is sent as a space.
    expect(answerWords('\tGreen,\tplease\u007f\u0085')).toBe('Green, please')
    expect(src).toContain("void send({ choice: 'answer', text: text.value })")
    expect(answer({ choice: 'allow_once', pick: 1 })).toBe(false)
    expect(answer({ choice: 'deny', text: 'a' })).toBe(false)
    // One press answers with the choice's place; the page sends no question back.
    expect(src).toContain("@click=\"canAnswer && send({ choice: 'answer', pick: i + 1 })\"")
    expect(src).not.toMatch(/questions|allow_once/)
  })

  it('saysHowItEnded: what was picked and by whom, or that it was answered in words; a deny and a withdrawal as any request', () => {
    expect(permissionEnd(entry({ state: 'allowed', byName: 'Ada', picked: 2 }))).toBe('Picked by Ada:')
    expect(permissionEnd(entry({ state: 'allowed', picked: 2 }))).toBe('Picked:')
    // A typed answer: its words to its sender alone, from the tab that sent them.
    expect(permissionEnd(entry({ state: 'allowed', byName: 'Ada' }))).toBe('Answered by Ada in their own words.')
    expect(permissionEnd(entry({ state: 'allowed' }))).toBe("Answered in the person's own words.")
    expect(src).toContain('if (a.text) typed.remember(props.entry.question, a.text)')
    expect(src).toMatch(/<template v-else-if="own">[\s\S]*\{\{ own \}\}[\s\S]*\{\{ OWN_ANSWER_LINE \}\}/)
    expect(permissionEnd(entry({ state: 'denied', byName: 'Ada' }))).toBe('Denied by Ada.')
    expect(permissionEnd(entry({ state: 'withdrawn', why: 'The turn was stopped.' }))).toBe('The turn was stopped.')
  })

  it('noButtonsForALink: anyone but the operator sees the choices as text and who answers', () => {
    expect(src).toContain(":is=\"canAnswer ? 'button' : 'div'\"")
    expect(src).toMatch(/<template v-if="canAnswer">[\s\S]*data-permission-deny[\s\S]*<\/template>\s*<p v-else-if="!answersElsewhere"[^>]*>Only the person who runs this server can answer\.<\/p>/)
  })
})
