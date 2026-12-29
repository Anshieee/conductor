import { describe, expect, it } from 'vitest'
import type { ChatMessage } from './protocol'
import { IDS_KEPT, UNREAD_KEY, countUnread, forgetUnread, openUnread, readUnread, rowUnread, seeUnread, unreadCount, writeUnread, type UnreadState } from './chatUnread'
import type { KeyValueStore } from './sidebar'

function memory(initial: Record<string, string> = {}): KeyValueStore & { data: Map<string, string> } {
  const data = new Map(Object.entries(initial))
  return { data, getItem: (k) => data.get(k) ?? null, setItem: (k, v) => void data.set(k, v), removeItem: (k) => void data.delete(k) }
}
const msg = (id: string, at: string, by = 'p1', kind: ChatMessage['kind'] = 'message', name = 'Priya'): ChatMessage => ({ t: 'chat', id, at, scope: 'session', kind, by: { id: by, name, role: 'view' }, text: 'hi' })

describe('countUnread', () => {
  const key = 'session:s1'
  it('counts a message from someone else once, never a system line, never this browser\'s own', () => {
    let s: UnreadState = {}
    s = countUnread(s, key, msg('a', '2026-10-06T08:32:00Z'), ['me'])
    expect(unreadCount(s, key)).toBe(1)
    const again = countUnread(s, key, msg('a', '2026-10-06T08:32:00Z'), ['me'])
    expect(again).toBe(s)
    expect(countUnread(s, key, msg('b', '2026-10-06T08:33:00Z', 'p1', 'system'), ['me'])).toBe(s)
    s = countUnread(s, key, msg('c', '2026-10-06T08:33:00Z', 'me'), ['me'])
    expect(unreadCount(s, key)).toBe(1)
    s = countUnread(s, key, msg('d', '2026-10-06T08:34:00Z', 'p1', 'sent_to_agent'), ['me'])
    expect(unreadCount(s, key)).toBe(2)
    expect(unreadCount(s, 'session:other')).toBe(0)
  })

  it('counts nothing older than the last opening, and nothing while the thread is open, which moves the opening along', () => {
    let s = openUnread({}, key, '2026-10-06T09:00:00Z')
    expect(unreadCount(s, key)).toBe(0)
    s = countUnread(s, key, msg('old', '2026-10-06T08:59:00Z'), [])
    expect(unreadCount(s, key)).toBe(0)
    s = countUnread(s, key, msg('new', '2026-10-06T09:01:00Z'), [])
    expect(unreadCount(s, key)).toBe(1)
    s = openUnread(s, key, '2026-10-06T09:02:00Z')
    expect(unreadCount(s, key)).toBe(0)
    s = countUnread(s, key, msg('seen', '2026-10-06T09:03:00Z'), [], true)
    expect(unreadCount(s, key)).toBe(0)
    expect(s[key]!.openedAt).toBe('2026-10-06T09:03:00Z')
    // The same message, once the thread closed: seen, not counted.
    s = countUnread(s, key, msg('seen', '2026-10-06T09:03:00Z'), [])
    expect(unreadCount(s, key)).toBe(0)
    // The ids kept are bounded.
    for (let i = 0; i < IDS_KEPT + 10; i++) s = countUnread(s, key, msg(`m${i}`, '2026-10-06T09:10:00Z'), [])
    expect(s[key]!.ids).toHaveLength(IDS_KEPT)
    expect(unreadCount(s, key)).toBe(IDS_KEPT + 10)
  })

  it('forgets a thread, and reads and writes the store, dropping what it cannot use', () => {
    let s = countUnread({}, key, msg('a', '2026-10-06T08:32:00Z'), [])
    s = countUnread(s, 'run:r1', msg('b', '2026-10-06T08:32:00Z'), [])
    expect(Object.keys(forgetUnread(s, key))).toEqual(['run:r1'])
    expect(forgetUnread(s, 'nope')).toBe(s)
    const store = memory()
    writeUnread(store, s)
    expect(readUnread(store)).toEqual(s)
    expect(readUnread(memory({ [UNREAD_KEY]: 'nonsense' }))).toEqual({})
    expect(readUnread(memory({ [UNREAD_KEY]: '[1,2]' }))).toEqual({})
    expect(readUnread(memory({ [UNREAD_KEY]: JSON.stringify({ 'session:x': { count: -2, openedAt: 5, ids: ['a', 3] }, bad: null }) }))).toEqual({ 'session:x': { count: 0, openedAt: '', ids: ['a'] } })
  })
})

// The session's row in the list (#1400): who wrote last with the thread's one count, gone once the session is opened.
describe('rowUnread and seeUnread', () => {
  const key = 'session:s1'
  it('shows who wrote last and the count until the session is opened; the next message shows the count of the thread again', () => {
    let s = countUnread({}, key, msg('a', '2026-10-06T08:32:00Z'), [])
    expect(rowUnread(s, key)).toEqual({ count: 1, by: 'Priya' })
    s = countUnread(s, key, msg('b', '2026-10-06T08:33:00Z', 'p2', 'message', 'Tom'), [])
    expect(rowUnread(s, key)).toEqual({ count: 2, by: 'Tom' })
    // Opened: the row is clear, the thread's count stands, and both outlast a reload.
    s = seeUnread(s, key)
    expect([rowUnread(s, key), unreadCount(s, key)]).toEqual([null, 2])
    const store = memory()
    writeUnread(store, s)
    expect(readUnread(store)).toEqual(s)
    expect(seeUnread(s, key)).toBe(s)
    // The same message again lights nothing; the next one says the thread's number.
    expect(rowUnread(countUnread(s, key, msg('b', '2026-10-06T08:33:00Z', 'p2'), []), key)).toBeNull()
    s = countUnread(s, key, msg('c', '2026-10-06T08:34:00Z'), [])
    expect([rowUnread(s, key), unreadCount(s, key)]).toEqual([{ count: 3, by: 'Priya' }, 3])
    // The thread shown: nothing waits, and nothing of who wrote is kept.
    s = openUnread(s, key, '2026-10-06T08:35:00Z')
    expect(rowUnread(s, key)).toBeNull()
    expect(s[key]).not.toHaveProperty('by')
    expect(seeUnread(s, key)).toBe(s)
    expect(seeUnread(s, 'session:none')).toBe(s)
  })

  it("counts the agent's own question, and never takes it for the person who wrote last", () => {
    const agent = (id: string, at: string): ChatMessage => ({ ...msg(id, at, 'agent', 'message', 'Claude Code'), by: { id: 'agent', name: 'Claude Code', role: 'agent' } })
    let s = countUnread({}, key, agent('q0', '2026-10-06T08:31:00Z'), [])
    expect(rowUnread(s, key)).toEqual({ count: 1 })
    s = countUnread(s, key, msg('a', '2026-10-06T08:32:00Z'), [])
    s = countUnread(s, key, agent('q1', '2026-10-06T08:33:00Z'), [])
    expect(rowUnread(s, key)).toEqual({ count: 3, by: 'Priya' })
    // The thread opened, the person's line is read: the agent's next question is a count alone.
    s = countUnread(openUnread(s, key, '2026-10-06T08:34:00Z'), key, agent('q2', '2026-10-06T08:35:00Z'), [])
    expect(rowUnread(s, key)).toEqual({ count: 1 })
  })

  it('shows a count kept before it kept who wrote, and drops a name or a mark it cannot use', () => {
    const kept = (t: object) => readUnread(memory({ [UNREAD_KEY]: JSON.stringify({ [key]: t }) }))
    const old = kept({ count: 2, openedAt: '', ids: ['a', 'b'] })
    expect(rowUnread(old, key)).toEqual({ count: 2, by: undefined })
    expect(rowUnread(seeUnread(old, key), key)).toBeNull()
    expect(rowUnread(kept({ count: 2, openedAt: '', ids: [], by: 5, seen: 'yes' }), key)).toEqual({ count: 2, by: undefined })
  })
})
