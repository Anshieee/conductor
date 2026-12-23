import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import * as vue from 'vue'
import { useTicketDraft } from './useTicketDraft'

// The plan being drafted for a ticket (#1333, useTicketDraft): what a person changed in it stays with the ticket and the request it was
// made on. Its auto-imports (Vue's, useBrakeman) are stubbed; Brakeman answers at once, by the ticket asked about.

const brief = (ticket: string) => ({ brief: { items: [{ kind: 'draft_plan/1', ticket: `ticket:${ticket}`, acceptance: `- ${ticket} holds.` }] } })
let generation: vue.Ref<number>
let scope: vue.EffectScope
const settle = () => new Promise((resolve) => setTimeout(resolve, 0))

beforeEach(() => {
  generation = vue.ref(1)
  scope = vue.effectScope()
  for (const k of ['ref', 'shallowRef', 'computed', 'reactive', 'watch'] as const) vi.stubGlobal(k, vue[k])
  let about = ''
  vi.stubGlobal('useBrakeman', () => ({
    generation,
    events: vue.ref({ seq: 0, id: '', state: '' }),
    requests: vue.ref([]),
    // Each ticket's newest request is a br-1: another server's, or one read back after a restore, is named as this one's.
    list: (q: { about: string }) => {
      about = q.about
      return Promise.resolve({ filtered: true, requests: [{ id: 'br-1', kind: 'plan', state: 'briefed', subjects: [q.about] }] })
    },
    brief: () => Promise.resolve(brief(about.replace('ticket:', ''))),
  }))
})
afterEach(() => {
  scope.stop()
  vi.unstubAllGlobals()
})

describe("a draft's changes", () => {
  it('show on that draft alone: never on another ticket’s or another server’s, and again where they were made', async () => {
    const key = vue.ref('PL-1')
    const d = scope.run(() => useTicketDraft(() => key.value, () => ''))!
    await settle()
    d.draft.value!.edits.acceptance = '- Mine.'

    key.value = 'PL-2'
    await vue.nextTick()
    await settle()
    expect(d.draft.value!.edits.acceptance).toBe('- PL-2 holds.')

    key.value = 'PL-1'
    await vue.nextTick()
    await settle()
    expect(d.draft.value!.edits.acceptance).toBe('- Mine.')

    // Another token, so another server: its PL-1 and br-1 are not these.
    generation.value++
    await vue.nextTick()
    await settle()
    expect(d.draft.value!.edits.acceptance).toBe('- PL-1 holds.')
  })
})
