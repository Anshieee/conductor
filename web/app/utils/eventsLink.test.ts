import { describe, expect, it } from 'vitest'
import { EventsLink, LOST_AFTER_MS, RETRY_FIRST_MS, TRY_SHOWN_MS, type EventsTry } from './eventsLink'

// The one connection to the server's events (#1413), on a clock and timers of the test's own: a short drop says nothing, a longer one
// is said once, a night's sleep starts its time over, and Try now leaves one stream open.

function rig() {
  let now = Date.parse('2026-12-29T09:38:00Z')
  let timers: Array<{ at: number; f: () => void }> = []
  const tries: Array<EventsTry & { end: (taken?: boolean) => void }> = []
  const said: Array<number | null> = []
  let downs = 0
  const link = new EventsLink({
    open: (t) => new Promise<boolean>((resolve) => tries.push({ ...t, end: (taken = true) => resolve(taken) })),
    down: async () => void downs++,
  })
  link.clock = () => now
  link.schedule = (f, ms) => {
    const t = { at: now + ms, f }
    timers.push(t)
    return () => (timers = timers.filter((x) => x !== t))
  }
  link.changed = () => {
    if (said.at(-1) !== link.lost) said.push(link.lost)
  }
  const flush = () => new Promise((r) => setTimeout(r, 0))
  /** Passes `ms`, each timer run at its own time. */
  async function pass(ms: number) {
    const to = now + ms
    for (;;) {
      await flush()
      const next = timers.filter((t) => t.at <= to).sort((a, b) => a.at - b.at)[0]
      if (!next) break
      timers = timers.filter((t) => t !== next)
      now = next.at
      next.f()
    }
    now = to
    await flush()
  }
  /** The machine sleeps `ms`: every timer runs only as it wakes. */
  async function sleep(ms: number) {
    now += ms
    const due = timers.filter((t) => t.at <= now)
    timers = timers.filter((t) => t.at > now)
    for (const t of due) t.f()
    await flush()
  }
  const last = () => tries.at(-1)!
  const open = () => tries.filter((t) => !t.signal.aborted).length
  return { link, tries, last, open, said, pass, sleep, flush, now: () => now, downs: () => downs }
}

/** A rig whose stream was open and heard of a minute ago, then dropped; every try after it fails at once unless `hold` says. */
async function dropped() {
  const r = rig()
  r.link.start()
  r.last().opened()
  const heard = r.now()
  await r.pass(10_000)
  r.last().end()
  await r.flush()
  return { ...r, heard }
}

describe('a drop', () => {
  it('says nothing when the stream is back within its time', async () => {
    const r = await dropped()
    await r.pass(RETRY_FIRST_MS)
    expect(r.tries).toHaveLength(2)
    r.last().opened()
    await r.pass(60_000)
    expect(r.said).toEqual([])
  })

  it('is said once, as of when the server was last heard, while its tries go on failing, and goes when the stream answers', async () => {
    const r = await dropped()
    await r.pass(LOST_AFTER_MS - 1)
    expect(r.link.lost).toBeNull()
    await r.pass(1)
    expect(r.link.lost).toBe(r.heard)
    for (let i = 0; i < 4; i++) {
      r.last().end()
      await r.pass(20_000)
    }
    expect(r.said).toEqual([r.heard])
    r.last().opened()
    expect(r.said).toEqual([r.heard, null])
  })

  it('that ends a night of sleep starts its time over, however often the machine sleeps', async () => {
    const r = await dropped()
    await r.sleep(9 * 3_600_000)
    expect(r.link.lost).toBeNull()
    await r.sleep(3_600_000)
    expect(r.link.lost).toBeNull()
    r.last().opened()
    await r.pass(60_000)
    expect(r.said).toEqual([])
  })

  it('that lasts after a sleep is said a whole time later', async () => {
    const r = await dropped()
    await r.sleep(9 * 3_600_000)
    await r.pass(LOST_AFTER_MS - 1)
    expect(r.link.lost).toBeNull()
    await r.pass(1)
    expect(r.link.lost).toBe(r.heard)
  })

  it('of a stream that never opened is said as of its first failure', async () => {
    const r = rig()
    r.link.start()
    await r.pass(3000)
    const failed = r.now()
    r.last().end()
    await r.pass(LOST_AFTER_MS)
    expect(r.link.lost).toBe(failed)
  })

  it('is not said once the token is refused, the token changes or the page to connect shows', async () => {
    const refused = await dropped()
    await refused.pass(RETRY_FIRST_MS)
    refused.last().end(false)
    await refused.pass(60_000)
    expect([refused.said, refused.tries.length]).toEqual([[], 2])

    const stopped = await dropped()
    stopped.link.stop()
    await stopped.pass(60_000)
    expect([stopped.said, stopped.open(), stopped.tries.length]).toEqual([[], 0, 1])

    const changed = await dropped()
    await changed.pass(LOST_AFTER_MS)
    changed.link.start()
    expect(changed.link.lost).toBeNull()
    changed.last().opened()
    await changed.pass(60_000)
    expect(changed.said).toEqual([changed.heard, null])
  })
})

describe('trying again', () => {
  it('Try now ends the try under way and leaves one open, showing that it tries until the stream answers', async () => {
    const r = await dropped()
    await r.pass(LOST_AFTER_MS)
    const before = r.tries.length
    r.link.tryNow()
    expect(r.tries).toHaveLength(before + 1)
    expect([r.open(), r.link.trying]).toEqual([1, true])
    r.link.tryNow()
    expect(r.tries, 'a key held presses once').toHaveLength(before + 1)
    await r.pass(TRY_SHOWN_MS)
    expect(r.link.trying, 'as long as its try runs').toBe(true)
    r.last().opened()
    expect([r.link.trying, r.link.lost]).toEqual([false, null])
  })

  it('a press while its try runs leaves it to answer, for five seconds; a try that hangs longer is replaced', async () => {
    const r = await dropped()
    await r.pass(LOST_AFTER_MS)
    r.link.tryNow()
    const n = r.tries.length
    for (let i = 0; i < 6; i++) {
      await r.pass(700)
      r.link.tryNow()
    }
    expect([r.tries.length, r.last().signal.aborted]).toEqual([n, false])
    await r.pass(LOST_AFTER_MS - 6 * 700)
    r.link.tryNow()
    expect([r.tries.length, r.open()]).toEqual([n + 1, 1])
    r.last().end()
    await r.pass(TRY_SHOWN_MS)
    r.link.tryNow()
    expect(r.tries, 'a refused try is over: a press tries again').toHaveLength(n + 2)
  })

  it('a try refused at once still shows, then the back-off starts from its first wait', async () => {
    const r = await dropped()
    for (let i = 0; i < 6; i++) {
      await r.pass(15_000)
      r.last().end()
    }
    await r.flush()
    r.link.tryNow()
    const n = r.tries.length
    r.last().end()
    await r.pass(TRY_SHOWN_MS - 1)
    expect(r.link.trying).toBe(true)
    await r.pass(1)
    expect(r.link.trying).toBe(false)
    expect(r.link.lost).toBe(r.heard)
    await r.pass(RETRY_FIRST_MS)
    expect(r.tries).toHaveLength(n + 1)
  })

  it('a read answered while the stream waits opens it at once; while one is open or being tried it does nothing', async () => {
    const r = await dropped()
    r.link.answered()
    expect(r.tries).toHaveLength(2)
    r.link.answered()
    expect(r.tries, 'being tried').toHaveLength(2)
    r.last().opened()
    r.link.answered()
    expect(r.tries, 'open').toHaveLength(2)
    await r.pass(60_000)
    expect(r.tries, 'the wait it replaced starts no other').toHaveLength(2)
  })
})
