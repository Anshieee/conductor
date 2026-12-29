import { rmSync } from 'node:fs'
import type { Page } from '@playwright/test'
import { dayPage, expect, test } from './fixtures'
import { budget, chatServer, firstTurn, joined, launch, LONG_MS, openSession, readStub, say, STEP_MS, stubFile, toChat } from './chat-fixtures'
import type { OwnServer } from './own-server'

// A question a chat's agent asks with its own question tool (issue 1355), against the chat's stub on a server of the spec's own: the
// stub puts the tool's call to the session's route as the prompt tool does, reads the answer as Claude Code does (the answers by the
// question's words, over the call's own questions) and says in its turn's words what it was told.
test.describe.configure({ mode: 'serial' })

let own: OwnServer
const sessions: string[] = []

test.beforeAll(async () => {
  test.setTimeout(120_000)
  own = await chatServer('chat-question')
})

test.afterAll(async () => {
  for (const id of sessions) await own.api.stopSession(id)
  await own.stop()
})

const WORDS = 'Which colour should the heading be?'
const card = (page: Page) => page.locator('[data-chat-view] [data-permission-question]').last()

test('a question is answered with one press of a choice, or in words, and the agent goes on with it; a second window shows the same end', async ({ browser }) => {
  const api = own.api
  const { s, conv } = await launch(api, sessions, 'e2e chat question', 'asker-proto')
  const page = await dayPage(browser, { server: own.started })
  const second = await dayPage(browser, { server: own.started, width: 390, height: 844 })
  let guest: Awaited<ReturnType<typeof joined>> | undefined
  try {
    const view = await openSession(page, s.id)
    await firstTurn(page, api, s.id)
    await toChat(api, s.id, view)
    await second.goto(page.url())
    guest = await joined(browser, own, s.id, 'view')

    await say(page, 'ask colour')
    budget(16 * STEP_MS + 5 * LONG_MS)
    for (const p of [page, second]) {
      const q = card(p)
      await expect(q).toHaveAttribute('data-permission-state', 'open', { timeout: LONG_MS })
      await expect(q.locator('[data-agent-question-words]')).toHaveText(WORDS)
      await expect(q.locator('button[data-agent-question-choice]')).toHaveText([/^Red\s*Warm, and hard to miss\.$/, /^Blue\s*Calm, as the rest of the page is\.$/])
      // No JSON, no field's name, no tool's name, nothing to allow.
      expect(await q.innerText()).not.toMatch(/[{}"]|multiSelect|options|header|AskUserQuestion|Use a tool|Allow/)
      // Nothing of it wider than its card.
      expect(await q.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true)
    }
    // A link's viewer: the same words and choices, no button.
    await expect(card(guest.g).locator('div[data-agent-question-choice]')).toHaveCount(2, { timeout: LONG_MS })
    await expect(card(guest.g).locator('button')).toHaveCount(0)
    await expect(card(guest.g).locator('[data-permission-operator-only]')).toBeVisible()
    // The session's row and its question say the agent asks, in its words.
    const row = page.locator(`#dashboard-sidebar-main [data-sidebar-row="s:${s.id}"]`).first()
    await expect(row).toContainText(`Asks a question: ${WORDS}`)
    await expect(page.locator('body')).not.toContainText('Use a tool?')
    if (process.env.QUESTION_SHOTS) for (const [n, p] of [['1440', page], ['390', second]] as const) await p.screenshot({ path: `${process.env.QUESTION_SHOTS}/open-${n}.png` })

    await card(page).locator('[data-agent-question-choice]').nth(1).click()
    await expect.poll(() => readStub(own, conv, 'allowed'), { timeout: LONG_MS }).toBe('Blue\n')
    await expect(page.locator('[data-chat-view]')).toContainText('stub was told: Blue', { timeout: LONG_MS })
    for (const p of [page, second, guest.g]) await expect(card(p).locator('[data-permission-end]')).toHaveText(/^Picked( by .+)?: Blue$/, { timeout: LONG_MS })
    await expect(row).not.toContainText('Asks a question')

    // Words of one's own, sent with Enter.
    await say(page, 'ask colour')
    budget(8 * STEP_MS + 4 * LONG_MS)
    await expect(card(page)).toHaveAttribute('data-permission-state', 'open', { timeout: LONG_MS })
    await expect(card(page).locator('[data-agent-question-send]')).toBeDisabled()
    await card(page).locator('[data-agent-question-text]').fill('Green, "like" <moss>')
    await card(page).locator('[data-agent-question-text]').press('Enter')
    await expect.poll(() => readStub(own, conv, 'allowed'), { timeout: LONG_MS }).toBe('Green, "like" <moss>\n')
    await expect(page.locator('[data-chat-view]')).toContainText('stub was told: Green, "like" <moss>', { timeout: LONG_MS })
    await expect(card(page).locator('[data-permission-end]')).toHaveText(/^Answered( by .+)?: Green, "like" <moss>$/)
    if (process.env.QUESTION_SHOTS) for (const [n, p] of [['1440', page], ['390', second]] as const) await p.screenshot({ path: `${process.env.QUESTION_SHOTS}/ended-${n}.png` })
  } finally {
    await guest?.ctx.close()
    await second.context().close()
    await page.context().close()
  }
})

test('a deny carries its reason; several questions, and one that takes several choices, keep the card of a call', async ({ browser }) => {
  const api = own.api
  const { s, conv } = await launch(api, sessions, 'e2e chat question deny', 'asker-proto')
  const page = await dayPage(browser, { server: own.started })
  try {
    const view = await openSession(page, s.id)
    await firstTurn(page, api, s.id)
    await toChat(api, s.id, view)
    await say(page, 'ask colour')
    budget(8 * STEP_MS + 3 * LONG_MS)
    await expect(card(page)).toHaveAttribute('data-permission-state', 'open', { timeout: LONG_MS })
    await card(page).locator('[data-permission-message]').fill('Decide yourself.')
    await card(page).locator('[data-permission-deny]').click()
    await expect.poll(() => readStub(own, conv, 'denied'), { timeout: LONG_MS }).toBe('Decide yourself.\n')
    await expect(card(page).locator('[data-permission-end]')).toHaveText(/^Denied/)
    for (const kind of ['two', 'several']) {
      rmSync(stubFile(own, conv, 'denied'), { force: true })
      await say(page, `ask ${kind}`)
      budget(8 * STEP_MS + 2 * LONG_MS)
      const q = card(page)
      await expect(q.locator('[data-permission-words]')).toHaveText('Use a tool?', { timeout: LONG_MS })
      await expect(q.locator('[data-permission-tool]')).toHaveText('AskUserQuestion')
      await expect(q.locator('[data-agent-question-choice]')).toHaveCount(0)
      await expect(q.locator('[data-permission-buttons] button')).toHaveText(['Allow once', 'Deny'])
      await q.locator('[data-permission-deny]').click()
      await expect.poll(() => readStub(own, conv, 'denied'), { timeout: LONG_MS }).toBe('The operator denied this call.\n')
    }
  } finally {
    await page.context().close()
  }
})
