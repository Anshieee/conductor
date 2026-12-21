import type { Page } from '@playwright/test'
import { budget, dayPage, expect, test } from './fixtures'
import { fakeGitHub, type FakeGitHub } from './fake-github'
import { freeProjectKey, makeProject, makeTicket, opOf, storedTicket } from './dispatch-helpers'
import { earlierEntry, onLine, openEarlier } from './line'
import { noSideways } from './layout'
import { ownServer, type OwnServer } from './own-server'
import { START_WAIT_MS } from './server'

// A project's sync with its GitHub repository (issue 1323, docs/plans/tracker-linking.md, "Sync"), against the e2e's fake GitHub
// (fake-github.ts) on a server of the spec's own in loopback mode: Sync shows in the project's header only where the project's tracker
// address is a GitHub repository; a project never synced here imports nothing as it opens, a press imports its open issues, and from
// then on the page's own quiet sync as it opens keeps them in step, once in ten minutes; a press imports a new issue and refreshes a
// changed one and says so; an imported ticket's images come in when it is first opened, and only then, in one tab of two that open it
// at once; a press whose reply never comes says so, and its tickets reach the list; a press belongs to its project: another project's
// Sync, on the same page after it, neither spins nor waits for it, and each answer leads with its own project's key, two projects of
// one repository too, and a project rekeyed while its press is in flight, its key given to another. A press answered project_changed
// reads the project again: its tracker address alone changed, the page shows it and sends the edits queued; another project under the
// key, at a lower revision too, the page is made again for it, the edits queued for the old one sent to neither, and the line says so
// once; a description being written stays, unsaved, until it is closed; a read of the key that fails is asked again.

/** An expect's bound and an action's (the config's expect timeout). */
const STEP_MS = 15_000
const TOKEN = 'ghp_e2eFakeToken0123456789abcdefSYNC0'
/** The token of the second fake's host. */
const TOKEN2 = 'ghp_e2eFakeToken0123456789abcdefSYNC2'
const PNG = Buffer.from('89504e470d0a1a0a0000000d49484452000000010000000108060000001f15c4890000000d49444154789c6300010000000500010d0a2db40000000049454e44ae426082', 'hex')

let srv: OwnServer
let gh: FakeGitHub
/** A second GitHub, on a host of its own, with a repository of its own. */
let gh2: FakeGitHub

test.beforeAll(async () => {
  test.setTimeout(START_WAIT_MS + 30_000)
  gh = await fakeGitHub({ owner: 'octo-sync', repo: 'gadgets' })
  gh2 = await fakeGitHub({ owner: 'octo-other', repo: 'gizmos' })
  srv = await ownServer('tracker-sync', { env: { CONDUCTOR_TRACKER_LOOPBACK: '1' } })
  await srv.api.ok('POST', '/api/trackers/github', { host: gh.host, token: TOKEN })
  await srv.api.ok('POST', '/api/trackers/github', { host: gh2.host, token: TOKEN2 })
})

test.afterAll(async () => {
  await gh?.stop()
  await gh2?.stop()
  await srv?.stop()
})

/** A fake's repository's issues list, the address a person copies from GitHub. */
const issuesURL = (fake: FakeGitHub = gh) => `http://${fake.host}/${fake.owner}/${fake.repo}/issues`
/** A fake's repository as the line names it. */
const repoOf = (fake: FakeGitHub = gh) => `${fake.owner}/${fake.repo}`

/** A project tracked in a fake's repository (the first fake's unless said). */
async function trackedProject(base: string, fake: FakeGitHub = gh): Promise<string> {
  const key = await freeProjectKey(srv.api, base)
  await srv.api.ok('POST', '/api/dispatch/projects', { opId: opOf(key, 'p'), key, name: `E2E project ${key}`, tracker: 'external', trackerUrl: issuesURL(fake) })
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

/** The issues this spec opened on each fake, which outlives a test (`--repeat-each` runs each test again on the same fake). */
const seeded = new Map<FakeGitHub, Set<number>>()
/** Puts the item on a fake (the first unless said), noted so the next test can close it. */
function seed(item: Parameters<FakeGitHub['set']>[0], fake: FakeGitHub = gh): void {
  seeded.set(fake, (seeded.get(fake) ?? new Set()).add(item.n))
  fake.set(item)
}
/** Closes every issue an earlier test opened, so a new project's sync brings in only what its own test opens. */
function closeEarlier(): void {
  for (const [fake, ns] of seeded) {
    for (const n of ns) {
      const it = fake.item(n)
      if (it && it.state !== 'closed') fake.set({ ...it, state: 'closed', updatedAt: undefined })
    }
  }
}

/** Another project's page in the app, by its router (no load: Nuxt makes the page for that project), once it shows the project named. */
async function showProject(page: Page, key: string, name = `E2E project ${key}`): Promise<void> {
  await page.evaluate((u) => void (document.querySelector('#__nuxt') as unknown as { __vue_app__: { config: { globalProperties: { $router: { push: (u: string) => Promise<unknown> } } } } }).__vue_app__.config.globalProperties.$router.push(u), `/dispatch/${key}`)
  await expect(page.locator('[data-project-key]')).toHaveText(key)
  await expect(page.locator('[data-project-name]')).toHaveText(name)
}

/**
 * The project's presses of Sync held in the page, each at a gate of its own, before they reach the server; the page's quiet syncs go
 * through. Held here and not at the fake's listing: the adapter gives each request to GitHub 15 s (github.RequestTimeout), a bound
 * the steps a press is held across can pass on a loaded machine, and the press would then end on its own.
 */
async function holdPresses(page: Page, key: string): Promise<{ reached: Promise<void>; release(): void }> {
  let release!: () => void
  let arrive!: () => void
  const open = new Promise<void>((r) => (release = r))
  const reached = new Promise<void>((r) => (arrive = r))
  await page.route(`**/api/dispatch/projects/${key}/sync`, async (route) => {
    if ((route.request().postDataJSON() as { quiet?: boolean }).quiet === true) return route.fallback()
    arrive()
    await open
    await route.fallback().catch(() => {})
  })
  return { reached, release: () => release() }
}

/** The project's press of Sync answered: the page's own POST of its sync, not a quiet one. */
function pressAnswered(page: Page, key: string) {
  return page.waitForResponse((r) => new URL(r.url()).pathname === `/api/dispatch/projects/${key}/sync` && (r.request().postDataJSON() as { quiet?: boolean }).quiet !== true)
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
  await expect(onLine(page, `${key}: `)).toHaveCount(0)
  // Its empty list offers Sync first (the header's action), then Import; New ticket stays in the header.
  await expect(offered).toHaveCount(2)
  await expect(offered.nth(0)).toContainText('Sync with GitHub')
  await expect(offered.nth(1)).toContainText('Import from GitHub')

  // A press of the empty list's Sync brings in the two open issues, oldest first, and says so.
  await offered.first().click()
  await expect(onLine(page, `${key}: synced from ${repoOf()}: 2 new`)).toBeVisible()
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
  await expect(onLine(page, `${key}: synced from ${repoOf()}: 1 new, 1 refreshed`)).toBeVisible()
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
  // Its read was fresh (the sync's): the image pending, never tried, is what the server read it for.
  expect(refreshes).toHaveLength(1)
  // Opened again: nothing is pending and the read is fresh, so the server reads nothing and says so; GitHub is asked nothing.
  const asked = gh.requests().length
  const answered = page.waitForResponse((r) => r.request().method() === 'POST' && new URL(r.url()).pathname === `/api/dispatch/tickets/${freshKey}/external/refresh`)
  await page.reload()
  expect(await (await answered).json()).toMatchObject({ skipped: true })
  await expect(panel.locator('[data-github-images] img')).toHaveCount(1)
  expect(gh.requests().length).toBe(asked)

  // Pressed again with nothing new: said as such.
  await page.goto(`/dispatch/${key}`)
  await expect(sync).toBeVisible()
  await sync.click()
  await expect(onLine(page, `${key}: synced from ${repoOf()}: nothing new`)).toBeVisible()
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
  await expect(onLine(page, `${key}: the reply of the sync from ${repoOf()} did not come: press Sync to see where things stand.`)).toBeVisible()
  await expect(onLine(page, /failed|not changed|goes on/)).toHaveCount(0)
  gate.release()
  await Promise.all(sent)
  await expect(rowOf(page, key, 'An issue brought in after the page gave up')).toHaveCount(1)
  await expect(rowOf(page, key, 'An issue the first sync brings in')).toHaveCount(1)
  await page.context().close()
})

test('a read on opening that fails is the server’s to remember: the next open asks GitHub nothing', async ({ browser }) => {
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
  const answer = () => page.waitForResponse((r) => r.request().method() === 'POST' && new URL(r.url()).pathname === refreshPath)
  // The first open: its image is pending and never tried, so the server reads GitHub, which refuses the token; the panel says so.
  gh.refuse(TOKEN)
  try {
    const first = answer()
    await page.goto(`/dispatch/${key}/1`)
    expect((await first).status()).not.toBe(200)
    await expect(page.locator('#ticket-github [data-github-failure]')).toContainText('GitHub refused the token')
  } finally {
    gh.allow(TOKEN)
  }
  // Opened again: the server admitted that read moments ago, so it reads nothing and says so; GitHub is asked nothing.
  const asked = gh.requests().length
  const again = answer()
  await page.reload()
  expect(await (await again).json()).toMatchObject({ skipped: true })
  await expect(page.locator('#ticket-github [data-github-failure]')).toHaveCount(0)
  expect(gh.requests().length).toBe(asked)
  await page.context().close()
})

test('two tabs that open a ticket at once read it once: one read, one try of its failing image', async ({ browser }) => {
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
  const second = await first.context().newPage()
  const answer = (p: typeof first) => p.waitForResponse((r) => r.request().method() === 'POST' && new URL(r.url()).pathname === refreshPath)
  const reads = gh.count('read')
  const images = gh.count('image')
  // Each tab's refresh held in the page until both tabs have opened the ticket and asked for it: nothing is held at GitHub, whose
  // requests the adapter bounds (github.RequestTimeout), while a page loads. The order of the server's lock is the Go test's.
  const heldFirst = await holdRefresh(first, refreshPath)
  const heldSecond = await holdRefresh(second, refreshPath)
  try {
    const firstAnswer = answer(first)
    const secondAnswer = answer(second)
    await first.goto(`/dispatch/${key}/1`)
    await second.goto(`/dispatch/${key}/1`)
    await Promise.all([heldFirst.reached, heldSecond.reached])
    // The first tab's read lets go: GitHub is asked for the issue and its image once.
    heldFirst.release()
    const firstDone = await firstAnswer
    expect(firstDone.status()).toBe(200)
    expect((await firstDone.json()).skipped).toBeUndefined()
    // The second tab's, once the first has answered: the read is fresh, so it reads nothing.
    heldSecond.release()
    expect(await (await secondAnswer).json()).toMatchObject({ skipped: true })
    expect(gh.count('read') - reads).toBe(1)
    await expect.poll(() => gh.count('image') - images, { timeout: STEP_MS }).toBe(1)
    // Opened again in the second tab, the image tried within the day: nothing read.
    const again = answer(second)
    await second.reload()
    expect(await (await again).json()).toMatchObject({ skipped: true })
    expect(gh.count('read') - reads).toBe(1)
    expect(gh.count('image') - images).toBe(1)
  } finally {
    heldFirst.release()
    heldSecond.release()
    await first.context().close()
  }
})

/** A page's refreshes of a ticket's GitHub item (POST `path`) held in the page until released; `reached` once the first is asked. */
async function holdRefresh(page: Page, path: string): Promise<{ reached: Promise<void>; release(): void }> {
  let release!: () => void
  let arrive!: () => void
  const open = new Promise<void>((r) => (release = r))
  const reached = new Promise<void>((r) => (arrive = r))
  await page.route(
    (u) => u.pathname === path,
    async (route) => {
      if (route.request().method() !== 'POST') return route.fallback()
      arrive()
      await open
      await route.fallback().catch(() => {})
    },
  )
  return { reached, release: () => release() }
}

/** An issue number no earlier test, nor an earlier run of this one, has used on either fake: a new issue is new to every project. */
let nextIssue = 600

test('a press of Sync belongs to its project: another project’s Sync neither spins nor waits for it, and each answer names its own key', async ({ browser }) => {
  budget(24 * STEP_MS)
  closeEarlier()
  const a = await trackedProject('GSK')
  const b = await trackedProject('GSL', gh2)
  // Each synced once through the API, so the page's own sync as it opens is skipped (within ten minutes of a sync's start) and the
  // presses below are the only listings of either repository.
  await pressSync(a, 's0')
  await pressSync(b, 's0')
  const titleA = 'An issue of the first repository'
  const titleB = 'An issue of the second repository'
  seed({ n: nextIssue++, kind: 'issue', title: titleA, body: 'A.', state: 'open' })
  seed({ n: nextIssue++, kind: 'issue', title: titleB, body: 'B.', state: 'open' }, gh2)
  const page = await dayPage(browser, { path: `/dispatch/${a}`, server: srv.started })
  // Each project's press held at a gate of its own.
  const heldA = await holdPresses(page, a)
  const heldB = await holdPresses(page, b)
  try {
    const sync = page.locator('[data-dispatch-sync]')
    const spinning = sync.locator('.animate-spin')
    const emptySync = page.locator('[data-list-empty] [data-page-action]').first()
    await expect(page.locator('[data-project-name]')).toHaveText(`E2E project ${a}`)
    await expect(page.locator('[data-list-total]')).toBeVisible()
    await expect(sync).toBeEnabled()
    // The list's reads, by the project each asks for, as the page sends them.
    const reads: string[] = []
    page.on('request', (r) => {
      const u = new URL(r.url())
      if (r.method() === 'GET' && u.pathname === '/api/dispatch/tickets') reads.push(u.searchParams.get('project') ?? '')
    })

    // A's press, held: A's Sync spins.
    const answeredA = pressAnswered(page, a)
    await sync.click()
    await heldA.reached
    await expect(spinning).toHaveCount(1)
    await expect(sync).toBeDisabled()

    // B, on the same page: its Sync in the header, the empty list's and the palette's row are B's, neither spinning nor disabled.
    await showProject(page, b)
    await expect(sync).toBeEnabled()
    await expect(spinning).toHaveCount(0)
    await expect(emptySync).toContainText('Sync with GitHub')
    await expect(emptySync).toBeEnabled()
    await expect(emptySync.locator('.animate-spin')).toHaveCount(0)
    await page.keyboard.press('Control+k')
    const palette = page.locator('[data-palette]')
    await palette.locator('input[data-palette-input]').fill('Sync with GitHub')
    const row = palette.locator('[data-palette-row="page:sync"]')
    await expect(row).toBeVisible()
    await expect(row).not.toHaveAttribute('aria-disabled', 'true')
    await page.keyboard.press('Escape')
    await expect(palette).toBeHidden()
    // B's press is sent, while A's is in flight; it is held too.
    const answeredB = pressAnswered(page, b)
    await sync.click()
    await heldB.reached
    await expect(spinning).toHaveCount(1)

    // Back to A: its press is still in flight, and its Sync spins.
    await showProject(page, a)
    await expect(spinning).toHaveCount(1)
    await expect(sync).toBeDisabled()

    // B's answer, while A is shown: said with B's key and repository; A's Sync still spins, and no list is read for it.
    const before = reads.length
    heldB.release()
    await answeredB
    await openEarlier(page)
    await expect(earlierEntry(page, `${b}: synced from ${repoOf(gh2)}: 1 new`)).toHaveCount(1)
    await page.keyboard.press('Escape')
    await expect(page.locator('[data-line-panel]')).toHaveCount(0)
    await expect(spinning).toHaveCount(1)
    // The page has handled B's answer (its line is said): a request the page sends after it is reported after any list read it asked.
    const barrier = page.waitForRequest((r) => new URL(r.url()).pathname === '/api/health')
    await page.evaluate(() => void fetch('/api/health').catch(() => {}))
    await barrier
    expect(reads.slice(before)).toEqual([])

    // A's answer, with A shown: said with A's key, and A's list read again, its new ticket in it.
    heldA.release()
    await answeredA
    await expect(spinning).toHaveCount(0)
    await expect(sync).toBeEnabled()
    await openEarlier(page)
    await expect(earlierEntry(page, `${a}: synced from ${repoOf()}: 1 new`)).toHaveCount(1)
    await expect(earlierEntry(page, `${b}: synced from ${repoOf(gh2)}: 1 new`)).toHaveCount(1)
    await page.keyboard.press('Escape')
    await expect.poll(() => reads.slice(before)).toContain(a)
    expect(reads.slice(before)).not.toContain(b)
    await expect(rowOf(page, a, titleA)).toHaveCount(1)
    await expect(rowOf(page, a, titleB)).toHaveCount(0)
    // B shown again: its own ticket, read as it is shown.
    await showProject(page, b)
    await expect(rowOf(page, b, titleB)).toHaveCount(1)
  } finally {
    heldA.release()
    heldB.release()
    await page.context().close()
  }
})

test('two projects of one repository: each press’s answer is a line of its own, naming its project’s key', async ({ browser }) => {
  budget(12 * STEP_MS)
  closeEarlier()
  const p = await trackedProject('GSM')
  const q = await trackedProject('GSQ')
  await pressSync(p, 's0')
  await pressSync(q, 's0')
  const page = await dayPage(browser, { path: `/dispatch/${p}`, server: srv.started })
  const sync = page.locator('[data-dispatch-sync]')
  await expect(page.locator('[data-project-name]')).toHaveText(`E2E project ${p}`)
  await expect(sync).toBeEnabled()
  const answeredP = pressAnswered(page, p)
  await sync.click()
  await answeredP
  await expect(sync).toBeEnabled()
  await showProject(page, q)
  await expect(sync).toBeEnabled()
  const answeredQ = pressAnswered(page, q)
  await sync.click()
  await answeredQ
  // The two answers say the same of one repository; each names its own project, so the line keeps them as two.
  await openEarlier(page)
  await expect(earlierEntry(page, `${p}: synced from ${repoOf()}: nothing new`)).toHaveCount(1)
  await expect(earlierEntry(page, `${q}: synced from ${repoOf()}: nothing new`)).toHaveCount(1)
  await expect(earlierEntry(page, ': synced from ')).toHaveCount(2)
  await page.keyboard.press('Escape')
  await page.context().close()
})

test('a press’s project rekeyed while it is in flight, and its key given to another: the press ends as its own project’s', async ({ browser }) => {
  budget(12 * STEP_MS)
  closeEarlier()
  const a = await trackedProject('GSR')
  const c = await trackedProject('GSS')
  await pressSync(a, 's0')
  await pressSync(c, 's0')
  const page = await dayPage(browser, { path: `/dispatch/${a}`, server: srv.started })
  const held = await holdPresses(page, a)
  try {
    const sync = page.locator('[data-dispatch-sync]')
    const spinning = sync.locator('.animate-spin')
    await expect(page.locator('[data-project-name]')).toHaveText(`E2E project ${a}`)
    await expect(sync).toBeEnabled()
    // The press of the project A names, held in the page.
    const answered = pressAnswered(page, a)
    await sync.click()
    await held.reached
    await expect(spinning).toHaveCount(1)
    // Elsewhere, the project takes another key, and the other project takes its key: the page, at the same address, now shows the
    // other project, whose Sync is not the press's and neither spins nor waits for it.
    const moved = await freeProjectKey(srv.api, 'GST')
    await srv.api.ok('POST', `/api/dispatch/projects/${a}/rekey`, { opId: opOf(a, 'rk1'), key: moved })
    await srv.api.ok('POST', `/api/dispatch/projects/${c}/rekey`, { opId: opOf(c, 'rk2'), key: a })
    await expect(page.locator('[data-project-name]')).toHaveText(`E2E project ${c}`)
    await expect(spinning).toHaveCount(0)
    await expect(sync).toBeEnabled()
    // The press's answer: its project is not the one its key names now, so it stopped before it named a repository. Said with the key
    // the press was made for, and it ends the press of its own project, not of the one shown. The page reads the key again and finds
    // the other project there: it says the project was replaced, and is made again for it.
    held.release()
    await answered
    await expect(onLine(page, `${a}: replaced by another project`)).toBeVisible()
    await openEarlier(page)
    await expect(earlierEntry(page, `${a}: sync stopped`)).toHaveCount(1)
    await page.keyboard.press('Escape')
    await expect(page.locator('[data-line-panel]')).toHaveCount(0)
    await expect(page.locator('[data-project-name]')).toHaveText(`E2E project ${c}`)
    await expect(sync).toBeEnabled()
    // The press's project, under its new key: no press in flight, its Sync neither spins nor is held.
    await showProject(page, moved, `E2E project ${a}`)
    await expect(sync).toBeEnabled()
    await expect(spinning).toHaveCount(0)
  } finally {
    held.release()
    await page.context().close()
  }
})

/** A project as the API reads it by its key now. */
async function projectOf(key: string): Promise<{ id: string; rev: number; name: string; description: string; trackerUrl: string }> {
  return (await srv.api.ok<{ project: { id: string; rev: number; name: string; description: string; trackerUrl: string } }>('GET', `/api/dispatch/projects/${key}`)).project
}

const OLD_FIRST = 'A ticket of the old project, the first'
const OLD_SECOND = 'A ticket of the old project, the second'
const NEW_FIRST = 'A ticket of the new project, the first'
const NEW_SECOND = 'A ticket of the new project, the second'

/**
 * Two projects tracked in the first fake, each with two tickets of its own and synced once (so a page's own sync as it opens is
 * skipped): the first, to be shown, at a revision well above the second's, whose read the page's gate would drop as older.
 */
async function twoProjects(baseA: string, baseC: string): Promise<{ a: string; c: string; oldId: string; newId: string }> {
  const a = await trackedProject(baseA)
  const c = await trackedProject(baseC)
  await makeTicket(srv.api, a, '1', { title: OLD_FIRST })
  await makeTicket(srv.api, a, '2', { title: OLD_SECOND })
  await makeTicket(srv.api, c, '1', { title: NEW_FIRST })
  await makeTicket(srv.api, c, '2', { title: NEW_SECOND })
  for (let i = 1; i <= 4; i++) await srv.api.ok('POST', `/api/dispatch/projects/${a}/edit`, { opId: opOf(a, `d${i}`), description: `The old project, as written ${i} times.` })
  await pressSync(a, 's0')
  await pressSync(c, 's0')
  return { a, c, oldId: (await projectOf(a)).id, newId: (await projectOf(c)).id }
}

/**
 * Elsewhere, the shown project `a` takes another key and `c` takes its key: two rekeys, with the page's reads of the project by that key
 * held in the page from before the first until after the second, so that none of them reads the key while it names no project (no 404
 * between them, which would make the page's gate forget the revision it showed). The key `a` moved to is returned.
 */
async function replaceUnread(page: Page, a: string, c: string): Promise<string> {
  let open!: () => void
  const gate = new Promise<void>((r) => (open = r))
  await page.route(
    (u) => u.pathname === `/api/dispatch/projects/${a}`,
    async (route) => {
      if (route.request().method() === 'GET') await gate
      await route.fallback().catch(() => {})
    },
  )
  try {
    const moved = await freeProjectKey(srv.api, 'GRM')
    await srv.api.ok('POST', `/api/dispatch/projects/${a}/rekey`, { opId: opOf(a, 'rk1'), key: moved })
    await srv.api.ok('POST', `/api/dispatch/projects/${c}/rekey`, { opId: opOf(c, 'rk2'), key: a })
    return moved
  } finally {
    open()
  }
}

/**
 * The page's reads of the project's list by its key held in the page until released, so that the page shown keeps the old project's
 * tickets: only the edits' own rules, never a read that changed what the keys name, keep them from the new project.
 */
async function holdLists(page: Page, key: string): Promise<{ release(): void }> {
  let release!: () => void
  const open = new Promise<void>((r) => (release = r))
  await page.route(
    (u) => u.pathname === '/api/dispatch/tickets' && u.searchParams.get('project') === key,
    async (route) => {
      await open
      await route.fallback().catch(() => {})
    },
  )
  return { release: () => release() }
}

/** How many tickets the project of the key holds, as the API lists them. */
async function ticketsOf(key: string): Promise<number> {
  return (await srv.api.ok<{ total: number }>('GET', `/api/dispatch/tickets?project=${key}`)).total
}

/**
 * The page's edits of tickets, each noted by its path as the page sends it; the first sent on to the server and committed there, its
 * reply held in the page until released (`delivered` once the page has it); those after it go through.
 */
async function holdFirstEdit(page: Page): Promise<{ paths: string[]; committed: Promise<void>; delivered: Promise<void>; release(): void }> {
  const paths: string[] = []
  let release!: () => void
  let commit!: () => void
  let deliver!: () => void
  const open = new Promise<void>((r) => (release = r))
  const committed = new Promise<void>((r) => (commit = r))
  const delivered = new Promise<void>((r) => (deliver = r))
  await page.route(
    (u) => /^\/api\/dispatch\/tickets\/[^/]+\/edit$/.test(u.pathname),
    async (route) => {
      paths.push(new URL(route.request().url()).pathname)
      if (paths.length > 1) return route.fallback()
      const res = await route.fetch()
      commit()
      await open
      await route.fulfill({ response: res }).catch(() => {})
      deliver()
    },
  )
  return { paths, committed, delivered, release: () => release() }
}

/**
 * The page has run what the reply of `path` set going: its response read whole by the page (its resource timing entry, ended), and then
 * two frames drawn, every task and promise queued before them run. The page's resource timings are cleared, and their buffer widened,
 * before the request (`watchResources`), so that a day's page does not fill it first.
 */
async function handled(page: Page, path: string): Promise<void> {
  await page.waitForFunction((p) => performance.getEntriesByType('resource').some((e) => new URL(e.name).pathname === p && (e as PerformanceResourceTiming).responseEnd > 0), path, { timeout: STEP_MS })
  await page.evaluate(() => new Promise<void>((r) => requestAnimationFrame(() => requestAnimationFrame(() => r()))))
}
async function watchResources(page: Page): Promise<void> {
  await page.evaluate(() => {
    performance.clearResourceTimings()
    performance.setResourceTimingBufferSize(10_000)
  })
}

/** The board's card of the ticket, and the card in a column. */
function boardOf(page: Page) {
  const board = page.locator('[data-board]')
  return {
    card: (k: string) => board.locator(`[data-card="${k}"]`),
    inColumn: (column: string, k: string) => board.locator(`[data-column="${column}"] [data-card="${k}"]`),
  }
}

/** Moves the card a column right by → on it, focused: the page shows it there at once, and sends or queues its edit. */
async function moveRight(page: Page, key: string, to: string): Promise<void> {
  const { card, inColumn } = boardOf(page)
  await card(key).focus()
  await page.keyboard.press('ArrowRight')
  await expect(inColumn(to, key)).toBeVisible()
}

test('a press’s project replaced under its key by one at a lower revision: the page is made again for the new one, and the moves queued reach no ticket', async ({ browser }) => {
  budget(24 * STEP_MS)
  closeEarlier()
  const { a, c, newId } = await twoProjects('GRA', 'GRC')
  const shownRev = (await projectOf(a)).rev
  const page = await dayPage(browser, { path: `/dispatch/${a}?view=board`, server: srv.started })
  const held = await holdPresses(page, a)
  const edits = await holdFirstEdit(page)
  try {
    const sync = page.locator('[data-dispatch-sync]')
    const { inColumn } = boardOf(page)
    await expect(page.locator('[data-project-name]')).toHaveText(`E2E project ${a}`)
    await expect(inColumn('backlog', `${a}-1`)).toContainText(OLD_FIRST)
    await expect(inColumn('backlog', `${a}-2`)).toContainText(OLD_SECOND)
    await expect(sync).toBeEnabled()
    // A press, held in the page.
    const answered = pressAnswered(page, a)
    await sync.click()
    await held.reached
    // A move sent and committed, its reply held; two more queued behind it, one of each ticket.
    await watchResources(page)
    await moveRight(page, `${a}-1`, 'ready')
    await edits.committed
    await moveRight(page, `${a}-2`, 'ready')
    await moveRight(page, `${a}-1`, 'in_progress')
    // The project takes another key, and the other one takes its key at a lower revision than the page shows; the page's list keeps the
    // old project's tickets until the answer.
    const lists = await holdLists(page, a)
    const moved = await replaceUnread(page, a, c)
    expect((await projectOf(a)).rev).toBeLessThan(shownRev)
    // The press answers project_changed: the page reads the key afresh, finds another project there, says so once with the edits not
    // sent, and is made again for the key: the new project and its tickets.
    held.release()
    await answered
    await expect(onLine(page, `${a}: replaced by another project`)).toContainText('2 edits were not sent.')
    lists.release()
    await expect(page.locator('[data-project-name]')).toHaveText(`E2E project ${c}`)
    await expect(inColumn('backlog', `${a}-1`)).toContainText(NEW_FIRST)
    await expect(inColumn('backlog', `${a}-2`)).toContainText(NEW_SECOND)
    // The move held lets go: the moves queued behind it are sent to neither project.
    edits.release()
    await edits.delivered
    await handled(page, `/api/dispatch/tickets/${a}-1/edit`)
    expect(edits.paths).toEqual([`/api/dispatch/tickets/${a}-1/edit`])
    expect((await storedTicket(srv.api, `${moved}-1`)).status).toBe('ready')
    expect((await storedTicket(srv.api, `${moved}-2`)).status).toBe('backlog')
    expect((await storedTicket(srv.api, `${a}-1`)).status).toBe('backlog')
    expect((await storedTicket(srv.api, `${a}-2`)).status).toBe('backlog')
    await openEarlier(page)
    await expect(earlierEntry(page, `${a}: replaced by another project`)).toHaveCount(1)
    await page.keyboard.press('Escape')
    await expect(page.locator('[data-line-panel]')).toHaveCount(0)
    // The next press names the new project.
    await expect(sync).toBeEnabled()
    const asked = page.waitForRequest((r) => new URL(r.url()).pathname === `/api/dispatch/projects/${a}/sync` && (r.postDataJSON() as { quiet?: boolean }).quiet !== true)
    const again = pressAnswered(page, a)
    await sync.click()
    expect((await asked).postDataJSON()).toMatchObject({ projectId: newId })
    await again
    await expect(onLine(page, `${a}: synced from ${repoOf()}`)).toBeVisible()
  } finally {
    held.release()
    edits.release()
    await page.context().close()
  }
})

test('a press answered project_changed for a tracker address changed alone: the page shows the address, and the moves queued are made', async ({ browser }) => {
  budget(16 * STEP_MS)
  closeEarlier()
  const key = await trackedProject('GAD')
  await makeTicket(srv.api, key, '1', { title: 'A ticket moved twice' })
  await makeTicket(srv.api, key, '2', { title: 'A ticket moved once' })
  await pressSync(key, 's0')
  const id = (await projectOf(key)).id
  const page = await dayPage(browser, { path: `/dispatch/${key}?view=board`, server: srv.started })
  const held = await holdPresses(page, key)
  const edits = await holdFirstEdit(page)
  try {
    const sync = page.locator('[data-dispatch-sync]')
    const { inColumn } = boardOf(page)
    await expect(page.locator('[data-project-tracker-url]')).toHaveText(issuesURL())
    await expect(inColumn('backlog', `${key}-2`)).toBeVisible()
    await expect(sync).toBeEnabled()
    const answered = pressAnswered(page, key)
    await sync.click()
    await held.reached
    await moveRight(page, `${key}-1`, 'ready')
    await edits.committed
    await moveRight(page, `${key}-2`, 'ready')
    await moveRight(page, `${key}-1`, 'in_progress')
    // Elsewhere, the project's tracker address changes, and nothing else: the press answers project_changed.
    await srv.api.ok('POST', `/api/dispatch/projects/${key}/edit`, { opId: opOf(key, 'url'), trackerUrl: issuesURL(gh2) })
    held.release()
    const r = (await (await answered).json()) as { sync: { stopped?: string } }
    expect(r.sync.stopped).toBe('project_changed')
    // The same project: shown with its new address, never said to be replaced, and the moves queued go once the first has answered.
    await expect(page.locator('[data-project-tracker-url]')).toHaveText(issuesURL(gh2))
    edits.release()
    await expect.poll(async () => (await storedTicket(srv.api, `${key}-1`)).status, { timeout: STEP_MS }).toBe('in_progress')
    await expect.poll(async () => (await storedTicket(srv.api, `${key}-2`)).status, { timeout: STEP_MS }).toBe('ready')
    expect(edits.paths).toEqual([`/api/dispatch/tickets/${key}-1/edit`, `/api/dispatch/tickets/${key}-2/edit`, `/api/dispatch/tickets/${key}-1/edit`])
    await expect(inColumn('in_progress', `${key}-1`)).toBeVisible()
    await expect(inColumn('ready', `${key}-2`)).toBeVisible()
    expect((await projectOf(key)).id).toBe(id)
    await openEarlier(page)
    await expect(earlierEntry(page, 'replaced by another project')).toHaveCount(0)
    await page.keyboard.press('Escape')
  } finally {
    held.release()
    edits.release()
    await page.context().close()
  }
})

test('a press’s project replaced while its description and a new ticket are being written: said, the text kept and not saved, the page made again once both are closed', async ({ browser }) => {
  budget(24 * STEP_MS)
  closeEarlier()
  const { a, c } = await twoProjects('GDA', 'GDC')
  const page = await dayPage(browser, { path: `/dispatch/${a}?view=board`, server: srv.started })
  const held = await holdPresses(page, a)
  const edits = await holdFirstEdit(page)
  try {
    const sync = page.locator('[data-dispatch-sync]')
    const { inColumn } = boardOf(page)
    await expect(page.locator('[data-project-name]')).toHaveText(`E2E project ${a}`)
    await expect(inColumn('backlog', `${a}-2`)).toContainText(OLD_SECOND)
    await expect(sync).toBeEnabled()
    const answered = pressAnswered(page, a)
    await sync.click()
    await held.reached
    // A move sent and committed, its reply held, and one queued behind it.
    await moveRight(page, `${a}-1`, 'ready')
    await edits.committed
    await moveRight(page, `${a}-2`, 'ready')
    // The description opened in its editor and written in; then a new ticket's dialog, written in too.
    const field = page.locator('[data-ticket-markdown="project-description"]')
    if ((await page.locator('[data-project-about]').count()) === 0) await page.locator('[data-project-about-toggle]').click()
    await field.locator('[data-markdown-edit]').click()
    const area = field.locator('textarea[data-markdown-input], [data-markdown-input] textarea').first()
    const draft = 'A draft of the description that is not to be lost.'
    await area.fill(draft)
    await expect(area).toHaveValue(draft)
    await page.locator('[data-new-ticket-open]').click()
    const dialog = page.locator('[data-new-ticket]')
    const title = dialog.locator('[data-new-ticket-title]')
    await title.fill('A ticket written as the key changed hands')
    await expect(title).toHaveValue('A ticket written as the key changed hands')
    const before = { old: (await projectOf(a)).description, other: (await projectOf(c)).description, tickets: await ticketsOf(c) }
    const lists = await holdLists(page, a)
    const moved = await replaceUnread(page, a, c)
    // The answer: the line, at the dialog's foot, says the project was replaced and that the text stays; the page is not made again.
    held.release()
    await answered
    const said = onLine(page, `${a}: replaced by another project`)
    await expect(said).toContainText('1 edit was not sent.')
    await expect(said).toContainText('What you are writing stays until you close it, and cannot be saved.')
    lists.release()
    await expect(title).toHaveValue('A ticket written as the key changed hands')
    // The move held lets go: the move queued behind it ends unsent, its card back where it was.
    edits.release()
    await expect(inColumn('backlog', `${a}-2`)).toBeVisible()
    expect(edits.paths).toEqual([`/api/dispatch/tickets/${a}-1/edit`])
    // The new ticket: refused in the dialog, made in neither project. Closed, the page waits for the description still open.
    await page.locator('[data-new-ticket-submit]').click()
    await expect(page.locator('[data-new-ticket-error]')).toContainText(`${a} now names another project`)
    expect(await ticketsOf(a)).toBe(before.tickets)
    expect(await ticketsOf(moved)).toBe(2)
    await page.getByRole('dialog').filter({ has: dialog }).getByRole('button', { name: 'Cancel' }).click()
    await expect(dialog).toHaveCount(0)
    await expect(area).toHaveValue(draft)
    await expect(page.locator('[data-project-name]')).toHaveText(`E2E project ${a}`)
    // The description's Save: refused, nothing saved to either project, the text still there.
    await field.locator('[data-markdown-save]').click()
    await expect(onLine(page, `${a}: not saved`)).toContainText(`${a} now names another project`)
    await expect(area).toHaveValue(draft)
    expect((await projectOf(moved)).description).toBe(before.old)
    expect((await projectOf(a)).description).toBe(before.other)
    // Closed: the page is made again for the key, and shows the project that holds it now.
    await field.getByRole('button', { name: 'Cancel' }).click()
    await expect(page.locator('[data-project-name]')).toHaveText(`E2E project ${c}`)
    await expect(inColumn('backlog', `${a}-1`)).toContainText(NEW_FIRST)
    await expect(inColumn('backlog', `${a}-2`)).toContainText(NEW_SECOND)
    await openEarlier(page)
    await expect(earlierEntry(page, `${a}: replaced by another project`)).toHaveCount(1)
    await page.keyboard.press('Escape')
  } finally {
    held.release()
    edits.release()
    await page.context().close()
  }
})

test('moves queued while the page’s list comes to hold another project’s tickets under the same keys: not sent, and said', async ({ browser }) => {
  budget(16 * STEP_MS)
  closeEarlier()
  const { a, c } = await twoProjects('GEA', 'GEC')
  const page = await dayPage(browser, { path: `/dispatch/${a}?view=board`, server: srv.started })
  const edits = await holdFirstEdit(page)
  try {
    const { inColumn } = boardOf(page)
    await expect(inColumn('backlog', `${a}-2`)).toContainText(OLD_SECOND)
    await moveRight(page, `${a}-1`, 'ready')
    await edits.committed
    await moveRight(page, `${a}-2`, 'ready')
    // The rekeys: the page's own reads after them list the new project's tickets under the keys (its gate keeps the old project, at a
    // higher revision, and no press tells it otherwise).
    await replaceUnread(page, a, c)
    await expect(page.locator('[data-board]').getByText(NEW_SECOND)).toBeVisible()
    await expect(page.locator('[data-project-name]')).toHaveText(`E2E project ${a}`)
    // The move held lets go: the one queued was asked for the old project's ticket, which the key no longer names, so it is not sent.
    edits.release()
    await expect(onLine(page, `${a}-2: not changed`)).toContainText('The key names another ticket now.')
    expect(edits.paths).toEqual([`/api/dispatch/tickets/${a}-1/edit`])
    expect((await storedTicket(srv.api, `${a}-2`)).status).toBe('backlog')
    await expect(inColumn('backlog', `${a}-2`)).toContainText(NEW_SECOND)
  } finally {
    edits.release()
    await page.context().close()
  }
})

test('a press’s project replaced, its first read of the key failing: the read is asked again, and the page is made again for the new one', async ({ browser }) => {
  budget(16 * STEP_MS)
  closeEarlier()
  const { a, c } = await twoProjects('GFA', 'GFC')
  const page = await dayPage(browser, { path: `/dispatch/${a}?view=board`, server: srv.started })
  const held = await holdPresses(page, a)
  try {
    const sync = page.locator('[data-dispatch-sync]')
    const { inColumn } = boardOf(page)
    await expect(page.locator('[data-project-name]')).toHaveText(`E2E project ${a}`)
    await expect(sync).toBeEnabled()
    const answered = pressAnswered(page, a)
    await sync.click()
    await held.reached
    await replaceUnread(page, a, c)
    // The page's own reads after the rekeys have shown the new project's tickets (its gate keeps the old project, at a higher revision).
    await expect(inColumn('backlog', `${a}-1`)).toContainText(NEW_FIRST)
    await expect(page.locator('[data-project-name]')).toHaveText(`E2E project ${a}`)
    // Every read of the project by the key fails, from before the answer until a request the page sends after the answer's line is
    // seen: the read the answer asks for is among them.
    let failing = true
    const failed: string[] = []
    await page.route(
      (u) => u.pathname === `/api/dispatch/projects/${a}` || (u.pathname === '/api/health' && u.searchParams.has('barrier')),
      async (route) => {
        if (new URL(route.request().url()).pathname === '/api/health') {
          failing = false
          return route.fallback()
        }
        if (failing && route.request().method() === 'GET') {
          failed.push(route.request().url())
          return route.abort('failed')
        }
        return route.fallback()
      },
    )
    held.release()
    await answered
    await expect(onLine(page, `${a}: sync stopped`)).toBeVisible()
    await page.evaluate(() => fetch('/api/health?barrier=1').then(() => undefined))
    expect(failed.length).toBeGreaterThan(0)
    // Asked again, the read finds the other project: the page is made again for it.
    await expect(page.locator('[data-project-name]')).toHaveText(`E2E project ${c}`, { timeout: STEP_MS })
    await expect(onLine(page, `${a}: replaced by another project`)).toBeVisible()
    await expect(inColumn('backlog', `${a}-2`)).toContainText(NEW_SECOND)
  } finally {
    held.release()
    await page.context().close()
  }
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
