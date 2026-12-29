import { describe, expect, it } from 'vitest'
import type { RunInfo, SessionInfo } from '~/composables/useSessions'
import { heldRows, typed } from './heldRows'
import type { NeedsItem } from './needsYou'
import { blockRows, focusRows, DEFAULT_FOLDS, LIST_SECTIONS, sidebarModel, type RunBlock, type SessionRow, type SidebarModel } from './sidebar'

const session = (over: Partial<SessionInfo>): SessionInfo =>
  ({ id: 'id', name: 'name', kind: 'server', agentId: 'claude', command: [], cwd: '/w', status: 'running', cols: 80, rows: 24, viewers: 0, createdAt: '2026-10-01T09:00:00Z', ...over }) as SessionInfo
const working = (id: string, over: Partial<SessionInfo> = {}) => session({ id, attention: { state: 'working', since: '2026-10-01T09:01:00Z' }, ...over })
const asks = (id: string, over: Partial<SessionInfo> = {}) => session({ id, attention: { state: 'needs_input', since: '2026-10-01T09:09:00Z', message: 'Which?' }, ...over })
const crew = (member: string) => ({ crew: { runId: 'r1', crewId: 'c', member } })
const run = { id: 'r1', crewId: 'c', name: 'A run', startedAt: '2026-10-01T08:31:00Z', members: [], log: [], state: 'running' } as unknown as RunInfo
const model = (...list: SessionInfo[]) => sidebarModel(list, () => run)

/** The rows as they are drawn, by section: "working: a b". */
function drawn(m: SidebarModel | null): string[] {
  if (!m) return ['let go']
  const rows = (key: (typeof LIST_SECTIONS)[number]) => m[key].flatMap((it) => (it.kind === 'run' ? [`${it.runId}[${blockRows(it, key).members.map((x) => x.id).join(' ')}]`] : [it.id]))
  return LIST_SECTIONS.filter((key) => m[key].length).map((key) => `${key}: ${rows(key).join(' ')}`)
}

describe('heldRows', () => {
  it('lights a row that begins to ask where it stands, its question left out, the counts the new ones', () => {
    const was = model(working('a', { createdAt: '2026-10-01T09:03:00Z' }), working('b', { createdAt: '2026-10-01T09:02:00Z' }))
    const now = model(asks('a', { name: 'renamed' }), working('b'))
    const held = heldRows(was, now)!
    expect(drawn(held)).toEqual(['working: a b'])
    const a = held.working[0] as SessionRow
    expect([a.state, a.prompt?.message, a.session.name]).toEqual(['needs', undefined, 'renamed'])
    expect(held.counts).toEqual(now.counts)
    expect(drawn(now)).toEqual(['needs: a', 'working: b'])
    // The keys go through the rows as they are drawn.
    expect(focusRows(held, [], DEFAULT_FOLDS).map((r) => r.id)).toEqual(['s:a', 's:b'])
  })

  it('keeps the question a row asked already, drops it once answered, and only lights the row if it asks again', () => {
    const q = (m: SidebarModel | null) => (m!.needs[0] as SessionRow).prompt?.message
    const was = model(asks('a'), working('b'))
    // The same question with its choices read: a new id, no answer between.
    const read = heldRows(was, model(asks('a', { attention: { state: 'needs_input', id: 'q2', message: 'Which one?', options: [{ label: 'Yes', input: '1' }] } }), working('b')))!
    expect(q(read)).toBe('Which one?')
    const answered = heldRows(read, model(working('a'), working('b')))!
    expect([drawn(answered), q(answered)]).toEqual([['needs: a', 'working: b'], undefined])
    const again = heldRows(answered, model(asks('a'), working('b')))!
    expect([(again.needs[0] as SessionRow).state, q(again)]).toEqual(['needs', undefined])
    // Answered and asking again within one reading of the list: the answer's time says so.
    expect(q(heldRows(was, model(asks('a', { lastAnswer: { byName: 'Priya', at: '2026-10-01T09:10:00Z' } }), working('b'))))).toBeUndefined()
    // In a run's block as well.
    const crewed = heldRows(model(working('c', crew('c')), working('d', crew('d'))), model(asks('c', crew('c')), working('d', crew('d'))))!
    expect((crewed.working[0] as RunBlock).members.map((m) => [m.id, m.state, m.prompt])).toEqual([['c', 'needs', undefined], ['d', 'working', undefined]])
  })

  it("lets go when a held row is in a run's block now, or out of one", () => {
    const task = { kind: 'task', ref: 't1', run: 'r1', title: 'A task', since: '2026-10-01T09:05:00Z' } as unknown as NeedsItem
    const loose = sidebarModel([working('b')], () => undefined, [task])
    const inside = sidebarModel([working('b')], () => run, [task])
    expect([loose.needs[0]!.kind, inside.needs[0]!.kind]).toEqual(['item', 'run'])
    expect(heldRows(loose, inside)).toBeNull()
    expect(heldRows(inside, loose)).toBeNull()
  })

  it('lets go when nothing that was held is left', () => {
    expect(heldRows(model(working('a')), model(working('c')))).toBeNull()
    expect(heldRows(model(working('a')), model())).toBeNull()
  })

  it('leaves a new session out and drops a removed one at once', () => {
    expect(drawn(heldRows(model(working('a'), working('b')), model(working('b'), working('c'), asks('d'))))).toEqual(['working: b'])
  })

  it('keeps a run whole where it was, its members in their order, with those it showed', () => {
    const was = model(asks('a', crew('a')), working('b', crew('b')), working('c', crew('c')))
    expect(drawn(was)).toEqual(['needs: r1[a]'])
    // a is answered, b asks and a member comes: the row shown is still a's, the others behind the line, which says how they are.
    const held = heldRows(was, model(working('a', crew('a')), asks('b', crew('b')), working('c', crew('c')), working('d', crew('d'))))!
    expect(drawn(held)).toEqual(['needs: r1[a]'])
    expect(blockRows(held.needs[0] as RunBlock, 'needs').more).toEqual({ count: 2, words: 'and 2 more · 1 needs you · 1 working' })
    // The line pressed shows them all; a gone, none of its rows is left and the line stays.
    expect(blockRows(held.needs[0] as RunBlock, 'needs', true).members.map((m) => m.id)).toEqual(['a', 'b', 'c'])
    const gone = heldRows(was, model(working('b', crew('b')), working('c', crew('c'))))!
    expect(blockRows(gone.needs[0] as RunBlock, 'needs')).toEqual({ members: [], more: { count: 2, words: 'and 2 more · 2 working' } })
  })
})

describe('typed', () => {
  it('is any key but a bare modifier', () => {
    expect(['a', 'Enter', 'ArrowDown', 'Escape', 'F2'].map((key) => typed({ key }))).toEqual([true, true, true, true, true])
    expect(['Shift', 'Control', 'Alt', 'AltGraph', 'Meta', 'CapsLock'].map((key) => typed({ key }))).toEqual([false, false, false, false, false, false])
  })
})
