import { writeFileSync } from 'node:fs'
import type { Browser, Page } from '@playwright/test'
import { dayPage, expect, test, type Session } from './fixtures'
import { budget, firstTurn, LONG_MS, openSession, readStub, say, STEP_MS, stubFile, toChat } from './chat-fixtures'
import { ownServer, type OwnServer } from './own-server'

// A question Codex asks in a chat while its turn goes on (issue 1373), against the stub's Codex mode on a server of the spec's own: the
// stub asks in the shape recorded of Codex, takes what is steered into its turn and says what it heard.
test.describe.configure({ mode: 'serial' })

let own: OwnServer
const sessions: string[] = []

test.beforeAll(async () => {
  test.setTimeout(120_000)
  own = await ownServer('chat-codex-question', {
    agents: [{ id: 'codex-proto', from: 'codex', env: { STUB_CODEX_VERSION: '0.172.0', STUB_NODE: process.execPath }, protocol: { name: 'codex-app-server' }, oneWord: true }],
  })
})

test.afterAll(async () => {
  for (const id of sessions) await own.api.stopSession(id)
  await own.stop()
})

/** A Codex chat on the page, and its thread. */
async function codexChat(browser: Browser, name: string, size: { width?: number; height?: number } = {}): Promise<{ page: Page; s: Session; thread: string }> {
  const s = await own.api.ok<Session>('POST', '/api/sessions', { agentId: 'codex-proto', name })
  sessions.push(s.id)
  const page = await dayPage(browser, { server: own.started, ...size })
  const view = await openSession(page, s.id)
  await firstTurn(page, own.api, s.id)
  const thread = (await own.api.session(s.id)).agentSession?.id ?? ''
  expect(thread).not.toBe('')
  await toChat(own.api, s.id, view)
  return { page, s, thread }
}

/** Watches the whole page from here for a line shown as waiting; what it saw, if anything. */
async function neverWaiting(page: Page): Promise<() => Promise<string[]>> {
  await page.evaluate(() => {
    const w = window as unknown as { sawWaiting: string[] }
    w.sawWaiting = []
    const look = () => {
      document.querySelectorAll('[data-chat-prompt][data-prompt-state="queued"], [data-chat-prompt-line]').forEach((el) => {
        if (el.matches('[data-prompt-state="queued"]') || el.textContent?.includes('Sends when')) w.sawWaiting.push(el.textContent ?? '')
      })
    }
    new MutationObserver(look).observe(document.body, { subtree: true, childList: true, attributes: true, characterData: true })
    look()
  })
  return () => page.evaluate(() => (window as unknown as { sawWaiting: string[] }).sawWaiting)
}

const needsYou = 'The agent asks a question.'
const methods = (thread: string, method: string) =>
  readStub(own, thread, 'wire')
    .split('\n')
    .filter((l) => l.includes(`"method":"${method}"`))

test('a question with five choices stays text, needs you, and every line written from then on goes at once', async ({ browser }) => {
  const { page, s, thread } = await codexChat(browser, 'e2e codex question five')
  try {
    const chat = page.locator('[data-chat-view]')
    const row = page.locator(`#dashboard-sidebar-main [data-sidebar-row="s:${s.id}"]`).first()
    await say(page, 'question five')
    budget(6 * STEP_MS + 4 * LONG_MS)
    await expect(chat).toContainText('Which day suits you?', { timeout: LONG_MS })
    await expect(row).toContainText(needsYou, { timeout: LONG_MS })
    await expect(chat.locator('[data-permission-question]')).toHaveCount(0)
    await expect(chat).toHaveAttribute('data-turn-running', 'true')

    const waited = await neverWaiting(page)
    await say(page, 'is Sunday possible?')
    await expect(chat).toContainText('stub heard: is Sunday possible?', { timeout: LONG_MS })
    await expect(row).not.toContainText(needsYou)
    await say(page, 'Friday, finish')
    await expect(chat).toContainText('stub heard: Friday, finish', { timeout: LONG_MS })
    await expect(chat).not.toHaveAttribute('data-turn-running', 'true', { timeout: LONG_MS })
    expect(await waited()).toEqual([])
    expect(methods(thread, 'turn/steer')).toHaveLength(2)
    // Each line stands after what it answers.
    const words = await chat.innerText()
    const places = ['Which day suits you?', '\nis Sunday possible?', 'stub heard: is Sunday possible?', '\nFriday, finish', 'stub heard: Friday, finish'].map((w) => words.indexOf(w))
    expect(places).toEqual([...places].sort((a, b) => a - b))
    expect(places[0]).toBeGreaterThanOrEqual(0)

    // In a turn that asked nothing a line waits for its end, as ever.
    await say(page, 'hold now')
    budget(6 * STEP_MS + 3 * LONG_MS)
    await expect.poll(() => readStub(own, thread, 'held'), { timeout: LONG_MS }).toContain('held')
    await say(page, 'for later')
    await expect(chat.locator('[data-chat-prompt][data-prompt-state="queued"]')).toContainText('Sends when the turn ends.', { timeout: LONG_MS })
  } finally {
    await page.context().close()
  }
})

test('a question of three choices is a card: a pick reaches the turn that waits, and a line in the box answers it as well', async ({ browser }) => {
  const { page, s, thread } = await codexChat(browser, 'e2e codex question card')
  try {
    const chat = page.locator('[data-chat-view]')
    const row = page.locator(`#dashboard-sidebar-main [data-sidebar-row="s:${s.id}"]`).first()
    const card = chat.locator('[data-permission-question]').last()
    await say(page, 'question one')
    budget(9 * STEP_MS + 5 * LONG_MS)
    await expect(card).toHaveAttribute('data-permission-state', 'open', { timeout: LONG_MS })
    await expect(card.locator('[data-agent-question-words]')).toHaveText('Which drink do you want?')
    await expect(card.locator('button[data-agent-question-choice]')).toHaveText(['Tea', 'Coffee', 'Water'])
    await expect(card.locator('[data-permission-deny], [data-permission-message]')).toHaveCount(0)
    await expect(row).toContainText(needsYou)
    // The question's words stand once, and the box keeps its look and its words.
    expect((await chat.innerText()).split('Which drink do you want?')).toHaveLength(2)
    await expect(chat.locator('[data-chat-box] textarea').first()).toHaveAttribute('placeholder', /^Message /)

    await card.locator('[data-agent-question-choice]').nth(1).click()
    await expect(chat).toContainText('stub heard: picked Coffee', { timeout: LONG_MS })
    await expect(card.locator('[data-permission-end]')).toHaveText(/^Picked( by .+)?: Coffee$/)
    await expect(row).not.toContainText(needsYou)
    expect(methods(thread, 'turn/steer')).toHaveLength(1)
    await expect(chat).not.toHaveAttribute('data-turn-running', 'true', { timeout: LONG_MS })

    // Words of one's own on the card, after the turn that asked has ended.
    await say(page, 'question late')
    budget(6 * STEP_MS + 4 * LONG_MS)
    await expect(chat).toContainText('stub chat: question late', { timeout: LONG_MS })
    await expect(chat).not.toHaveAttribute('data-turn-running', 'true', { timeout: LONG_MS })
    await expect(card).toHaveAttribute('data-permission-state', 'open')
    await expect(row).toContainText(needsYou)
    await card.locator('[data-agent-question-text]').fill('Milk, "warm"')
    await card.locator('[data-agent-question-text]').press('Enter')
    await expect(chat).toContainText('stub chat: picked Milk, "warm"', { timeout: LONG_MS })
    await expect(card.locator('[data-agent-question-typed]')).toHaveText('Milk, "warm"')
    await expect(chat).not.toHaveAttribute('data-turn-running', 'true', { timeout: LONG_MS })

    // A line in the box is the answer too, and never shown as waiting; nor is a second in that turn.
    await say(page, 'question one')
    budget(9 * STEP_MS + 4 * LONG_MS)
    await expect(card).toHaveAttribute('data-permission-state', 'open', { timeout: LONG_MS })
    const waited = await neverWaiting(page)
    await say(page, 'Tea, I think')
    await expect(card.locator('[data-permission-end]')).toHaveText(/^Answered( by .+)? in the(ir|( person's)) own words\.$/, { timeout: LONG_MS })
    await expect(chat).toContainText('stub heard: Tea, I think', { timeout: LONG_MS })
    await say(page, 'and finish')
    await expect(chat).toContainText('stub heard: and finish', { timeout: LONG_MS })
    await expect(chat).not.toHaveAttribute('data-turn-running', 'true', { timeout: LONG_MS })
    expect(await waited()).toEqual([])
    // A question the older way is untouched (chat-codex.spec.ts); no verdict or reply frame went for a line.
    expect(methods(thread, 'turn/steer').filter((l) => l.includes('send_user_message_question_reply'))).toHaveLength(1)
  } finally {
    await page.context().close()
  }
})

test('the card at 390 x 844 holds a long file path in its question and in a choice', async ({ browser }) => {
  const { page } = await codexChat(browser, 'e2e codex question narrow', { width: 390, height: 844 })
  try {
    const chat = page.locator('[data-chat-view]')
    const card = chat.locator('[data-permission-question]').last()
    await say(page, 'question path')
    budget(4 * STEP_MS + 2 * LONG_MS)
    await expect(card).toHaveAttribute('data-permission-state', 'open', { timeout: LONG_MS })
    await expect(card.locator('[data-agent-question-choice]').first()).toContainText('notes.txt')
    // Nothing of it past the card's edge, nor the card past the window's.
    expect(
      await card.evaluate((el) => {
        const box = el.getBoundingClientRect()
        const past = Array.from(el.querySelectorAll('*')).filter((c) => c.getClientRects().length > 0 && (c.getBoundingClientRect().right > box.right + 0.5 || c.getBoundingClientRect().left < box.left - 0.5))
        return { past: past.map((c) => c.outerHTML.slice(0, 200)), wide: el.scrollWidth > el.clientWidth, out: box.right > innerWidth || box.left < 0 }
      }),
    ).toEqual({ past: [], wide: false, out: false })
    await card.locator('[data-agent-question-choice]').nth(1).click()
    await expect(chat).toContainText('stub heard: picked Another', { timeout: LONG_MS })
  } finally {
    await page.context().close()
  }
})

test('Stop ends a question; one whose turn has ended still needs you', async ({ browser }) => {
  const { page, s } = await codexChat(browser, 'e2e codex question stop')
  try {
    const chat = page.locator('[data-chat-view]')
    const row = page.locator(`#dashboard-sidebar-main [data-sidebar-row="s:${s.id}"]`).first()
    await say(page, 'question two')
    budget(8 * STEP_MS + 6 * LONG_MS)
    await expect(row).toContainText(needsYou, { timeout: LONG_MS })
    await expect(chat).toContainText('Which size do you want?')
    await chat.locator('[data-chat-stop]').click()
    await expect(chat.locator('[data-chat-turn-stopped]')).toBeVisible({ timeout: LONG_MS })
    await expect(row).not.toContainText(needsYou)

    await say(page, 'question late')
    await expect(chat).toContainText('stub chat: question late', { timeout: LONG_MS })
    await expect(chat).not.toHaveAttribute('data-turn-running', 'true', { timeout: LONG_MS })
    await expect(row).toContainText(needsYou)
    await say(page, 'Tea')
    await expect(chat).toContainText('stub chat: Tea', { timeout: LONG_MS })
    await expect(row).not.toContainText(needsYou)
  } finally {
    await page.context().close()
  }
})

for (const size of [
  { width: 390, height: 844 },
  { width: 1440, height: 900 },
])
  test(`the newest words stay in view once a question's card has scrolled away, at ${size.width}`, async ({ browser }) => {
    const { page, thread } = await codexChat(browser, `e2e codex question lines ${size.width}`, size)
    try {
      const chat = page.locator('[data-chat-view]')
      const scroll = chat.locator('[data-chat-scroll]')
      const away = chat.locator('[data-chat-permission-away]')
      const below = () => scroll.evaluate((el) => Math.round(el.scrollHeight - el.scrollTop - el.clientHeight))
      let told = 0
      const tell = async (n: number) => {
        budget(STEP_MS)
        writeFileSync(stubFile(own, thread, 'lines'), String((told += n)))
        await expect(chat).toContainText(`stub line ${told}`)
      }
      await say(page, 'question one')
      budget(2 * LONG_MS)
      await expect(chat.locator('[data-permission-question]')).toHaveAttribute('data-permission-state', 'open', { timeout: LONG_MS })
      // One by one until the card is gone and the line above the box says what it asks, then on.
      while (!(await away.isVisible())) {
        expect(told).toBeLessThan(60)
        await tell(1)
      }
      await expect.poll(below).toBeLessThanOrEqual(1)
      for (const n of [1, 1, 1, 20]) {
        await tell(n)
        await expect.poll(below).toBeLessThanOrEqual(1)
      }
      // A person who scrolled up stays where they are.
      await scroll.evaluate((el) => (el.scrollTop = el.scrollHeight / 2))
      await expect.poll(below).toBeGreaterThan(48)
      const at = await scroll.evaluate((el) => el.scrollTop)
      await tell(5)
      expect(await scroll.evaluate((el) => el.scrollTop)).toBe(at)
    } finally {
      await page.context().close()
    }
  })
