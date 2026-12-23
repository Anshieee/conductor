import { execFileSync } from 'node:child_process'
import { existsSync, mkdirSync, mkdtempSync, readFileSync, realpathSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { chromium, type Page } from '@playwright/test'
import { expect, test, type Api, type Run } from './fixtures'
import { makeProject, makeTicket, opOf } from './dispatch-helpers'
import { budget, runUntil } from './decisions-helpers'
import { ownServer, type OwnServer } from './own-server'

// One press opens a ticket's pull request (#1333). GitHub is a bare repository, which a script in ssh's place serves for the remote's
// github.com address, and a stub gh first on the server's PATH: nothing leaves the machine. What decides is the bare repository, what the
// stub gh was given and the ticket as the server holds it.

let hub: string // the bare repository, the stub gh's state and the stub programs
let bare: string
let srv: OwnServer

const bareGit = (...args: string[]) => execFileSync('git', ['--git-dir', bare, ...args], { encoding: 'utf8' }).trim()
const branches = () => bareGit('for-each-ref', '--format=%(refname)').split('\n')
const made = () => (existsSync(join(hub, 'made')) ? readFileSync(join(hub, 'made'), 'utf8').trim().split('\n').length : 0)

test.beforeAll(async () => {
  hub = realpathSync(mkdtempSync(join(tmpdir(), 'conductor-e2e-hub-')))
  bare = join(hub, 'app.git')
  const bin = join(hub, 'bin')
  mkdirSync(bin)
  const program = (name: string, body: string) => writeFileSync(join(bin, name), `#!/bin/sh\n${body}`, { mode: 0o755 })
  program(
    'e2e-ssh',
    `for last; do :; done
case "$last" in
git-upload-pack*) exec git upload-pack '${bare}' ;;
git-receive-pack*) exec git receive-pack '${bare}' ;;
esac
exit 1
`,
  )
  program(
    'gh',
    `cd '${hub}' || exit 1
if [ -f signedout ]; then echo 'To get started with GitHub CLI, please run:  gh auth login' >&2; exit 4; fi
case "$1" in
pr) cat "pulls-$6" 2>/dev/null || echo '[]' ;;
api) cat > stdin; echo made >> made; echo '{"html_url":"https://github.com/acme/app/pull/12"}' ;;
esac
`,
  )
  srv = await ownServer('pull-request', { first: bin, env: { GIT_SSH_COMMAND: join(bin, 'e2e-ssh'), GIT_SSH_VARIANT: 'ssh', GIT_CONFIG_NOSYSTEM: '1' } })
  execFileSync('git', ['init', '-q', '--bare', bare])
  bareGit('symbolic-ref', 'HEAD', 'refs/heads/main')
  execFileSync('git', ['-C', srv.repo, 'push', '-q', bare, 'main'])
  execFileSync('git', ['-C', srv.repo, 'remote', 'add', 'origin', 'git@github.com:acme/app.git'])
  execFileSync('git', ['-C', srv.repo, 'update-ref', 'refs/remotes/origin/main', 'main'])
  await makeProject(srv.api, 'PUL')
})
test.afterAll(async () => {
  await srv?.stop()
  if (hub) rmSync(hub, { recursive: true, force: true })
})

/** A ticket whose crew of a builder and a checker finished with an approved change: its key, and the change's commit. */
async function finished(api: Api, n: string, title: string): Promise<{ ticket: string; commit: string }> {
  const ticket = await makeTicket(api, 'PUL', n, { title, acceptance: '- It opens.\n- It says why not.' })
  const { plan } = await api.ok<{ plan: { id: string; rev: number } }>('POST', `/api/dispatch/tickets/${ticket}/plans`, {
    opId: opOf(ticket, 'r'),
    ready: { builder: 'worker', checker: 'worker-cli', checks: [{ id: 'there', argv: ['test', '-f', 'stub-builder.txt'] }] },
  })
  await api.ok('POST', `/api/dispatch/plans/${plan.id}/approve`, { opId: opOf(ticket, 'a'), expectedRev: plan.rev })
  const { launch } = await api.ok<{ launch: { runId: string } }>('POST', `/api/dispatch/tickets/${ticket}/launch`, { opId: opOf(ticket, 'l'), plan: plan.id })
  const run = await runUntil(api, launch.runId, (r: Run) => !!r.tasks?.length && r.tasks.every((t) => t.state === 'succeeded'), 'the build and its check succeed')
  return { ticket, commit: run.tasks!.find((t) => t.id === 'build')!.result!.commit! }
}

async function open(page: Page, ticket: string) {
  await page.addInitScript((token) => localStorage.setItem('conductor.workbenchToken', token), srv.started.token)
  await page.goto(`${srv.started.baseURL}/dispatch/${ticket.replace('-', '/')}`)
  const pull = page.locator('[data-pull]')
  await expect(pull).toHaveAttribute('data-pull-state', 'ready', { timeout: 30_000 })
  return pull
}

test('a finished ticket shows its pull request; changed there, one press opens it, links it and moves the ticket to In review', async ({ page }) => {
  budget(240_000)
  const { ticket, commit } = await finished(srv.api, '1', 'Open me with one press')
  const pull = await open(page, ticket)
  const title = pull.getByRole('textbox', { name: 'Title' })
  const text = pull.getByRole('textbox', { name: 'Text' })
  const press = pull.getByRole('button', { name: 'Open the pull request' })
  await expect(title).toHaveValue('Open me with one press')
  await expect(text).toHaveValue(/- \[x\] It opens\.\n {2}Met: .+\n- \[x\] It says why not\.\n {2}Met: .+\n\n## Checks\n\n- there: passed/)

  await expect(pull.locator('[data-pull-unpublished]')).toHaveCount(0)

  // At a desk, on a phone and in a wide, short window: all of it is reachable, and nothing is wider than the page.
  for (const [width, height] of [[1440, 900], [390, 844], [2000, 810]] as const) {
    await page.setViewportSize({ width, height })
    await press.scrollIntoViewIfNeeded()
    await expect(press).toBeInViewport()
    const box = (await pull.boundingBox())!
    expect(box.x >= 0 && box.x + box.width <= width, `the section fits ${width}`).toBe(true)
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true)
    await page.screenshot({ path: test.info().outputPath(`pull-${width}.png`) })
  }
  await page.setViewportSize({ width: 1440, height: 900 })

  expect(branches(), 'nothing is pushed before the press').toEqual(['refs/heads/main'])
  await title.fill('A better "title"')
  await text.fill('What I wrote.')
  await press.click()
  await expect(pull).toHaveAttribute('data-pull-state', 'opened', { timeout: 60_000 })
  await expect(pull.locator('[data-pull-open]')).toHaveAttribute('href', 'https://github.com/acme/app/pull/12')
  const branch = `${ticket.toLowerCase()}-open-me-with-one-press`
  expect(bareGit('rev-parse', `refs/heads/${branch}`)).toBe(commit)
  expect(branches().sort()).toEqual(['refs/heads/main', `refs/heads/${branch}`])
  expect(JSON.parse(readFileSync(join(hub, 'stdin'), 'utf8'))).toEqual({ title: 'A better "title"', body: 'What I wrote.', head: branch, base: 'main' })
  const { ticket: tk } = await srv.api.ok<{ ticket: { status: string; links: Array<{ kind: string; url: string }> } }>('GET', `/api/dispatch/tickets/${ticket}`)
  expect([tk.status, tk.links.filter((l) => l.kind === 'delivery').map((l) => l.url)]).toEqual(['in_review', ['https://github.com/acme/app/pull/12']])
  await expect(page.locator('[data-link-kind="delivery"] [data-link-url]')).toHaveText('acme/app#12')

  await pull.scrollIntoViewIfNeeded()
  await page.screenshot({ path: test.info().outputPath('pull-opened.png') })

  // A reload shows the one that is there, with nothing to press again.
  await page.reload()
  await expect(pull).toHaveAttribute('data-pull-state', 'opened', { timeout: 30_000 })
  await expect(press).toHaveCount(0)
  expect(made()).toBe(1)
})

test("with gh signed out the same press pushes the branch and opens GitHub's own form, filled in; a refusal says why", async ({ page, context }) => {
  budget(240_000)
  const { ticket, commit } = await finished(srv.api, '2', 'Use the form')
  await context.route('https://github.com/**', (r) => r.fulfill({ contentType: 'text/html', body: '<title>GitHub</title>' }))
  const before = made()
  const pull = await open(page, ticket)
  const press = pull.getByRole('button', { name: 'Open the pull request' })

  // The remote refuses the push: its words, in place, and what was written is kept.
  const hook = join(bare, 'hooks', 'pre-receive')
  mkdirSync(join(bare, 'hooks'), { recursive: true })
  writeFileSync(hook, "#!/bin/sh\necho 'Pushing is off today' >&2\nexit 1\n", { mode: 0o755 })
  await pull.getByRole('textbox', { name: 'Text' }).fill('Lines & more')
  await press.click()
  await expect(pull.locator('[data-pull-error]')).toContainText('Pushing is off today', { timeout: 60_000 })
  await expect(pull.getByRole('textbox', { name: 'Text' })).toHaveValue('Lines & more')
  rmSync(hook)

  writeFileSync(join(hub, 'signedout'), '')
  try {
    const popup = page.waitForEvent('popup')
    await press.click()
    const tab = await popup
    await tab.waitForURL('https://github.com/**')
    expect(await tab.evaluate(() => [window.opener, document.referrer])).toEqual([null, ''])
    const form = new URL(tab.url())
    const branch = `${ticket.toLowerCase()}-use-the-form`
    expect([form.host, form.pathname]).toEqual(['github.com', `/acme/app/compare/main...${branch}`])
    expect([form.searchParams.get('title'), form.searchParams.get('body')]).toEqual(['Use the form', 'Lines & more'])
    await expect(pull.locator('[data-pull-form]')).toContainText('not signed in')
    await expect(pull.locator('[data-pull-form-open]')).toHaveAttribute('href', form.href)
    expect(bareGit('rev-parse', `refs/heads/${branch}`)).toBe(commit)
    await page.setViewportSize({ width: 390, height: 844 })
    await pull.locator('[data-pull-form-open]').scrollIntoViewIfNeeded()
    await expect(pull.locator('[data-pull-form-open]')).toBeInViewport()
    await page.screenshot({ path: test.info().outputPath('pull-form-390.png') })
  } finally {
    rmSync(join(hub, 'signedout'))
  }
  expect(made(), 'no pull request was made').toBe(before)
  const { ticket: tk } = await srv.api.ok<{ ticket: { status: string } }>('GET', `/api/dispatch/tickets/${ticket}`)
  expect(tk.status).not.toBe('in_review')
})

test("a push slower than the browser counts a press for still ends on GitHub's form, and Back shows the ticket as it was left", async () => {
  budget(240_000)
  // A commit of the person's own from before the crew, which the remote does not have.
  execFileSync('git', ['-C', srv.repo, '-c', 'user.name=T', '-c', 'user.email=t@example.com', 'commit', '-q', '--allow-empty', '-m', 'Mine'])
  const { ticket } = await finished(srv.api, '3', 'Take your time')
  // A person's browser blocks a late tab: Chromium whole does, its headless shell and Playwright's own arguments do not.
  const browser = await chromium.launch({ channel: 'chromium', args: ['--no-sandbox'], ignoreDefaultArgs: ['--disable-popup-blocking'] })
  writeFileSync(join(hub, 'signedout'), '')
  try {
    const context = await browser.newContext({ viewport: { width: 390, height: 844 } })
    let forms = 0
    await context.route('https://github.com/**', (r) => {
      forms++
      return r.fulfill({ contentType: 'text/html', body: '<title>GitHub</title>' })
    })
    const page = await context.newPage()
    const pull = await open(page, ticket)
    await expect(pull.locator('[data-pull-unpublished]')).toHaveText('This also publishes 1 commit from before the crew began that acme/app does not have yet.')
    await pull.locator('[data-pull-unpublished]').scrollIntoViewIfNeeded()
    await page.screenshot({ path: test.info().outputPath('pull-unpublished-390.png') })
    const long = 'Mine. '.repeat(2000)
    await pull.getByRole('textbox', { name: 'Text' }).fill(long)
    await page.route('**/pull-request', async (route) => {
      if (route.request().method() !== 'POST') return route.fallback()
      const response = await route.fetch()
      // One evaluation, as each one counts as a press.
      await page.evaluate(() => new Promise<void>((done) => {
        const at = setInterval(() => {
          if (navigator.userActivation.isActive) return
          clearInterval(at)
          done()
        }, 50)
      }))
      await route.fulfill({ response })
    })
    await pull.getByRole('button', { name: 'Open the pull request' }).click()
    await page.waitForURL(/^https:\/\/github\.com\/acme\/app\/compare\/main\.\.\./, { timeout: 60_000 })
    expect(context.pages(), 'no second tab').toHaveLength(1)

    await page.goBack()
    await expect(pull).toHaveAttribute('data-pull-state', 'form', { timeout: 30_000 })
    await expect(pull.getByRole('textbox', { name: 'Text' })).toHaveValue(long)
    await expect(pull.getByRole('button', { name: 'Copy the text' })).toBeVisible()

    // The form again, and the project's repository is another by the time of Back: the form that was left is not of this one, and what a
    // press would do is said anew.
    expect(forms).toBe(1)
    await pull.getByRole('button', { name: 'Try again' }).click()
    await page.waitForURL(/^https:\/\/github\.com\/acme\/app\/compare\/main\.\.\./, { timeout: 60_000 })
    execFileSync('git', ['-C', srv.repo, 'remote', 'set-url', 'origin', 'git@github.com:acme/other.git'])
    await page.goBack()
    await expect(pull).toHaveAttribute('data-pull-state', 'ready', { timeout: 30_000 })
    await expect(pull).toContainText('Pushes the change to a new branch of acme/other with your own git')
    execFileSync('git', ['-C', srv.repo, 'remote', 'set-url', 'origin', 'git@github.com:acme/app.git'])
    await page.reload()
    await expect(pull, 'the form that was left is of this one again').toHaveAttribute('data-pull-state', 'form', { timeout: 30_000 })

    // Pressed again and left before the answer: it comes late and takes the person nowhere.
    expect(forms).toBe(2)
    const answered = page.waitForResponse((r) => r.url().endsWith('/pull-request') && r.request().method() === 'POST', { timeout: 60_000 })
    await pull.getByRole('button', { name: 'Try again' }).click()
    await page.locator('[data-ticket-project]').click()
    await expect(pull).toHaveCount(0)
    await (await answered).finished()
    await page.evaluate(() => new Promise((done) => setTimeout(done, 500)))
    expect([new URL(page.url()).pathname, forms, context.pages().length]).toEqual(['/dispatch/PUL', 2, 1])
  } finally {
    rmSync(join(hub, 'signedout'), { force: true })
    await browser.close()
  }
})
