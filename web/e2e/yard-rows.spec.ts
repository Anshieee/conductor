import type { Browser, Locator, Page } from '@playwright/test'
import { budget, dayPage, expect, test, type Session } from './fixtures'
import { ageBy, inside, noOverlap, offList, probeColour, uncut } from './layout'
import { ownServer, type OwnServer } from './own-server'

// A session's row in the list (#1400), on a server of the spec's own with thirty sessions: every one is reached by scrolling the
// column, each says what it does and how long, and Yolo is marked on the ones that have it alone. Its sessions keep their states; a test that changes one makes its own.

const SESSIONS = 30
const STEP_MS = 15_000
const RUN_MS = 60_000
const AGE_MS = 4 * 60_000 + 5_000

let own: OwnServer
const ids: string[] = []
/** The sessions by what they do; `hers` is another person's view of one, attached for the whole spec. */
const at = {} as Record<'asking' | 'working' | 'finished' | 'plain' | 'yolo' | 'ended' | 'looked', string>
let hers: Page

test.beforeAll(async ({ browser }) => {
  test.setTimeout(4 * RUN_MS)
  own = await ownServer('yard-rows')
  const make = async (agentId: string, name: string, more: object = {}) => {
    const s = await own.api.ok<Session>('POST', '/api/sessions', { agentId, name, ...more })
    ids.push(s.id)
    return s.id
  }
  at.asking = await make('plain', 'asks a question')
  at.working = await make('claude', 'works on it')
  at.finished = await make('claude', 'finished its turn')
  at.yolo = await make('claude', 'runs with yolo', { yolo: true })
  at.looked = await make('claude', 'looked at')
  at.ended = await make('plain', 'has ended')
  at.plain = await make('plain', 'a plain program')
  await Promise.all(Array.from({ length: SESSIONS - ids.length }, (_, i) => make('plain', `quiet ${i + 1}`)))
  await expect.poll(async () => (await own.api.ok<{ sessions: Session[] }>('GET', '/api/sessions')).sessions.filter((s) => s.status === 'running').length, { timeout: RUN_MS }).toBe(SESSIONS)
  const say = (id: string, body: object) => own.api.ok('POST', `/api/sessions/${id}/attention`, body)
  await say(at.asking, { state: 'needs_input', message: 'Which branch?', options: [{ label: 'main', input: '1' }, { label: 'next', input: '2' }] })
  for (const id of [at.working, at.yolo]) await say(id, { state: 'working' })
  for (const id of [at.finished, at.looked]) await say(id, { state: 'done' })
  // A context of its own: dayPage's are closed at each test's end.
  const ctx = await browser.newContext({ baseURL: own.started.baseURL })
  await ctx.addInitScript((token) => localStorage.setItem('conductor.workbenchToken', token), own.started.token)
  hers = await ctx.newPage()
  await hers.goto(`/sessions/${at.looked}`)
  await expect.poll(async () => ((await own.api.session(at.looked)) as Session & { viewers: number }).viewers, { timeout: RUN_MS }).toBe(1)
})

test.afterAll(async () => {
  test.setTimeout(2 * RUN_MS)
  try {
    await hers?.context().close()
    await Promise.all(ids.map((id) => own.api.stopSession(id)))
  } finally {
    await own?.stop()
  }
})

const PLACES = [
  { list: 'sidebar', path: '/crews', width: 1440, height: 900, touch: false },
  { list: 'sidebar', path: '/crews', width: 2000, height: 810, touch: false },
  { list: 'page', path: '/sessions', width: 390, height: 844, touch: true },
] as const

const listOf = (page: Page, list: string) => page.locator(`[data-session-list="${list}"]`)
const rowOf = (list: Locator, id: string) => list.locator(`[data-sidebar-row="s:${id}"]`)

for (const p of PLACES) {
  test(`thirty sessions: the column scrolls to every one, ${p.width} x ${p.height}`, async ({ browser }) => {
    const page = await dayPage(browser, { server: own.started, ...p })
    const list = listOf(page, p.list)
    await expect(list.locator('[data-row-kind="session"]')).toHaveCount(SESSIONS)
    // As a person scrolls: the wheel over the column, half its height at a time, noting each row that is whole inside it.
    const box = (await list.boundingBox())!
    await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2)
    const seen = new Set<string>()
    const look = () =>
      list.evaluate((el) => {
        const l = el.getBoundingClientRect()
        const whole = Array.from(el.querySelectorAll('[data-row-kind="session"]')).filter((r) => {
          const b = r.getBoundingClientRect()
          return b.top >= l.top - 1 && b.bottom <= Math.min(l.bottom, innerHeight) + 1
        })
        return { rows: whole.map((r) => r.getAttribute('data-sidebar-row')!), top: el.scrollTop, end: el.scrollTop + el.clientHeight >= el.scrollHeight - 1 }
      })
    for (let i = 0; i < 30; i++) {
      const now = await look()
      for (const r of now.rows) seen.add(r)
      if (now.end) break
      await page.mouse.wheel(0, box.height / 2)
      await expect.poll(async () => (await look()).top, { timeout: STEP_MS }).toBeGreaterThan(now.top)
    }
    expect([...seen].sort()).toEqual(ids.map((id) => `s:${id}`).sort())
    await page.context().close()
  })
}

test('each row says what it does and for how long, and who else is here, on the desk and on a phone', async ({ browser }) => {
  budget(6 * STEP_MS)
  for (const p of [PLACES[0], PLACES[2]]) {
    const page = await dayPage(browser, { server: own.started, ...p })
    const list = listOf(page, p.list)
    await expect(rowOf(list, at.working).locator('[data-row-time]')).toHaveText(/^(now|\d+ min)$/)
    // The page's clock four minutes on: each state began at least that long ago.
    await ageBy(page, AGE_MS)
    await page.reload()
    for (const [id, word] of [[at.asking, 'needs you'], [at.working, 'working'], [at.finished, 'finished'], [at.plain, 'running']] as const) {
      const row = rowOf(list, id)
      await row.scrollIntoViewIfNeeded()
      await expect(row.locator('[data-status-word]')).toHaveText(word)
      await expect(row.locator('[data-row-time]')).toHaveText(/^([4-9]|\d\d) min$/)
      await expect(row.locator('[data-row-here]')).toHaveCount(0)
      await expect(row.locator('[data-row-meta]')).not.toContainText('server')
      for (const part of ['[data-row-name]', '[data-status-word]', '[data-row-time]']) await uncut(row.locator(part))
    }
    // The question and its answers stay in the row.
    await expect(rowOf(list, at.asking).locator('[data-row-prompt]')).toHaveText('Which branch?')
    await expect(rowOf(list, at.asking).locator('[data-row-choice]')).toHaveCount(2)
    // Looked at by another: the time still, and "1 here" on the second line.
    const looked = rowOf(list, at.looked)
    await looked.scrollIntoViewIfNeeded()
    await expect(looked.locator('[data-row-time]')).toHaveText(/^([4-9]|\d\d) min$/)
    await expect(looked.locator('[data-row-here]')).toHaveText('1 here')
    await inside(looked.locator('[data-row-here]'), looked.locator('[data-row-meta-line]'))
    // The time is at the far right of the name's line, after the mark.
    const [name, mark, time] = await Promise.all(['[data-row-name]', '[data-status-mark]', '[data-row-time]'].map((q) => looked.locator(q).boundingBox()))
    expect(time!.x, 'the time after the mark').toBeGreaterThan(mark!.x)
    expect(Math.abs(time!.y + time!.height / 2 - (name!.y + name!.height / 2)), "the time on the name's line").toBeLessThanOrEqual(3)
    expect((await looked.boundingBox())!.height, "a row's height").toBeCloseTo(p.touch ? 58 : 49, 0)
    await page.context().close()
  }
})

test("the session open here says nothing of this page's own look at it", async ({ browser }) => {
  const page = await dayPage(browser, { server: own.started, path: `/sessions/${at.plain}` })
  await expect.poll(async () => ((await own.api.session(at.plain)) as Session & { viewers: number }).viewers, { timeout: RUN_MS }).toBe(1)
  const list = listOf(page, 'sidebar')
  await expect(rowOf(list, at.plain).locator('a[aria-current="page"]')).toHaveCount(1)
  await expect(rowOf(list, at.looked).locator('[data-row-here]')).toHaveText('1 here')
  await expect(rowOf(list, at.plain).locator('[data-row-here]')).toHaveCount(0)
  await page.context().close()
})

test('Yolo is marked, with its word, on the rows that have it and on no other, never amber', async ({ browser }) => {
  budget(8 * STEP_MS)
  for (const theme of ['dark', 'light'] as const) {
    for (const p of [PLACES[0], PLACES[2]]) {
      const page = await dayPage(browser, { server: own.started, theme, ...p })
      const list = listOf(page, p.list)
      await expect(list.locator('[data-row-kind="session"]')).toHaveCount(SESSIONS)
      const badge = list.locator('[data-yolo-badge]')
      await expect(badge).toHaveCount(1)
      const row = rowOf(list, at.yolo)
      await row.scrollIntoViewIfNeeded()
      await expect(row.locator('[data-yolo-badge]')).toHaveText('yolo')
      await expect(row.locator('[data-yolo-mark]')).toBeVisible()
      await uncut(row.locator('[data-yolo-badge]'))
      await inside(row.locator('[data-yolo-badge]'), row.locator('[data-row-meta-line]'))
      await noOverlap(row.locator('[data-row-meta-line]'))
      const drawn = await row.locator('[data-yolo-mark]').evaluate((e) => getComputedStyle(e).backgroundColor)
      expect(drawn).toBe(await probeColour(page, 'var(--ui-text-muted)'))
      for (const amber of ['var(--ui-warning)', 'var(--ui-warning-text)']) expect(drawn).not.toBe(await probeColour(page, amber))
      // A mark, not a control.
      await expect(row.locator('[data-yolo-badge]').locator('button, [role="switch"]')).toHaveCount(0)
      await page.context().close()
    }
  }
})

test('a session that ended says how, and how long ago', async ({ browser }) => {
  await own.api.stopSession(at.ended)
  await expect.poll(async () => (await own.api.session(at.ended)).status, { timeout: RUN_MS }).toMatch(/^(exited|stopped)$/)
  const page = await dayPage(browser, { server: own.started, path: '/crews' })
  await ageBy(page, AGE_MS)
  await page.reload()
  const list = listOf(page, 'sidebar')
  await list.locator('[data-sidebar-section="exited"]').getByRole('button', { name: /^Exited/ }).click()
  const row = rowOf(list, at.ended)
  await expect(row.locator('[data-row-exit-line]')).toHaveText(/^(stopped|exit \d+)$/)
  await expect(row.locator('[data-row-time]')).toHaveText(/^([4-9]|\d\d) min$/)
  await page.context().close()
})

/** A person of their own on the server: a page on the session, its People chat open to write in. */
async function writer(browser: Browser, name: string, id: string): Promise<{ page: Page; say: (text: string) => Promise<void> }> {
  const page = await dayPage(browser, { server: own.started, path: '/crews' })
  await page.evaluate((n) => localStorage.setItem('conductor.displayName', n), name)
  await page.goto(`/sessions/${id}`)
  await page.locator('[data-inspector] [data-chat-tab]').click()
  const field = page.locator('[data-chat] [data-chat-input] textarea, [data-chat] textarea[data-chat-input]').first()
  return {
    page,
    say: async (text) => {
      await field.fill(text)
      await page.keyboard.press('Enter')
      await expect(page.locator('[data-chat] [data-chat-kind="message"]').filter({ hasText: text })).toHaveCount(1)
    },
  }
}

test('somebody writes in a session that is not open: their face and the count on its row, gone once it is opened', async ({ browser }) => {
  budget(2 * RUN_MS + 16 * STEP_MS)
  const id = at.working
  const page = await dayPage(browser, { server: own.started, path: '/crews' })
  const row = rowOf(listOf(page, 'sidebar'), id)
  await expect(row).toBeVisible()
  const waits = row.locator('[data-chat-unread]')
  const face = row.locator('[data-chat-unread-face]')
  const people = page.locator('[data-inspector] [data-chat-tab]')
  const button = people.locator('[data-rail-count="chat"]')
  const priya = await writer(browser, 'Priya Shah', id)
  const tom = await writer(browser, 'Tom Berg', id)

  await priya.say('look at the test')
  await expect(face).toHaveText('PS')
  await expect(waits).toHaveAttribute('data-chat-unread', '1')
  await expect(waits).toHaveAccessibleName('1 unread in chat, last person to write: Priya Shah')
  await tom.say('and at the docs')
  await expect(face).toHaveText('TB')
  await expect(waits).toHaveAttribute('data-chat-unread', '2')
  // Kept by the browser: a reload shows the same.
  await page.reload()
  await expect(face).toHaveText('TB')
  await expect(waits).toHaveAttribute('data-chat-unread', '2')

  // Opened: both go from the row, for good; the People button counts them still, and nothing opened by itself.
  // The button is the chat's once the page has connected to the session.
  await row.locator('a[href]').click()
  await expect(people).toBeVisible({ timeout: RUN_MS })
  await expect(button).toHaveText('2')
  await expect(waits).toHaveCount(0)
  await expect(page.locator('[data-chat]')).toHaveCount(0)
  await page.reload()
  await expect(people).toBeVisible({ timeout: RUN_MS })
  await expect(button).toHaveText('2')
  await expect(waits).toHaveCount(0)
  // The next message lights the row again, with the button's number.
  await priya.say('one more')
  await expect(button).toHaveText('3')
  await expect(waits).toHaveAttribute('data-chat-unread', '3')
  await expect(face).toHaveText('PS')
  // The chat shown: the count goes too. Put away, a new message counts from one in both places.
  await people.click()
  await expect(button).toHaveCount(0)
  await expect(waits).toHaveCount(0)
  await people.click()
  await expect(page.locator('[data-chat]')).toHaveCount(0)
  await tom.say('last word')
  await expect(button).toHaveText('1')
  await expect(waits).toHaveAttribute('data-chat-unread', '1')
  await expect(face).toHaveText('TB')
  for (const p of [page, priya.page, tom.page]) await p.context().close()
})

test('a count this browser kept before it kept who wrote shows on its row, until the session is opened', async ({ browser }) => {
  budget(RUN_MS)
  const id = at.yolo
  const page = await dayPage(browser, { server: own.started, path: '/crews' })
  await page.evaluate((id) => localStorage.setItem('conductor.chat.unread', JSON.stringify({ [`session:${id}`]: { count: 2, openedAt: '', ids: ['a', 'b'] } })), id)
  await page.reload()
  const row = rowOf(listOf(page, 'sidebar'), id)
  await expect(row.locator('[data-chat-unread="2"]')).toBeVisible()
  await expect(row.locator('[data-chat-unread-face]')).toHaveCount(0)
  await row.locator('a[href]').click()
  await expect(page.locator('[data-inspector] [data-chat-tab]')).toBeVisible({ timeout: RUN_MS })
  await expect(page.locator('[data-inspector] [data-rail-count="chat"]')).toHaveText('2')
  await expect(row.locator('[data-chat-unread]')).toHaveCount(0)
  await page.context().close()
})

/** A session of the test's own, at work. */
async function works(name: string): Promise<string> {
  const { id } = await own.api.ok<Session>('POST', '/api/sessions', { agentId: 'plain', name })
  await expect.poll(async () => (await own.api.session(id)).status, { timeout: RUN_MS }).toBe('running')
  await turn(id, 'working')
  return id
}
const turn = (id: string, state: 'working' | 'needs_input') => own.api.ok('POST', `/api/sessions/${id}/attention`, { state, ...(state === 'needs_input' ? { message: 'Which one?', options: [{ label: 'left', input: '1' }, { label: 'right', input: '2' }] } : {}) })
/** Ends a session and takes it off the server's list, as a person does: Stop, and once it has ended, Remove. */
async function removed(id: string) {
  await own.api.stopSession(id)
  await expect.poll(async () => (await own.api.session(id)).status, { timeout: RUN_MS }).toMatch(/^(exited|stopped)$/)
  await own.api.stopSession(id)
}
const inSection = (list: Locator, key: string, id: string) => list.locator(`[data-sidebar-section="${key}"] [data-sidebar-row="s:${id}"]`)

test('while the pointer is over the column no row changes place; they move when it leaves, or at a key typed elsewhere', async ({ browser }) => {
  budget(2 * RUN_MS + 14 * STEP_MS)
  const id = await works('held in place')
  let late = ''
  try {
    const page = await dayPage(browser, { server: own.started, path: '/crews' })
    const list = listOf(page, 'sidebar')
    const row = rowOf(list, id)
    const count = list.locator('[data-sidebar-section="working"] [data-section-count]')
    await row.hover()
    const n = Number((await count.textContent())!.replace(/\D/g, ''))
    const y = (await row.boundingBox())!.y

    // It asks: it lights up where it stands, its mark and its word, and does not grow: no question and no answer under the hand.
    // The newest is first; the next one is one of the thirty.
    await expect(list.locator('[data-sidebar-section="working"] [data-sidebar-row]').first()).toHaveAttribute('data-sidebar-row', `s:${id}`)
    const below = (await list.locator('[data-sidebar-section="working"] [data-sidebar-row]').nth(1).getAttribute('data-sidebar-row'))!
    const next = list.locator(`[data-sidebar-row="${below}"]`)
    const belowY = (await next.boundingBox())!.y
    expect(belowY).toBeGreaterThan(y)
    await turn(id, 'needs_input')
    await expect(row).toHaveAttribute('data-row-state', 'needs')
    await expect(row.locator('[data-status-mark]')).toHaveAttribute('data-status-mark', 'needs')
    await expect(row.locator('[data-status-word]')).toHaveText('needs you')
    await expect(row.locator('[data-row-prompt], [data-row-choice], [data-row-reply]')).toHaveCount(0)
    await expect(inSection(list, 'working', id)).toHaveCount(1)
    expect((await row.boundingBox())!.y).toBeCloseTo(y, 0)
    expect((await next.boundingBox())!.y).toBeCloseTo(belowY, 0)
    // A new session is counted (the page has it) and not drawn yet.
    late = await works('comes in later')
    await expect(count).toHaveText(`· ${n}`)
    await expect(rowOf(list, late)).toHaveCount(0)
    // The pointer leaves: the one moves, with its question and its answers, the other comes in.
    await offList(page)
    await expect(inSection(list, 'needs', id)).toHaveCount(1)
    await expect(row.locator('[data-row-prompt]')).toHaveText('Which one?')
    await expect(row.locator('[data-row-choice]')).toHaveText([/left/, /right/])
    await expect(inSection(list, 'working', id)).toHaveCount(0)
    await expect(inSection(list, 'working', late)).toHaveCount(1)

    // Over the column again: held, past a bare modifier, until a key is typed elsewhere, the pointer where it was.
    await row.hover()
    await turn(id, 'working')
    await expect(row).toHaveAttribute('data-row-state', 'working')
    await page.keyboard.press('Shift')
    await expect(inSection(list, 'needs', id)).toHaveCount(1)
    await page.getByPlaceholder('Filter sessions, runs, people').focus()
    await page.keyboard.type('e')
    await expect(inSection(list, 'working', id)).toHaveCount(1)
    // It comes back as the pointer moves over it; a session that is removed goes at once all the same.
    await row.hover({ position: { x: 20, y: 10 } })
    await row.hover({ position: { x: 24, y: 12 } })
    await turn(id, 'needs_input')
    await expect(row).toHaveAttribute('data-row-state', 'needs')
    await removed(late)
    late = ''
    await expect(list.locator('[data-row-name]', { hasText: 'comes in later' })).toHaveCount(0)
    await expect(inSection(list, 'working', id)).toHaveCount(1)
    await page.context().close()
  } finally {
    for (const s of [id, late]) if (s) await removed(s)
  }
})

test('while a finger is on the list no row changes place, on a phone', async ({ browser }) => {
  budget(2 * RUN_MS + 4 * STEP_MS)
  const id = await works('held by a finger')
  try {
    const page = await dayPage(browser, { server: own.started, ...PLACES[2] })
    const list = listOf(page, 'page')
    await expect(inSection(list, 'working', id)).toHaveCount(1)
    // On a section's header: a finger kept on a row opens its sheet.
    const head = (await list.locator('[data-sidebar-section="needs"] [data-section-count]').boundingBox())!
    const cdp = await page.context().newCDPSession(page)
    await cdp.send('Input.dispatchTouchEvent', { type: 'touchStart', touchPoints: [{ x: head.x + 4, y: head.y + head.height / 2 }] })
    await turn(id, 'needs_input')
    await expect(rowOf(list, id)).toHaveAttribute('data-row-state', 'needs')
    await expect(inSection(list, 'working', id)).toHaveCount(1)
    await cdp.send('Input.dispatchTouchEvent', { type: 'touchCancel', touchPoints: [] })
    await expect(inSection(list, 'needs', id)).toHaveCount(1)
    await page.context().close()
  } finally {
    await removed(id)
  }
})
