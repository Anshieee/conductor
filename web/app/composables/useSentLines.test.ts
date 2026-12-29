import { describe, expect, it } from 'vitest'
import { effectScope, nextTick, reactive, ref, shallowRef } from 'vue'
import { useSentLines } from './useSentLines'
import type { SessionConnection } from './useSessionConnection'
import type { TranscriptEntry, Welcome } from '~/utils/protocol'
import { MAX_SENT_LINES, PendingLines } from '~/utils/pendingLine'
import { OwnLines, RowDrafts } from '~/utils/rowDrafts'

// A held line at a move to the terminal (issue 1382): back into the box of the window that wrote it, known by the entry the owner
// named for its submit, never by its text.

function rig(lines = reactive(new PendingLines()) as PendingLines) {
  const entries = shallowRef<TranscriptEntry[]>([])
  const conn = {
    welcome: shallowRef<Welcome | undefined>({ t: 'welcome' } as Welcome),
    way: ref<'terminal' | 'protocol'>('protocol'),
    moving: ref(false),
    transcript: { list: () => entries.value },
    transcriptVersion: ref(0),
  }
  const drafts = reactive(new RowDrafts()) as RowDrafts
  const own = reactive(new OwnLines()) as OwnLines
  const scope = effectScope()
  scope.run(() => useSentLines(conn as unknown as SessionConnection, { lines, key: () => 's', drafts, own }))
  /** The owner sends the entry in the state. */
  async function state(seq: number, s: string, text = 'and the docs') {
    entries.value = [...entries.value.filter((e) => e.seq !== seq), { seq, mark: seq, rev: 1, at: '', kind: 'prompt', turn: 1, text, state: s }]
    conn.transcriptVersion.value++
    await nextTick()
  }
  return { conn, lines, drafts, own, scope, state, entries }
}

describe('useSentLines', () => {
  it('a held line comes back into the box of the window that wrote it as the chat moves to the terminal, whole and still its own', async () => {
    const r = rig()
    r.lines.sent('s', 4, 'and the docs, in full', true)
    await r.state(4, 'queued')
    await r.state(4, 'held')
    expect(r.drafts.text('s')).toBe('')
    // The move begins, and may still go no further: the line is held until the owner ends it.
    r.conn.moving.value = true
    await nextTick()
    expect(r.drafts.text('s')).toBe('')
    await r.state(4, 'withdrawn')
    expect(r.drafts.text('s')).toBe('and the docs, in full')
    expect(r.own.is('s', 'and the docs, in full')).toBe(true)
    // Once: the rest of the move brings it back no second time.
    r.conn.way.value = 'terminal'
    r.conn.moving.value = false
    await nextTick()
    expect(r.drafts.waiting('s')).toBe(0)
    expect(r.lines.sentOf('s')).toEqual([])
  })

  it('a window that did not write the line gets nothing, though it holds a line of the same text that was sent', async () => {
    const r = rig()
    r.lines.sent('s', 4, 'again', true)
    await r.state(4, 'accepted', 'again')
    await r.state(9, 'held', 'again')
    r.conn.moving.value = true
    await r.state(9, 'withdrawn', 'again')
    r.conn.way.value = 'terminal'
    await nextTick()
    expect(r.drafts.text('s')).toBe('')
  })

  it('a line taken back, or sent, comes back nowhere', async () => {
    const r = rig()
    r.lines.sent('s', 4, 'one', true)
    r.lines.sent('s', 5, 'two', true)
    await r.state(4, 'held')
    await r.state(5, 'held')
    await r.state(4, 'withdrawn')
    await r.state(5, 'queued')
    await r.state(5, 'written')
    r.conn.moving.value = true
    r.conn.way.value = 'terminal'
    await nextTick()
    expect(r.drafts.text('s')).toBe('')
  })

  it('several come back in the order they were written, never over what the box holds', async () => {
    const r = rig()
    r.drafts.edit('s', 'being typed', undefined)
    r.lines.sent('s', 4, 'one', true)
    r.lines.sent('s', 5, 'two', true)
    await r.state(4, 'held')
    await r.state(5, 'held')
    r.conn.moving.value = true
    await r.state(4, 'withdrawn')
    await r.state(5, 'withdrawn')
    expect(r.drafts.text('s')).toBe('being typed')
    expect(r.drafts.edit('s', '', undefined)?.text).toBe('one')
    expect(r.drafts.edit('s', '', undefined)?.text).toBe('two')
  })

  it('a move whose frames come before the held one still gives it back, and one missed while the page was away too', async () => {
    const r = rig()
    r.lines.sent('s', 4, 'one', true)
    await r.state(4, 'queued')
    r.conn.moving.value = true
    await nextTick()
    expect(r.drafts.text('s')).toBe('')
    await r.state(4, 'withdrawn')
    expect(r.drafts.text('s')).toBe('one')
    // The view left with the line held; it comes back to a session in its terminal, whose transcript is not sent.
    const a = rig()
    a.lines.sent('s', 4, 'two', true)
    await a.state(4, 'held')
    a.scope.stop()
    const b = rig(a.lines)
    b.conn.welcome.value = undefined
    b.conn.way.value = 'terminal'
    b.conn.welcome.value = { t: 'welcome' } as Welcome
    await nextTick()
    expect(b.drafts.text('s')).toBe('two')
  })

  it('what is kept is bounded, and goes with the session and with the window’s token', () => {
    const l = new PendingLines()
    for (let i = 1; i <= MAX_SENT_LINES + 3; i++) l.sent('s', i, `m${i}`, true)
    expect(l.sentOf('s')).toHaveLength(MAX_SENT_LINES)
    expect(l.sentOf('s')[0]!.seq).toBe(4)
    l.removed('s')
    expect(l.sentOf('s')).toEqual([])
    l.sent('s', 1, 'm', true)
    l.forget()
    expect(l.sentOf('s')).toEqual([])
  })
})
