import type { Locator, Page } from '@playwright/test'
import { atRest, budget, dayPage, expect, test, type Session } from './fixtures'
import { lineRow } from './line'
import { ownServer, type OwnServer } from './own-server'
import { Proxy } from './proxy'

// A lost connection, as the bar at the foot says it for the whole app (#1413): the page reaches a server of the spec's own through a
// proxy that cuts every connection and refuses new ones at the same address, then lets them through again. That a short drop says
// nothing is proved on a clock of the test's own (eventsLink.test.ts): a loaded machine may take longer to come back.

const STEP_MS = 15_000
/** The fact comes five seconds after the drop, and goes with the stream's next answer: a retry is at most 15 s away. */
const SAID_MS = 30_000

let srv: OwnServer
let proxy: Proxy
let at: { baseURL: string; token: string }
let session: Session

test.beforeAll(async () => {
  srv = await ownServer('connection')
  proxy = new Proxy(Number(new URL(srv.started.baseURL).port))
  at = { ...srv.started, baseURL: `http://127.0.0.1:${await proxy.listen()}` }
  session = await srv.api.ok<Session>('POST', '/api/sessions', { agentId: 'claude', name: 'connection' })
  // A question waits, so that Needs you has its number, its row and its mark to keep.
  await srv.api.ok('POST', `/api/sessions/${session.id}/attention`, { state: 'needs_input', message: 'Which branch?' })
  await srv.api.ok('POST', '/api/dispatch/projects', { opId: 'cut-1', key: 'CUT', name: 'Cut' })
  await srv.api.ok('POST', '/api/crews', { name: 'cut', goal: 'g', cwd: '', where: 'server', isolation: 'none', openAfterLaunch: false, yolo: null, members: [{ name: 'lead', agentId: 'claude', prompt: '', start: { when: 'immediately' } }], people: [{ name: 'Ana', responsibilities: ['acceptance'] }] })
})
test.afterEach(() => proxy.mend())
test.afterAll(async () => {
  proxy?.close()
  await srv?.stop()
})

const open = (browser: Parameters<typeof dayPage>[0], o: Parameters<typeof dayPage>[1]) => dayPage(browser, { ...o, server: at as OwnServer['started'] })
const fact = (page: Page) => lineRow(page).locator('[data-line-fact="lost"]')
const press = (page: Page) => fact(page).locator('[data-line-fact-press]')

/** Resolves once the server has answered the page's stream anew. */
const streamed = (page: Page) => page.waitForResponse((r) => new URL(r.url()).pathname === '/api/events' && r.ok(), { timeout: SAID_MS })

/** The boxes of what must not move: the sidebar's rows and tiles, the page's header, its content's own children, the bar's presses. */
function boxes(page: Page): Promise<Record<string, number[]>> {
  return page.evaluate(() => {
    const out: Record<string, number[]> = {}
    const of = (name: string, els: NodeListOf<Element>) => {
      let i = 0
      for (const e of Array.from(els)) {
        // What the terminal says of its own connection is its own: its card with Reconnect, and the header's badge, which has a word
        // while that connection is down (session-page.spec.ts).
        if (e.closest('.terminal-host') || (!e.matches('[data-session-bar], [data-slot="header"]') && e.querySelector('[data-transport-state]'))) continue
        const b = e.getBoundingClientRect()
        if (b.width && b.height) out[`${name} ${i++}`] = [b.x, b.y, b.width, b.height].map((n) => Math.round(n))
      }
    }
    of('sidebar', document.querySelectorAll('#dashboard-sidebar-main [data-session-list] li, #dashboard-sidebar-main [data-slot="footer"] a, #dashboard-sidebar-main [data-slot="footer"] button'))
    of('header', document.querySelectorAll('[data-page-column] [data-slot="header"], [data-page-column] h1, [data-session-bar], [data-session-bar] > *'))
    of('content', document.querySelectorAll('[data-page-column] [data-slot="body"], [data-page-column] [data-slot="body"] > *, [data-page-column] [data-slot="body"] > * > *'))
    of('bar', document.querySelectorAll('[data-line="page"], [data-line="page"] [data-line-earlier], [data-line="page"] [data-line-commands], [data-line="page"] [data-line-shortcuts]'))
    return out
  })
}

/** The boxes once two reads 300 ms apart agree. */
async function still(page: Page): Promise<Record<string, number[]>> {
  let last = await boxes(page)
  await expect
    .poll(
      async () => {
        const next = await boxes(page)
        const same = JSON.stringify(next) === JSON.stringify(last)
        last = next
        return same
      },
      { intervals: [300], message: 'the page at rest' },
    )
    .toBe(true)
  return last
}

const PAGES: Array<{ name: string; path: () => string; ready: (page: Page) => Locator }> = [
  { name: "a session's page", path: () => `/sessions/${session.id}`, ready: (p) => p.locator('[data-quick-reply]') },
  { name: 'the Yard', path: () => '/yard', ready: (p) => p.locator('[data-yard-grid]') },
  { name: 'the Roundhouse', path: () => '/roundhouse', ready: (p) => p.locator('[data-roundhouse-header]') },
  { name: 'Dispatch', path: () => '/dispatch/CUT', ready: (p) => p.locator('[data-page-column] h1').first() },
  { name: 'Settings', path: () => '/settings', ready: (p) => p.locator('[data-page-column] h1').first() },
  { name: 'Hosts', path: () => '/hosts', ready: (p) => p.locator('[data-hosts-section="this"]') },
  { name: "a person's page", path: () => '/people/Ana', ready: (p) => p.locator('[data-person-crew]') },
]

// These two read again as the stream goes, and said "Cannot reach the server" at once, whatever the bar waits for.
for (const { name, path, ready } of PAGES.slice(-2)) {
  test(`${name}: a drop of under two seconds puts no words over what it shows`, async ({ browser }) => {
    budget(2 * SAID_MS)
    const page = await open(browser, { path: path() })
    await expect(ready(page)).toBeVisible()
    await page.evaluate(() => {
      const w = window as unknown as { e2eAlerts: string[] }
      w.e2eAlerts = []
      new MutationObserver(() => {
        for (const e of Array.from(document.querySelectorAll('[data-page-column] [data-slot="body"]'))) if (e.textContent?.includes('Cannot reach the server')) w.e2eAlerts.push(e.textContent)
      }).observe(document.body, { childList: true, subtree: true, characterData: true })
    })
    const dropped = page.waitForEvent('requestfailed', { predicate: (r) => new URL(r.url()).pathname === '/api/sessions', timeout: SAID_MS })
    const back = streamed(page)
    proxy.cut()
    await dropped
    await page.waitForTimeout(1700)
    proxy.mend()
    await back
    await expect(ready(page)).toBeVisible()
    expect(await page.evaluate(() => (window as unknown as { e2eAlerts: string[] }).e2eAlerts)).toEqual([])
  })
}

for (const { name, path, ready } of PAGES) {
  test(`${name}: a lost connection is said in the bar with its time, Try now brings it back, and nothing else moves`, async ({ browser }) => {
    budget(2 * SAID_MS + 4 * STEP_MS)
    const page = await open(browser, { path: path() })
    await expect(ready(page)).toBeVisible()
    await expect(page.locator('#dashboard-sidebar-main [data-needs-read="true"]')).toBeAttached()
    await atRest(ready(page))
    const before = await still(page)
    const title = await page.title()

    proxy.cut()
    await expect(fact(page)).toBeVisible({ timeout: SAID_MS })
    await expect(fact(page)).toContainText(/No connection\s+as of \d\d:\d\d; it tries again by itself/)
    await expect(press(page)).toHaveText('Try now')
    await expect(lineRow(page).locator('[data-line-fact-said]')).toHaveText(/^No connection, as of \d\d:\d\d; it tries again by itself$/)
    // Nothing on the page says it a second time, and nothing has moved.
    await expect(page.getByText('polling', { exact: true })).toHaveCount(0)
    await expect(page.locator('[data-sidebar-decisions-stale], [data-sidebar-inbox-failed]')).toHaveCount(0)
    expect(await still(page), 'while the connection is lost').toEqual(before)
    expect(await page.title()).toBe(title)

    // Refused, the press shows that it was taken, and the words stay.
    await press(page).click()
    await expect(press(page)).toHaveText('Try now')
    await expect(fact(page)).toBeVisible()

    proxy.mend()
    const back = streamed(page)
    // The stream may come back by itself before the press: either way the words go once it answers.
    await press(page).click({ timeout: 2000 }).catch(() => undefined)
    await back
    await expect(fact(page)).toHaveCount(0)
    expect(await still(page), 'after the return').toEqual(before)
  })
}

test('the words go by themselves once the server is back, with no press', async ({ browser }) => {
  budget(2 * SAID_MS)
  const page = await open(browser, { path: '/agents' })
  proxy.cut()
  await expect(fact(page)).toBeVisible({ timeout: SAID_MS })
  const back = streamed(page)
  proxy.mend()
  await back
  await expect(fact(page)).toHaveCount(0)
})

test('Try now is tried at once: the button shows it while the try runs', async ({ browser }) => {
  budget(2 * SAID_MS)
  const page = await open(browser, { path: '/agents' })
  proxy.cut()
  await expect(fact(page)).toBeVisible({ timeout: SAID_MS })
  // The next try is held in the browser: what shows is the press's, for as long as its try runs.
  let release = () => {}
  const held = new Promise<void>((r) => (release = r))
  let tries = 0
  await page.route('**/api/events', async (route) => {
    tries++
    await held
    await route.continue().catch(() => undefined)
  })
  await expect.poll(async () => (await press(page).click(), tries)).toBeGreaterThan(0)
  await expect(press(page)).toHaveText('Trying…')
  proxy.mend()
  const back = streamed(page)
  release()
  await back
  await expect(fact(page)).toHaveCount(0)
})

test("a page with no sidebar says it too; on a phone's line the time and Try now stand, before a message", async ({ browser }) => {
  budget(4 * SAID_MS)
  const paste = await open(browser, { path: '/paste', ready: '[data-line="page"]' })
  const phone = await open(browser, { path: '/yard', width: 390, height: 844, touch: true })
  const row = lineRow(phone)
  await phone.context().grantPermissions(['clipboard-read', 'clipboard-write'])
  proxy.cut()
  await expect(fact(paste)).toBeVisible({ timeout: SAID_MS })
  await expect(fact(phone)).toBeVisible({ timeout: SAID_MS })
  await expect(fact(phone).locator('[data-line-fact-words]')).toHaveText(/^No connection\s+as of \d\d:\d\d$/)
  const button = (await press(phone).boundingBox())!
  expect(button.height).toBeGreaterThanOrEqual(44)
  expect(button.width).toBeGreaterThanOrEqual(44)
  expect((await row.boundingBox())!.height).toBe(44)
  // Where there is no room the time goes, whole, and never the button.
  await phone.addStyleTag({ content: '[data-page-column] { flex: none !important; width: 230px !important }' })
  const words = fact(phone).locator('[data-line-fact-words]')
  await expect
    .poll(() => words.evaluate((el) => Array.from(el.children, (c) => c.getBoundingClientRect().top < el.getBoundingClientRect().bottom - 1)))
    .toEqual([true, false])
  const narrow = (await press(phone).boundingBox())!
  expect(narrow.x + narrow.width).toBeLessThanOrEqual(230)
  proxy.mend()
})

const TRY_AGAIN = 'the credential could not be checked for now; try again'

test('what the server itself says to a read is said on the page, and stays there', async ({ browser }) => {
  budget(2 * SAID_MS)
  const page = await open(browser, { path: '/yard' })
  await expect(page.locator('[data-yard-grid]')).toBeVisible()
  for (const path of ['**/api/events', '**/api/sessions'])
    await page.route(path, (route) => route.fulfill({ status: 503, contentType: 'application/json', body: JSON.stringify({ error: { code: 'not_checked', message: TRY_AGAIN } }) }))
  proxy.cut()
  proxy.mend()
  const words = page.locator('[data-page-column]').getByText(TRY_AGAIN)
  await expect(words).toBeVisible({ timeout: SAID_MS })
  // Over some ten failed reads and tries it never goes.
  const gone = await words.evaluate(
    (el) =>
      new Promise<boolean>((resolve) => {
        const seen = new MutationObserver(() => !el.isConnected && resolve(true))
        seen.observe(document.body, { childList: true, subtree: true })
        setTimeout(() => resolve(false), 8000)
      }),
  )
  expect(gone).toBe(false)
})

test('a sign-in page in front of the server is no stream: No connection comes, and stays', async ({ browser }) => {
  budget(3 * SAID_MS)
  const page = await open(browser, { path: '/agents' })
  let answered = 0
  await page.route('**/api/events', async (route) => {
    await route.fulfill({ status: 200, contentType: 'text/html', body: '<html>Sign in</html>' })
    answered++
  })
  proxy.cut()
  proxy.mend()
  await expect(fact(page)).toBeVisible({ timeout: SAID_MS })
  const from = answered
  await expect.poll(() => answered, { timeout: SAID_MS }).toBeGreaterThan(from + 1)
  await expect(fact(page)).toBeVisible()
  await expect(fact(page).locator('[data-line-fact-words]')).toContainText('No connection')
})

test('Try now pressed again and again on a slow link leaves the first try to answer', async ({ browser }) => {
  budget(3 * SAID_MS)
  const page = await open(browser, { path: '/agents' })
  proxy.cut()
  await expect(fact(page)).toBeVisible({ timeout: SAID_MS })
  let tries = 0
  let release = () => {}
  const held = new Promise<void>((r) => (release = r))
  await page.route('**/api/events', async (route) => {
    tries++
    await held
    await route.continue().catch(() => undefined)
  })
  await expect.poll(async () => (await press(page).click(), tries)).toBeGreaterThan(0)
  await expect(press(page)).toHaveText('Trying…')
  const from = tries
  for (let i = 0; i < 3; i++) {
    await page.waitForTimeout(700)
    await press(page).click()
  }
  expect(tries).toBe(from)
  proxy.mend()
  const back = streamed(page)
  release()
  await back
  await expect(fact(page)).toHaveCount(0)
})

test('in a row of 600 px a failure that holds the line gives way first: No connection is whole, and the failure keeps its mark and Dismiss', async ({ browser }) => {
  budget(3 * SAID_MS)
  const page = await open(browser, { path: `/sessions/${session.id}`, width: 600 })
  const field = page.locator('[data-quick-reply] input')
  await field.fill('"'.repeat(4096))
  await field.press('Enter')
  const bar = lineRow(page)
  await expect(bar.locator('[data-line-left="failure"]')).toContainText('Not sent')
  const presses = () => bar.locator('[data-line-earlier], [data-line-commands], [data-line-shortcuts]').evaluateAll((els) => els.map((e) => e.getBoundingClientRect().x))
  const before = await presses()
  proxy.cut()
  await expect(fact(page)).toBeVisible({ timeout: SAID_MS })
  expect((await bar.boundingBox())!.width).toBe(600)
  const whole = await fact(page)
    .locator('[data-line-fact-words] > span')
    .first()
    .evaluate((el) => el.scrollWidth <= el.clientWidth && el.clientWidth >= 70)
  expect(whole, 'No connection, whole').toBe(true)
  const at = async (l: Locator) => (await l.boundingBox())!
  const [mark, dismiss, f, button, commands] = await Promise.all([bar.locator('[data-line-left] > .iconify').first(), bar.locator('[data-line-dismiss]'), fact(page), press(page), bar.locator('[data-line-commands]')].map(at))
  expect(mark!.width).toBe(14)
  expect(dismiss!.width).toBeGreaterThanOrEqual(50)
  expect(dismiss!.x + dismiss!.width).toBeLessThanOrEqual(f!.x + 1)
  expect(button!.x + button!.width).toBeLessThanOrEqual(f!.x + f!.width)
  expect(f!.x + f!.width).toBeLessThanOrEqual(commands!.x + 1)
  expect(await presses()).toEqual(before)
})

test('in a window of 390 px with a mouse No connection stands alone, whole, and the failure is there again after it', async ({ browser }) => {
  budget(3 * SAID_MS)
  const page = await open(browser, { path: '/', width: 390, height: 844 })
  const bar = lineRow(page)
  await page.goto(`/sessions/${session.id}`)
  const field = page.locator('[data-quick-reply] input')
  await field.fill('"'.repeat(4096))
  await field.press('Enter')
  await expect(bar.locator('[data-line-left="failure"]')).toContainText('Not sent')
  proxy.cut()
  await expect(fact(page)).toBeVisible({ timeout: SAID_MS })
  await expect(bar.locator('[data-line-left]')).toHaveCount(0)
  const whole = await fact(page)
    .locator('[data-line-fact-words] > span')
    .first()
    .evaluate((el) => el.scrollWidth <= el.clientWidth && el.clientWidth >= 70)
  expect(whole, 'No connection, whole').toBe(true)
  const at = async (l: Locator) => (await l.boundingBox())!
  const [button, commands, shortcuts] = await Promise.all([press(page), bar.locator('[data-line-commands]'), bar.locator('[data-line-shortcuts]')].map(at))
  expect(button!.x + button!.width).toBeLessThanOrEqual(commands!.x + 1)
  expect(shortcuts!.x + shortcuts!.width).toBeLessThanOrEqual(390)
  const back = streamed(page)
  proxy.mend()
  await back
  await expect(bar.locator('[data-line-left="failure"]')).toContainText('Not sent')
})

/** The desktop app's bridge, a stub: an update is ready and announced, a message with two buttons. */
async function announced(page: Page) {
  await page.context().addInitScript(({ token, url }) => {
    ;(window as unknown as { conductorDesktop: unknown }).conductorDesktop = {
      version: 'e2e',
      platform: 'linux',
      token: async () => token,
      settings: { get: async () => ({}), set: async (p: object) => p },
      serverState: async () => ({ state: 'running', url, failures: 0 }),
      onServerState: () => () => {},
      update: async () => ({ ready: '9.9.9', announce: true, restart: '', failed: '' }),
    }
  }, { token: at.token, url: at.baseURL })
  await page.reload()
  await expect(lineRow(page).locator('[data-line-left="button"]')).toContainText('Conductor 9.9.9 is ready')
}

for (const row of [1440 - 280, 960]) {
  test(`beside a message with two buttons in a row of ${row} px both keep their buttons, and nothing overlaps`, async ({ browser }) => {
    budget(2 * SAID_MS)
    const page = await open(browser, { path: '/agents', width: row === 960 ? 960 : 1440 })
    await announced(page)
    const bar = lineRow(page)
    const before = await bar.locator('[data-line-commands]').boundingBox()
    proxy.cut()
    await expect(fact(page)).toBeVisible({ timeout: SAID_MS })
    const parts = await bar.evaluate((el) =>
      ['line-earlier', 'line-text', 'line-action', 'line-fact', 'line-commands', 'line-shortcuts'].flatMap((name) =>
        Array.from(el.querySelectorAll(`[data-${name}]`), (e) => {
          const b = e.getBoundingClientRect()
          return { name, from: b.left, to: b.right, width: b.width }
        }),
      ),
    )
    expect(parts.map((p) => p.name)).toEqual(['line-earlier', 'line-text', 'line-action', 'line-action', 'line-fact', 'line-commands', 'line-shortcuts'])
    for (const [i, p] of parts.slice(1).entries()) expect(p.from, `${p.name} clear of ${parts[i]!.name}`).toBeGreaterThanOrEqual(parts[i]!.to - 1)
    expect(parts[1]!.width, "the message's text").toBeGreaterThanOrEqual(60)
    const [f, words, button] = await Promise.all([fact(page), fact(page).locator('[data-line-fact-words] > span').first(), press(page)].map((l) => l.boundingBox()))
    expect(words!.width, 'No connection, whole').toBeGreaterThanOrEqual(70)
    expect(button!.x + button!.width).toBeLessThanOrEqual(f!.x + f!.width)
    expect(await bar.locator('[data-line-commands]').boundingBox()).toEqual(before)
  })
}
