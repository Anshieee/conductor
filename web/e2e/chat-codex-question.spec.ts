import type { Browser, Page } from '@playwright/test'
import { dayPage, expect, test, type Session } from './fixtures'
import { budget, firstTurn, LONG_MS, openSession, readStub, say, STEP_MS, toChat } from './chat-fixtures'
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
