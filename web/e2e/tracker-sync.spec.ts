import type { Page } from '@playwright/test'
import { budget, dayPage, expect, test } from './fixtures'
import { fakeGitHub, type FakeGitHub } from './fake-github'
import { freeProjectKey, makeProject, opOf } from './dispatch-helpers'
import { onLine } from './line'
import { noSideways } from './layout'
import { ownServer, type OwnServer } from './own-server'
import { START_WAIT_MS } from './server'

// A project's sync with its GitHub repository (issue 1323, docs/plans/tracker-linking.md, "Sync"), against the e2e's fake GitHub
// (fake-github.ts) on a server of the spec's own in loopback mode: Sync shows in the project's header only where the project's tracker
// address is a GitHub repository; a project never synced here imports nothing as it opens, a press imports its open issues, and from
// then on the page's own quiet sync as it opens keeps them in step, once in ten minutes; a press imports a new issue and refreshes a
// changed one and says so; an imported ticket's images come in when it is first opened, and only then, in one tab of two that open it
// at once; a press whose reply never comes says so, and its tickets reach the list.

/** An expect's bound and an action's (the config's expect timeout). */
const STEP_MS = 15_000
const TOKEN = 'ghp_e2eFakeToken0123456789abcdefSYNC0'
const PNG = Buffer.from('89504e470d0a1a0a0000000d49484452000000010000000108060000001f15c4890000000d49444154789c6300010000000500010d0a2db40000000049454e44ae426082', 'hex')

let srv: OwnServer
let gh: FakeGitHub

test.beforeAll(async () => {
  test.setTimeout(START_WAIT_MS + 30_000)
  gh = await fakeGitHub({ owner: 'octo-sync', repo: 'gadgets' })
  srv = await ownServer('tracker-sync', { env: { CONDUCTOR_TRACKER_LOOPBACK: '1' } })
  await srv.api.ok('POST', '/api/trackers/github', { host: gh.host, token: TOKEN })
})

test.afterAll(async () => {
  await gh?.stop()
  await srv?.stop()
})

/** The repository's issues list, the address a person copies from GitHub. */
const issuesURL = () => `http://${gh.host}/${gh.owner}/${gh.repo}/issues`

/** A project tracked in the fake's repository. */
async function trackedProject(base: string): Promise<string> {
  const key = await freeProjectKey(srv.api, base)
  await srv.api.ok('POST', '/api/dispatch/projects', { opId: opOf(key, 'p'), key, name: `E2E project ${key}`, tracker: 'external', trackerUrl: issuesURL() })
  return key
}

/** A press of Sync through the API, naming the project as it is read now (its id and tracker address), as the page's press does. */
async function pressSync<T = { sync: { new: number } }>(key: string, step: string): Promise<T> {
  const read = await srv.api.ok<{ project: { id: string; trackerUrl: string } }>('GET', `/api/dispatch/projects/${key}`)
  return srv.api.ok<T>('POST', `/api/dispatch/projects/${key}/sync`, { opId: opOf(key, step), projectId: read.project.id, trackerUrl: read.project.trackerUrl })
}

/** The rows of the list that are the project's. */
const rows = (page: Page, key: string) => page.locator(`[data-ticket-row^="${key}-"]`)
/** The project's row of the issue with the title. */
const rowOf = (page: Page, key: string, title: string) => rows(page, key).filter({ hasText: title })

/** The issues this spec opened on the fake, which outlives a test (`--repeat-each` runs each test again on the same fake). */
const seeded = new Set<number>()
/** Puts the item on the fake, noted so the next test can close it. */
function seed(item: Parameters<FakeGitHub['set']>[0]): void {
  seeded.add(item.n)
  gh.set(item)
}
/** Closes every issue an earlier test opened, so a new project's sync brings in only what its own test opens. */
function closeEarlier(): void {
  for (const n of seeded) {
    const it = gh.item(n)
    if (it && it.state !== 'closed') gh.set({ ...it, state: 'closed', updatedAt: undefined })
  }
}

test('Sync shows only for a GitHub repository; opening imports nothing until a press, then the page’s own sync, once in ten minutes', async ({ browser }) => {
  budget(12 * STEP_MS)
  closeEarlier()
  seed({ n: 1, kind: 'issue', title: 'The first open issue', body: 'One.', state: 'open' })
  seed({ n: 2, kind: 'issue', title: 'A closed issue', body: 'Two.', state: 'closed' })
  seed({ n: 3, kind: 'pull', title: 'A pull request', body: 'Three.', state: 'open' })
  seed({ n: 4, kind: 'issue', title: 'The second open issue', body: 'Four.', state: 'open' })
  const native = await freeProjectKey(srv.api, 'GSN')
  await makeProject(srv.api, native)
  const key = await trackedProject('GSY')

  // A native project: Import, and no Sync, in the header or the palette; nothing is listed.
  const listedBefore = gh.count('list')
  const page = await dayPage(browser, { path: `/dispatch/${native}`, server: srv.started })
  await expect(page.locator('[data-dispatch-import-open]')).toBeVisible()
  await expect(page.locator('[data-dispatch-sync]')).toHaveCount(0)
  // Its empty list offers New ticket, then Import.
  const offered = page.locator('[data-list-empty] [data-page-action]')
  await expect(offered).toHaveCount(2)
  await expect(offered.nth(0)).toContainText('New ticket')
  await expect(offered.nth(1)).toContainText('Import from GitHub')

  // The tracked one, never synced here: Sync beside Import; the page's own sync, as it opens, imports nothing and lists nothing.
  const quiet = () =>
    page.waitForResponse((r) => new URL(r.url()).pathname === `/api/dispatch/projects/${key}/sync` && (r.request().postDataJSON() as { quiet?: boolean }).quiet === true)
  let asked = quiet()
  await page.goto(`/dispatch/${key}`)
  const sync = page.locator('[data-dispatch-sync]')
  await expect(sync).toBeVisible()
  const first = await asked
  expect(((await first.json()) as { sync: { skipped?: boolean } }).sync.skipped).toBe(true)
  // It names the project as the page read it: its id and its tracker address.
  const read = await srv.api.ok<{ project: { id: string; trackerUrl: string } }>('GET', `/api/dispatch/projects/${key}`)
  expect(first.request().postDataJSON()).toMatchObject({ projectId: read.project.id, trackerUrl: read.project.trackerUrl })
  await expect(rows(page, key)).toHaveCount(0)
  expect(gh.count('list') - listedBefore).toBe(0)
  await expect(onLine(page, /^Synced/)).toHaveCount(0)
  // Its empty list offers Sync first (the header's action), then Import; New ticket stays in the header.
  await expect(offered).toHaveCount(2)
  await expect(offered.nth(0)).toContainText('Sync with GitHub')
  await expect(offered.nth(1)).toContainText('Import from GitHub')

  // A press of the empty list's Sync brings in the two open issues, oldest first, and says so.
  await offered.first().click()
  await expect(onLine(page, `Synced ${gh.owner}/${gh.repo}: 2 new`)).toBeVisible()
  await expect(page.locator(`[data-ticket-row="${key}-1"]`)).toContainText('The first open issue')
  await expect(page.locator(`[data-ticket-row="${key}-2"]`)).toContainText('The second open issue')
  await expect(rows(page, key)).toHaveCount(2)
  await expect(rowOf(page, key, 'A closed issue')).toHaveCount(0)
  await expect(rowOf(page, key, 'A pull request')).toHaveCount(0)
  expect(gh.count('list') - listedBefore).toBe(1)

  // Opened again within ten minutes of the press: the server skips the page's own sync, and GitHub is not listed again.
  asked = quiet()
  await page.reload()
  await expect(sync).toBeVisible()
  expect(((await (await asked).json()) as { sync: { skipped?: boolean } }).sync.skipped).toBe(true)
  await expect(page.locator(`[data-ticket-row="${key}-2"]`)).toContainText('The second open issue')
  expect(gh.count('list') - listedBefore).toBe(1)

  // In the palette, by its words.
  await page.keyboard.press('Control+k')
  const palette = page.locator('[data-palette]')
  await palette.locator('input[data-palette-input]').fill('Sync with GitHub')
  await expect(palette.locator('[data-palette-row="page:sync"]')).toBeVisible()
  await page.keyboard.press('Escape')
  await expect(palette).toBeHidden()
  await page.context().close()
})

test('an archived project’s page sends no sync of its own as it opens, its Sync disabled', async ({ browser }) => {
  budget(6 * STEP_MS)
  const key = await trackedProject('GSA')
  await srv.api.ok('POST', `/api/dispatch/projects/${key}/archive`, { opId: opOf(key, 'a') })
  const syncs: string[] = []
  const page = await dayPage(browser, { path: '/', server: srv.started })
  page.on('request', (r) => {
    if (new URL(r.url()).pathname === `/api/dispatch/projects/${key}/sync`) syncs.push(r.url())
  })
  // The page decides once it holds the project and the tokens' list: wait for both answers, then a frame after them.
  const projectRead = page.waitForResponse((r) => new URL(r.url()).pathname === `/api/dispatch/projects/${key}` && r.request().method() === 'GET')
  const tokensRead = page.waitForResponse((r) => new URL(r.url()).pathname === '/api/trackers')
  await page.goto(`/dispatch/${key}`)
  await Promise.all([projectRead, tokensRead])
  await expect(page.getByText(`${key} is archived.`)).toBeVisible()
  await page.evaluate(() => new Promise<void>((r) => requestAnimationFrame(() => requestAnimationFrame(() => r()))))
  // Sync is shown and disabled, as Import is, and the page asked for no sync.
  await expect(page.locator('[data-dispatch-sync]')).toBeDisabled()
  await expect(page.locator('[data-dispatch-import-open]')).toBeDisabled()
  expect(syncs).toHaveLength(0)
  await page.context().close()
})

test('a press imports a new issue and refreshes a changed one, and says so; an image comes in when its ticket first opens', async ({ browser }) => {
  budget(16 * STEP_MS)
  closeEarlier()
  const key = await trackedProject('GSP')
  seed({ n: 21, kind: 'issue', title: 'An issue to change', body: 'Twenty-one.', state: 'open' })
  const first = await pressSync(key, 's1')
  expect(first.sync.new).toBe(1)
  const page = await dayPage(browser, { path: `/dispatch/${key}`, server: srv.started })
  const sync = page.locator('[data-dispatch-sync]')
  await expect(sync).toBeVisible()
  // The list as the first sync left it, drawn, before the fake changes.
  await expect(rowOf(page, key, 'An issue to change')).toHaveCount(1)

  gh.set({ ...gh.item(21)!, title: 'An issue changed on GitHub', updatedAt: undefined })
  seed({ n: 22, kind: 'issue', title: 'A new issue with a picture', body: 'Twenty-two.', state: 'open', images: [{ path: 'shot.png', type: 'image/png', bytes: PNG, alt: 'A screenshot' }] })
  const images = gh.count('image')
  await sync.click()
  await expect(onLine(page, `Synced ${gh.owner}/${gh.repo}: 1 new, 1 refreshed`)).toBeVisible()
  await expect(rowOf(page, key, 'An issue changed on GitHub')).toHaveCount(1)
  await expect(rowOf(page, key, 'An issue to change')).toHaveCount(0)
  const fresh = rowOf(page, key, 'A new issue with a picture')
  await expect(fresh).toHaveCount(1)
  // The sync downloads no image: the new ticket's comes in when it is first opened.
  expect(gh.count('image')).toBe(images)
  const freshKey = await fresh.getAttribute('data-ticket-row')
  // The page's refreshes of the ticket, counted as it asks them.
  const refreshes: string[] = []
  page.on('request', (r) => {
    if (r.method() === 'POST' && new URL(r.url()).pathname === `/api/dispatch/tickets/${freshKey}/external/refresh`) refreshes.push(r.url())
  })
  await page.goto(`/dispatch/${key}/${freshKey!.split('-').pop()}`)
  const panel = page.locator('#ticket-github[data-ticket-github]')
  await expect(panel.locator('[data-github-images] img')).toHaveCount(1)
  expect(gh.count('image')).toBe(images + 1)
  // Its read was fresh (the sync's): the image pending is what read it.
  expect(refreshes).toHaveLength(1)
  // Opened again: nothing is pending and the read is fresh, so the page asks no refresh. The page decides once it holds both the
  // ticket and the tokens' list: wait for both answers, then for the watch that decides to have run (a frame after them).
  const ticketRead = page.waitForResponse((r) => new URL(r.url()).pathname === `/api/dispatch/tickets/${freshKey}` && r.request().method() === 'GET')
  const tokensRead = page.waitForResponse((r) => new URL(r.url()).pathname === '/api/trackers')
  await page.reload()
  await Promise.all([ticketRead, tokensRead])
  await expect(panel.locator('[data-github-images] img')).toHaveCount(1)
  await page.evaluate(() => new Promise<void>((r) => requestAnimationFrame(() => requestAnimationFrame(() => r()))))
  expect(refreshes).toHaveLength(1)

  // Pressed again with nothing new: said as such.
  await page.goto(`/dispatch/${key}`)
  await expect(sync).toBeVisible()
  await sync.click()
  await expect(onLine(page, `Synced ${gh.owner}/${gh.repo}: nothing new`)).toBeVisible()
  await page.context().close()
})

test('a press whose reply never comes says so, never that the sync goes on, and its tickets reach the list', async ({ browser }) => {
  budget(12 * STEP_MS)
  closeEarlier()
  const key = await trackedProject('GSG')
  seed({ n: 30, kind: 'issue', title: 'An issue the first sync brings in', body: 'Thirty.', state: 'open' })
  // The page's own sync first, so the press below is the only one the server starts.
  await pressSync(key, 's0')
  const page = await dayPage(browser, { path: `/dispatch/${key}`, server: srv.started })
  const sync = page.locator('[data-dispatch-sync]')
  await expect(sync).toBeVisible()
  await expect(rowOf(page, key, 'An issue the first sync brings in')).toHaveCount(1)
  seed({ n: 31, kind: 'issue', title: 'An issue brought in after the page gave up', body: 'Thirty-one.', state: 'open' })

  // Each press's request is sent to the server and then cut on the page's side, as a dropped connection does; the server's listing is
  // held, so the sync is under way while the page is told nothing. The page's one retry is cut the same way.
  const gate = gh.hold('list')
  const sent: Promise<unknown>[] = []
  await page.route('**/api/dispatch/projects/*/sync', async (route) => {
    sent.push(route.fetch().catch(() => null))
    await route.abort('connectionreset')
  })
  await sync.click()
  await gate.reached
  await expect(onLine(page, 'The sync’s reply did not come: press Sync to see where things stand.')).toBeVisible()
  await expect(onLine(page, /failed|not changed|goes on/)).toHaveCount(0)
  gate.release()
  await Promise.all(sent)
  await expect(rowOf(page, key, 'An issue brought in after the page gave up')).toHaveCount(1)
  await expect(rowOf(page, key, 'An issue the first sync brings in')).toHaveCount(1)
  await page.context().close()
})

test('a read on opening that fails notes its image as tried: the next open asks GitHub nothing', async ({ browser }) => {
  budget(12 * STEP_MS)
  closeEarlier()
  const key = await trackedProject('GSF')
  seed({ n: 41, kind: 'issue', title: 'An issue whose read fails', body: 'Forty-one.', state: 'open', images: [{ path: 'failing.png', type: 'image/png', bytes: PNG, alt: 'A screenshot' }] })
  const synced = await pressSync(key, 's1')
  expect(synced.sync.new).toBe(1)
  const ticketKey = `${key}-1`
  const refreshPath = `/api/dispatch/tickets/${ticketKey}/external/refresh`
  const page = await dayPage(browser, { path: `/dispatch/${key}`, server: srv.started })
  await expect(rowOf(page, key, 'An issue whose read fails')).toHaveCount(1)
  const refreshes: string[] = []
  page.on('request', (r) => {
    if (r.method() === 'POST' && new URL(r.url()).pathname === refreshPath) refreshes.push(r.url())
  })
  // The first open: its image is pending and untried, so the page reads GitHub; the read fails.
  await page.route(`**${refreshPath}`, (route) =>
    route.fulfill({ status: 502, contentType: 'application/json', body: JSON.stringify({ error: { code: 'tracker_unavailable', message: 'GitHub could not be reached' } }) }),
  )
  await page.goto(`/dispatch/${key}/1`)
  await expect.poll(() => refreshes.length, { timeout: STEP_MS }).toBe(1)
  // The note is written once the read has failed: wait for it in the browser's storage.
  await expect
    .poll(() => page.evaluate(() => localStorage.getItem('conductor.dispatch.triedImages') ?? ''), { timeout: STEP_MS })
    .toContain('failing.png')
  await page.unroute(`**${refreshPath}`)
  // Opened again: the read is fresh (the sync's) and the image tried, so the page asks no refresh. The page decides once it holds both
  // the ticket and the tokens' list: wait for both answers, then for the watch that decides to have run (a frame after them).
  const ticketRead = page.waitForResponse((r) => new URL(r.url()).pathname === `/api/dispatch/tickets/${ticketKey}` && r.request().method() === 'GET')
  const tokensRead = page.waitForResponse((r) => new URL(r.url()).pathname === '/api/trackers')
  await page.reload()
  await Promise.all([ticketRead, tokensRead])
  await expect(page.locator('#ticket-github[data-ticket-github]')).toBeVisible()
  await page.evaluate(() => new Promise<void>((r) => requestAnimationFrame(() => requestAnimationFrame(() => r()))))
  expect(refreshes).toHaveLength(1)
  await page.context().close()
})

test('two tabs that open a ticket at once read it once: one refresh, one try of its failing image', async ({ browser }) => {
  budget(14 * STEP_MS)
  closeEarlier()
  const key = await trackedProject('GST')
  seed({ n: 51, kind: 'issue', title: 'An issue opened in two tabs', body: 'Fifty-one.', state: 'open', images: [{ path: 'two-tabs.png', type: 'image/png', bytes: PNG, alt: 'A screenshot', status: 500 }] })
  const synced = await pressSync(key, 's1')
  expect(synced.sync.new).toBe(1)
  const ticketKey = `${key}-1`
  const refreshPath = `/api/dispatch/tickets/${ticketKey}/external/refresh`
  const first = await dayPage(browser, { path: `/dispatch/${key}`, server: srv.started })
  await expect(rowOf(first, key, 'An issue opened in two tabs')).toHaveCount(1)
  // The second tab is the first's browser's: its storage and its Web Locks are the same.
  const second = await first.context().newPage()
  const refreshes: string[] = []
  for (const p of [first, second]) {
    p.on('request', (r) => {
      if (r.method() === 'POST' && new URL(r.url()).pathname === refreshPath) refreshes.push(p === first ? 'first' : 'second')
    })
  }
  const images = gh.count('image')
  // The first tab's refresh held on its way, its read on opening under way meanwhile.
  let release!: () => void
  const held = new Promise<void>((r) => (release = r))
  let reached!: () => void
  const atRoute = new Promise<void>((r) => (reached = r))
  await first.route(`**${refreshPath}`, async (route) => {
    reached()
    await held
    await route.continue()
  })
  await first.goto(`/dispatch/${key}/1`)
  await atRoute
  // The second tab opens the ticket and decides: once it holds the ticket and the tokens' list, a frame after both answers.
  const ticketRead = second.waitForResponse((r) => new URL(r.url()).pathname === `/api/dispatch/tickets/${ticketKey}` && r.request().method() === 'GET')
  const tokensRead = second.waitForResponse((r) => new URL(r.url()).pathname === '/api/trackers')
  await second.goto(`/dispatch/${key}/1`)
  await Promise.all([ticketRead, tokensRead])
  await expect(second.locator('#ticket-github[data-ticket-github]')).toBeVisible()
  // Its decision is made under the notes' lock, after the watch that asks it (a frame after both answers): a request of the lock
  // queued after it runs once it is made.
  await second.evaluate(() => new Promise<void>((r) => requestAnimationFrame(() => requestAnimationFrame(() => r()))))
  await second.evaluate(() => navigator.locks.request('conductor.dispatch.triedImages', () => undefined))
  expect(refreshes).toEqual(['first'])
  // The first tab's read lets go: GitHub is asked for the image once, which fails, and the image stays pending.
  release()
  await expect.poll(() => gh.count('image') - images, { timeout: STEP_MS }).toBe(1)
  // The read ended: its claim gone, its image noted as tried.
  await expect.poll(() => first.evaluate(() => localStorage.getItem('conductor.dispatch.readingImages') ?? '{}'), { timeout: STEP_MS }).toBe('{}')
  await expect
    .poll(() => first.evaluate(() => localStorage.getItem('conductor.dispatch.triedImages') ?? ''), { timeout: STEP_MS })
    .toContain('two-tabs.png')
  // Opened again in the second tab, the image tried: no refresh.
  const again = second.waitForResponse((r) => new URL(r.url()).pathname === `/api/dispatch/tickets/${ticketKey}` && r.request().method() === 'GET')
  await second.reload()
  await again
  await expect(second.locator('#ticket-github[data-ticket-github]')).toBeVisible()
  await second.evaluate(() => new Promise<void>((r) => requestAnimationFrame(() => requestAnimationFrame(() => r()))))
  await second.evaluate(() => navigator.locks.request('conductor.dispatch.triedImages', () => undefined))
  expect(refreshes).toEqual(['first'])
  expect(gh.count('image') - images).toBe(1)
  await first.context().close()
})

test('the header holds Sync at every width, with nothing sideways', async ({ browser }) => {
  budget(10 * STEP_MS)
  const key = await trackedProject('GSW')
  for (const [width, height] of [
    [2000, 810],
    [1440, 900],
    [390, 844],
  ] as const) {
    const page = await dayPage(browser, { path: `/dispatch/${key}`, server: srv.started, width, height, touch: width < 640 })
    const sync = page.locator('[data-dispatch-sync]')
    await expect(sync).toBeVisible()
    await expect(sync).toHaveAccessibleName(/^Sync with GitHub/)
    // The word beside the icon from md up, as Import's; the icon alone below.
    await expect(sync.getByText('Sync', { exact: true })).toBeVisible({ visible: width >= 768 })
    await noSideways(page, { root: page.locator('[data-project-header]') })
    await page.context().close()
  }
})
