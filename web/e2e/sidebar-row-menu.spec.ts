import type { Locator, Page } from '@playwright/test'
import { firstDraw } from './decisions-helpers'
import { offList } from './layout'
import { budget, expect, standingRoute, test, type Api, type Session } from './fixtures'

// A row's More menu in the sidebar stays open while its row moves between the list's sections. An agent ends its turn (Working to
// Finished), starts another (back to Working), all while a person has the menu open on its row: the row is drawn again in its new
// section, and the menu was the old row's, so it closed under the person's pointer (CI, the clone spec: a Yardmaster attempt's row
// went Finished, Working, Finished as its menu opened). The list keeps the open menu now; only the person closes it.
const sessions: string[] = []
/** The app's one clock ticks this often (NOW_TICK_MS in `app/composables/useNow.ts`, which needs Vue's auto-imports to load). */
const NOW_TICK_MS = 15_000
/** A row's time is said in minutes (howLong, #1400). */
const MINUTE_MS = 60_000
/** An expect's cap (the config's), and the cap of the wait for a session to run: what a step of the Stop cases adds to its test's timeout. */
const STEP_MS = 15_000
const RUN_MS = 30_000

test.afterAll(async ({ api }) => {
  for (const id of sessions) await api.stopSession(id)
})

/** The session's row in the section `key` of the sidebar's list. */
function rowIn(page: Page, key: 'working' | 'finished' | 'exited', s: Session): Locator {
  return page.locator(`[data-session-list="sidebar"] [data-sidebar-section="${key}"] [data-sidebar-row="s:${s.id}"]`)
}

/** Sets the session's turn through the attention route and waits for the server to hold it. */
async function turn(api: Api, s: Session, state: 'working' | 'done') {
  await api.ok('POST', `/api/sessions/${s.id}/attention`, { state })
  await expect.poll(async () => (await api.session(s.id)).attention?.state, { timeout: 15_000 }).toBe(state)
}

/** The row is drawn in `key` and nowhere else: the move has been drawn. */
async function movedTo(page: Page, key: 'working' | 'finished', s: Session) {
  const other = key === 'working' ? 'finished' : 'working'
  await expect(rowIn(page, key, s)).toHaveAttribute('data-row-state', key, { timeout: 15_000 })
  await expect(rowIn(page, other, s)).toHaveCount(0)
}

/** The menu open on the row as it is drawn in `key`: its More button says so and the menu it controls is shown, with the row's items. */
async function menuOnRow(page: Page, key: 'working' | 'finished', s: Session) {
  const more = rowIn(page, key, s).locator('[data-row-more]')
  await expect(more).toHaveAttribute('aria-expanded', 'true')
  const id = await more.getAttribute('aria-controls')
  expect(id, 'More names the menu it opens').toBeTruthy()
  const menu = page.locator(`[role="menu"][id="${id}"]`)
  await expect(menu).toBeVisible()
  await expect(menu.getByRole('menuitem', { name: /^Rename…/ })).toBeVisible()
  await expect(page.getByRole('menu')).toHaveCount(1)
}

test("a row's More menu stays open while its row moves between Working and Finished, and the clock ticks", async ({ page, api }) => {
  // One tick of the app's clock is waited for below.
  test.setTimeout(test.info().timeout + NOW_TICK_MS)
  const s = await api.ok<Session>('POST', '/api/sessions', { agentId: 'claude', name: 'e2e row menu' })
  sessions.push(s.id)
  await expect.poll(async () => (await api.session(s.id)).status, { timeout: 30_000 }).toBe('running')
  await turn(api, s, 'working')
  await page.goto('/crews')
  await movedTo(page, 'working', s)

  // More, on the working row.
  await rowIn(page, 'working', s).hover()
  await rowIn(page, 'working', s).locator('[data-row-more]').click()
  await menuOnRow(page, 'working', s)

  // The pointer leaves the list, which holds still under it. Its turn ends: the row is drawn in Finished, its menu open on it there.
  await offList(page)
  await turn(api, s, 'done')
  await movedTo(page, 'finished', s)
  await menuOnRow(page, 'finished', s)

  // Another turn starts, as the attempt's did on CI: back in Working, the menu still open.
  await turn(api, s, 'working')
  await movedTo(page, 'working', s)
  await menuOnRow(page, 'working', s)

  // The clock ticks (the row's time is drawn again): the menu stays. The page's clock is set two minutes on, its timers left alone.
  const age = rowIn(page, 'working', s).locator('[data-row-time]')
  const before = await age.textContent()
  await page.clock.setSystemTime(Date.now() + 2 * MINUTE_MS)
  await expect(age).not.toHaveText(before ?? '', { timeout: NOW_TICK_MS + 5_000 })
  await menuOnRow(page, 'working', s)

  // The person closes it, and a move after that opens nothing.
  await page.keyboard.press('Escape')
  await expect(page.getByRole('menu')).toHaveCount(0)
  await turn(api, s, 'done')
  await movedTo(page, 'finished', s)
  await expect(rowIn(page, 'finished', s).locator('[data-row-more]')).toHaveAttribute('aria-expanded', 'false')
  await expect(page.getByRole('menu')).toHaveCount(0)
})

for (const answer of ['Cancel', 'Stop'] as const) {
  test(`a row's More menu stays closed after choosing Stop… and answering ${answer}`, async ({ page, api }) => {
    const s = await api.ok<Session>('POST', '/api/sessions', { agentId: 'claude', name: 'e2e menu stop' })
    sessions.push(s.id)
    // Each group of waits adds its caps to the test's timeout as it starts (AGENTS.md: a test's timeout bounds a hang, not its steps).
    budget(RUN_MS + STEP_MS)
    await expect.poll(async () => (await api.session(s.id)).status, { timeout: RUN_MS }).toBe('running')
    await turn(api, s, 'working')
    // Keep the stopped row in view without a click that could dismiss a reopened menu.
    await api.ok('PUT', '/api/ui/layout', { v: 1, sidebar: { folds: { exited: false } } })
    await page.goto('/crews')
    const row = page.locator(`[data-session-list="sidebar"] [data-sidebar-row="s:${s.id}"]`)
    const more = row.locator('[data-row-more]')
    await firstDraw(row)
    await row.hover()
    await more.click()
    await page.getByRole('menuitem', { name: /^Stop…/ }).click()
    budget(2 * STEP_MS)
    await expect(row.locator('[data-row-stop-confirm]')).toHaveText(`Stop ${s.name}?`)
    await expect(page.getByRole('menu')).toHaveCount(0)

    budget(4 * STEP_MS)
    await row.getByRole('button', { name: answer, exact: true }).click()
    await expect(row).toHaveAttribute('data-row-state', answer === 'Stop' ? 'exited' : 'working')
    await expect(row.locator('[data-row-stop-confirm]')).toHaveCount(0)
    await expect(more).toHaveAttribute('aria-expanded', 'false')
    await expect(page.getByRole('menu')).toHaveCount(0)

    budget(3 * STEP_MS)
    await row.hover()
    await more.click()
    await expect(more).toHaveAttribute('aria-expanded', 'true')
    await expect(page.getByRole('menu')).toBeVisible()
    await page.keyboard.press('Escape')
    await expect(page.getByRole('menu')).toHaveCount(0)
  })
}

// The Stop question by keyboard alone (#1292): the menu that asked it is gone, so the question takes the focus; Escape and Cancel
// call it off and leave the focus on the row; Enter stops.
test("a row's Stop question takes the focus from its menu, and gives it back to the row", async ({ page, api }) => {
  const s = await api.ok<Session>('POST', '/api/sessions', { agentId: 'claude', name: 'e2e menu stop keys' })
  sessions.push(s.id)
  budget(RUN_MS)
  await expect.poll(async () => (await api.session(s.id)).status, { timeout: RUN_MS }).toBe('running')
  await page.goto('/crews')
  const row = page.locator(`[data-session-list="sidebar"] [data-sidebar-row="s:${s.id}"]`)
  const link = row.locator('a[href]')
  const more = row.locator('[data-row-more]')
  const stop = row.locator('[data-confirm-stop]')
  const cancel = row.getByRole('button', { name: 'Cancel', exact: true })
  await firstDraw(row)

  /** More, End (Stop… is last), Enter: the question, its Stop focused, no menu left. */
  async function ask() {
    budget(6 * STEP_MS)
    await more.focus()
    await page.keyboard.press('Enter')
    await expect(page.getByRole('menuitem').first()).toBeFocused()
    await page.keyboard.press('End')
    await expect(page.getByRole('menuitem', { name: /^Stop…/ })).toBeFocused()
    await page.keyboard.press('Enter')
    await expect(page.getByRole('menu')).toHaveCount(0)
    await expect(row.locator('[data-row-stop-confirm]')).toHaveText(`Stop ${s.name}?`)
    await expect(stop).toBeFocused()
  }
  /** The question gone, the focus on the row, its menu closed. */
  async function calledOff() {
    budget(3 * STEP_MS)
    await expect(row.locator('[data-row-stop-confirm]')).toHaveCount(0)
    await expect(link).toBeFocused()
    await expect(page.getByRole('menu')).toHaveCount(0)
  }

  await ask()
  await page.keyboard.press('Escape')
  await calledOff()

  await ask()
  budget(STEP_MS)
  await page.keyboard.press('Shift+Tab')
  await expect(row.getByRole('button', { name: 'Cancel', exact: true })).toBeFocused()
  await page.keyboard.press('Enter')
  await calledOff()

  // A context menu that asked nothing, opened over Cancel and dismissed, gives Cancel its focus back: never Stop.
  await ask()
  budget(5 * STEP_MS)
  await page.keyboard.press('Shift+Tab')
  await expect(cancel).toBeFocused()
  await page.keyboard.press('Shift+F10')
  await expect(page.getByRole('menuitem').first()).toBeFocused()
  await page.keyboard.press('Escape')
  await expect(page.getByRole('menu')).toHaveCount(0)
  await expect(cancel).toBeFocused()
  await page.keyboard.press('Enter')
  await calledOff()

  // Enter held on More's Stop…: its repeat answers nothing.
  budget(8 * STEP_MS)
  await more.focus()
  await page.keyboard.press('Enter')
  await expect(page.getByRole('menuitem').first()).toBeFocused()
  await page.keyboard.press('End')
  await expect(page.getByRole('menuitem', { name: /^Stop…/ })).toBeFocused()
  await page.keyboard.down('Enter')
  await expect(stop).toBeFocused()
  await page.keyboard.down('Enter') // the repeat
  await page.keyboard.up('Enter')
  await expect(row.locator('[data-row-stop-confirm]')).toHaveText(`Stop ${s.name}?`)
  await expect(stop).toBeFocused()
  expect((await api.session(s.id)).status).toBe('running')
  // Nor does the repeat of an Enter held on Cancel open the row.
  await page.keyboard.press('Shift+Tab')
  await expect(cancel).toBeFocused()
  await page.keyboard.down('Enter')
  await expect(link).toBeFocused()
  await page.keyboard.down('Enter') // the repeat
  await page.keyboard.up('Enter')
  await calledOff()
  await expect(page).toHaveURL(/\/crews$/)

  // The context menu, asked from the row by keyboard: it closes with an animation of its own and must not take the focus back.
  budget(5 * STEP_MS)
  await expect(link).toBeFocused()
  await page.keyboard.press('Shift+F10')
  await expect(page.getByRole('menuitem').first()).toBeFocused()
  await page.keyboard.press('End')
  await expect(page.getByRole('menuitem', { name: /^Stop…/ })).toBeFocused()
  await page.keyboard.press('Enter')
  await expect(page.getByRole('menu')).toHaveCount(0)
  await expect(stop).toBeFocused()
  await page.keyboard.press('Escape')
  await calledOff()

  await ask()
  budget(STEP_MS)
  await page.keyboard.press('Enter')
  await expect.poll(async () => (await api.session(s.id)).status, { timeout: STEP_MS }).toMatch(/exited|stopped/)
  // Still on the page it began on: no repeat of a held key opened the row on the way.
  await expect(page).toHaveURL(/\/crews$/)
})

// The row moves to another section while its question shows: the control that had the focus has it there, so Enter means what it did.
test("a row's Stop question keeps its focus as the row moves between sections", async ({ page, api }) => {
  const s = await api.ok<Session>('POST', '/api/sessions', { agentId: 'claude', name: 'e2e stop moves' })
  sessions.push(s.id)
  budget(RUN_MS + STEP_MS)
  await expect.poll(async () => (await api.session(s.id)).status, { timeout: RUN_MS }).toBe('running')
  await turn(api, s, 'working')
  await page.goto('/crews')
  await firstDraw(rowIn(page, 'working', s))

  budget(4 * STEP_MS)
  await rowIn(page, 'working', s).locator('[data-row-more]').focus()
  await page.keyboard.press('Enter')
  await expect(page.getByRole('menuitem').first()).toBeFocused()
  await page.keyboard.press('End')
  await expect(page.getByRole('menuitem', { name: /^Stop…/ })).toBeFocused()
  await page.keyboard.press('Enter')
  await expect(page.getByRole('menu')).toHaveCount(0)
  await expect(rowIn(page, 'working', s).locator('[data-confirm-stop]')).toBeFocused()

  // Its turn ends: Stop is still Stop.
  budget(4 * STEP_MS)
  await turn(api, s, 'done')
  await movedTo(page, 'finished', s)
  await expect(rowIn(page, 'finished', s).locator('[data-confirm-stop]')).toBeFocused()

  // On Cancel, another turn starts: Cancel is still Cancel.
  budget(6 * STEP_MS)
  await page.keyboard.press('Shift+Tab')
  await expect(rowIn(page, 'finished', s).getByRole('button', { name: 'Cancel', exact: true })).toBeFocused()
  await turn(api, s, 'working')
  await movedTo(page, 'working', s)
  await expect(rowIn(page, 'working', s).getByRole('button', { name: 'Cancel', exact: true })).toBeFocused()
})

// Asked with the pointer, the question takes nothing: a press meant to open the row leaves no Enter that stops it.
test("a row's Stop question asked with the pointer takes no focus", async ({ page, api }) => {
  const s = await api.ok<Session>('POST', '/api/sessions', { agentId: 'claude', name: 'e2e stop pointer' })
  sessions.push(s.id)
  budget(RUN_MS)
  await expect.poll(async () => (await api.session(s.id)).status, { timeout: RUN_MS }).toBe('running')
  await page.goto('/crews')
  const row = page.locator(`[data-session-list="sidebar"] [data-sidebar-row="s:${s.id}"]`)
  const stop = row.locator('[data-confirm-stop]')
  const focus = () => page.evaluate(() => document.activeElement?.tagName)
  await firstDraw(row)

  budget(17 * STEP_MS)
  expect(await focus()).toBe('BODY')
  await row.hover()
  await row.locator('[data-row-stop]').click()
  await expect(stop).toBeVisible()
  expect(await focus()).toBe('BODY')
  await page.keyboard.press('Enter')
  await expect(stop).toBeVisible()
  expect((await api.session(s.id)).status).toBe('running')
  // Its Cancel gives nothing back.
  await row.getByRole('button', { name: 'Cancel', exact: true }).click()
  await expect(stop).toHaveCount(0)
  expect(await focus()).toBe('BODY')
  await row.hover()
  await row.locator('[data-row-stop]').click()
  // Cancel reached and pressed with keys leaves the focus on the row, though the question took none.
  await expect(stop).toBeVisible()
  await page.keyboard.press('Tab')
  await expect(row.getByRole('button', { name: 'Cancel', exact: true })).toBeFocused()
  await page.keyboard.press('Enter')
  await expect(stop).toHaveCount(0)
  await expect(row.locator('a[href]')).toBeFocused()
  // A click no pointer made (an assistive press), after a pointer's press elsewhere: the button's click says so, and it takes the focus.
  await page.mouse.click(700, 5)
  await row.locator('[data-row-stop]').evaluate((el: HTMLElement) => el.click())
  await expect(stop).toBeFocused()
  await page.keyboard.press('Escape')
  await expect(stop).toHaveCount(0)
  await row.hover()
  await row.locator('[data-row-stop]').click()
  await stop.click()
  await expect.poll(async () => (await api.session(s.id)).status, { timeout: STEP_MS }).toMatch(/exited|stopped/)
})

// A run's header by keys: the same question, over every member of the run.
test("a run's Stop question takes the focus by key, and a held Enter stops no member", async ({ page, api }) => {
  const crew = (
    await api.ok<{ crew: { id: string } }>('POST', '/api/crews', {
      name: 'e2e stop keys crew',
      goal: 'be listed',
      cwd: '',
      where: 'server',
      isolation: 'none',
      openAfterLaunch: false,
      members: ['one', 'two'].map((name) => ({ name, agentId: 'claude', prompt: 'say hello', start: { when: 'immediately' } })),
    })
  ).crew.id
  const runId = (await api.launchCrew(crew)).id
  const statuses = async () => (await api.run(runId)).members.map((m) => m.status).join()
  try {
    budget(RUN_MS)
    await expect.poll(statuses, { timeout: RUN_MS }).toBe('running,running')
    await page.goto('/crews')
    const block = page.locator(`[data-session-list="sidebar"] [data-sidebar-run-block="${runId}"]`)
    await firstDraw(block)
    // The members' turns end by themselves and move the block: begin once it has come to rest.
    budget(RUN_MS)
    await expect(block).toHaveAttribute('data-row-state', 'finished', { timeout: RUN_MS })
    const link = block.locator('a[href]').first()
    const question = block.locator('[data-run-stop-confirm]')
    const stop = block.locator('[data-confirm-stop]')
    const heldEnter = async () => {
      await page.keyboard.down('Enter')
      await expect(stop).toBeFocused()
      await page.keyboard.down('Enter') // the repeat
      await page.keyboard.up('Enter')
      await expect(question).toBeVisible()
      await expect(stop).toBeFocused()
      expect(await statuses()).toBe('running,running')
    }

    budget(8 * STEP_MS)
    await link.focus()
    await page.keyboard.press('Shift+F10')
    await expect(page.getByRole('menuitem').first()).toBeFocused()
    await page.keyboard.press('End')
    await expect(page.getByRole('menuitem', { name: /^Stop/ })).toBeFocused()
    await heldEnter()
    await expect(page.getByRole('menu')).toHaveCount(0)
    await page.keyboard.press('Escape')
    await expect(question).toHaveCount(0)
    await expect(link).toBeFocused()

    budget(8 * STEP_MS)
    await block.locator('[data-run-stop]').focus()
    await heldEnter()
    await page.keyboard.press('Shift+Tab')
    await expect(block.getByRole('button', { name: 'Cancel', exact: true })).toBeFocused()
    await page.keyboard.press('Enter')
    await expect(question).toHaveCount(0)
    await expect(link).toBeFocused()

    budget(2 * STEP_MS)
    await page.mouse.click(700, 5)
    await block.locator('[data-run-stop]').evaluate((el: HTMLElement) => el.click())
    await expect(stop).toBeFocused()
  } finally {
    await api.stopRun(runId)
    await api.call('DELETE', `/api/crews/${encodeURIComponent(crew)}`)
  }
})

// A key pressed while the pointer is down on Stop (Shift, a modifier held) does not make the press a key's.
test("a key held during a pointer's press on Stop gives the question no focus", async ({ page, api }) => {
  const s = await api.ok<Session>('POST', '/api/sessions', { agentId: 'claude', name: 'e2e stop shift' })
  sessions.push(s.id)
  budget(RUN_MS)
  await expect.poll(async () => (await api.session(s.id)).status, { timeout: RUN_MS }).toBe('running')
  await page.goto('/crews')
  const row = page.locator(`[data-session-list="sidebar"] [data-sidebar-row="s:${s.id}"]`)
  const stop = row.locator('[data-confirm-stop]')
  await firstDraw(row)

  budget(4 * STEP_MS)
  await row.hover()
  await row.locator('[data-row-stop]').hover()
  await page.mouse.down()
  await page.keyboard.down('Shift')
  await page.mouse.up()
  await page.keyboard.up('Shift')
  await expect(stop).toBeVisible()
  await expect(stop).not.toBeFocused()
  await page.keyboard.press('Enter')
  await expect(stop).toBeVisible()
  expect((await api.session(s.id)).status).toBe('running')
})

// Asked by the pointer, then by keys over the same question: it takes the focus now, so it gives it back.
test("a Stop question asked again by key gives the focus back after a pointer's Cancel", async ({ page, api }) => {
  const s = await api.ok<Session>('POST', '/api/sessions', { agentId: 'claude', name: 'e2e stop again' })
  sessions.push(s.id)
  budget(RUN_MS)
  await expect.poll(async () => (await api.session(s.id)).status, { timeout: RUN_MS }).toBe('running')
  await page.goto('/crews')
  const row = page.locator(`[data-session-list="sidebar"] [data-sidebar-row="s:${s.id}"]`)
  const stop = row.locator('[data-confirm-stop]')
  const link = row.locator('a[href]')
  await firstDraw(row)

  budget(8 * STEP_MS)
  await row.hover()
  await row.locator('[data-row-stop]').click()
  await expect(stop).toBeVisible()
  await link.focus()
  await expect(link).toBeFocused()
  await page.keyboard.press('Shift+F10')
  await expect(page.getByRole('menuitem').first()).toBeFocused()
  await page.keyboard.press('End')
  await expect(page.getByRole('menuitem', { name: /^Stop…/ })).toBeFocused()
  await page.keyboard.press('Enter')
  await expect(page.getByRole('menu')).toHaveCount(0)
  await expect(stop).toBeFocused()
  await row.getByRole('button', { name: 'Cancel', exact: true }).click()
  await expect(stop).toHaveCount(0)
  await expect(link).toBeFocused()
})

// Stop answered with a key: the focus is on the row at once, and a stop that fails leaves it there.
test('a Stop answered with a key leaves the focus on the row, also when the stop fails', async ({ page, api }) => {
  const s = await api.ok<Session>('POST', '/api/sessions', { agentId: 'claude', name: 'e2e stop fails' })
  sessions.push(s.id)
  budget(RUN_MS)
  await expect.poll(async () => (await api.session(s.id)).status, { timeout: RUN_MS }).toBe('running')
  await standingRoute(page)
  let asked = () => {}
  const held = new Promise<void>((resolve) => (asked = resolve))
  let fail = () => {}
  const failing = new Promise<void>((resolve) => (fail = resolve))
  await page.route(`**/api/sessions/${s.id}`, async (route) => {
    if (route.request().method() !== 'DELETE') return route.fallback()
    asked()
    await failing
    await route.fulfill({ status: 500, json: { error: { code: 'e2e', message: 'the stop was refused' } } })
  })
  await page.goto('/crews')
  const row = page.locator(`[data-session-list="sidebar"] [data-sidebar-row="s:${s.id}"]`)
  const link = row.locator('a[href]')
  await firstDraw(row)

  budget(7 * STEP_MS)
  await link.focus()
  await expect(link).toBeFocused()
  await page.keyboard.press('x')
  await expect(row.locator('[data-confirm-stop]')).toBeFocused()
  await page.keyboard.press('Enter')
  await held
  await expect(row.locator('[data-confirm-stop]')).toHaveCount(0)
  await expect(link).toBeFocused()
  fail()
  await expect(page.getByText(`Stop ${s.name} failed`).first()).toBeVisible()
  await expect(row).toBeVisible()
  await expect(link).toBeFocused()
})

test("a row's More menu does not reopen by itself or take focus when its session ends into folded Exited and Exited is unfolded", async ({ page, api }) => {
  const s = await api.ok<Session>('POST', '/api/sessions', { agentId: 'claude', name: 'e2e menu folded exit' })
  sessions.push(s.id)
  budget(RUN_MS + STEP_MS)
  await expect.poll(async () => (await api.session(s.id)).status, { timeout: RUN_MS }).toBe('running')
  await turn(api, s, 'working')
  await page.goto('/crews')
  await firstDraw(rowIn(page, 'working', s))

  budget(6 * STEP_MS)
  await rowIn(page, 'working', s).hover()
  await rowIn(page, 'working', s).locator('[data-row-more]').click()
  await menuOnRow(page, 'working', s)

  // Off the list, which holds still under the pointer. Stopped outside the menu while Exited is folded (its default): the row leaves the drawn list and the menu disappears.
  await offList(page)
  await api.stopSession(s.id)
  const exited = page.locator('[data-session-list="sidebar"] [data-sidebar-section="exited"]')
  budget(4 * STEP_MS)
  await expect(rowIn(page, 'working', s)).toHaveCount(0)
  await expect(exited).toHaveAttribute('data-folded', 'true')
  await expect(rowIn(page, 'exited', s)).toHaveCount(0)
  await expect(page.getByRole('menu')).toHaveCount(0)

  // Unfolding Exited draws the row anew: its More menu stays closed and the section header keeps the focus.
  const header = exited.locator('> button')
  budget(7 * STEP_MS)
  await header.click()
  await expect(exited).toHaveAttribute('data-folded', 'false')
  const exitedRow = rowIn(page, 'exited', s)
  const more = exitedRow.locator('[data-row-more]')
  await expect(exitedRow).toHaveAttribute('data-row-state', 'exited')
  await expect(more).toBeAttached()
  // Reka mounts the menu's Teleport in onMounted and moves focus in FocusScope's nextTick: two frames let both run if open.
  await page.evaluate(() => new Promise<void>((r) => requestAnimationFrame(() => requestAnimationFrame(() => r()))))
  await expect(more).toHaveAttribute('aria-expanded', 'false')
  await expect(page.getByRole('menu')).toHaveCount(0)
  await expect(header).toBeFocused()

  budget(3 * STEP_MS)
  await exitedRow.hover()
  await more.click()
  await expect(more).toHaveAttribute('aria-expanded', 'true')
  await expect(page.getByRole('menu')).toBeVisible()
  await page.keyboard.press('Escape')
  await expect(page.getByRole('menu')).toHaveCount(0)
})
