import { _electron as electron, expect, test, type ElectronApplication, type Page } from '@playwright/test'
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, statSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'

// The workbench's choices outlive its server's address (#1294), in the real app: set in the page as the page sets them, then the app
// quit and started, its server restarted, its window reloaded, a second window opened. Nothing here waits for the copy every few
// seconds: a choice is set and the page left at once, so the copies made as a page is left and as the app quits are what is tried.
// The app runs a server of its own over a fresh HOME and settings (as firstrun.spec.ts), reach and publishing off. Needs a display
// (xvfb-run on Linux CI) and bin/conductor (make build-go).
const bin = process.env.CONDUCTOR_DESKTOP_BIN || join(__dirname, '..', '..', 'bin', 'conductor')

test.skip(!existsSync(bin), `no server binary at ${bin}: make build-go`)
test.skip(process.platform !== 'linux', "a fresh install of the test's own is placed with XDG_CONFIG_HOME, which Linux alone reads")

const workbench = /^http:\/\/127\.0\.0\.1:\d+\//
/** A choice the page puts nothing in the place of when it is gone (Share links' last role), to remove. */
const removed = 'conductor.share.role'
const alerts = JSON.stringify({ notifications: false, chime: true, briefs: false })

let root = ''
let env: Record<string, string> = {}
let app: ElectronApplication | undefined

test.beforeEach(() => {
  root = mkdtempSync(join(tmpdir(), 'cd-choices-'))
  mkdirSync(join(root, 'home'))
  const wrapper = join(root, 'conductor')
  writeFileSync(wrapper, `#!/bin/sh\nCONDUCTOR_REACH=off CONDUCTOR_RENDEZVOUS=0 exec ${JSON.stringify(bin)} "$@"\n`)
  chmodSync(wrapper, 0o755)
  env = {}
  for (const [k, v] of Object.entries(process.env)) if (v !== undefined && !k.startsWith('CONDUCTOR_')) env[k] = v
  Object.assign(env, { CONDUCTOR_DESKTOP_BIN: wrapper, ELECTRON_DISABLE_SANDBOX: '1', XDG_CONFIG_HOME: join(root, 'config'), HOME: join(root, 'home') })
})

test.afterEach(async () => {
  await app?.close().catch(() => {})
  app = undefined
  rmSync(root, { recursive: true, force: true })
})

async function start(): Promise<Page> {
  app = await electron.launch({ args: [join(__dirname, '..')], env })
  let page: Page | undefined
  await expect.poll(() => !!(page = app!.windows().find((p) => workbench.test(p.url()))), { timeout: 60_000 }).toBe(true)
  await expect(page!.locator('[data-session-list], nav').first()).toBeVisible({ timeout: 30_000 })
  return page!
}

async function quit(): Promise<void> {
  await app!.close()
  app = undefined
}

const get = (p: Page, key: string) => p.evaluate((k) => localStorage.getItem(k), key)
const set = (p: Page, key: string, value: string | null) => p.evaluate(([k, v]) => (v === null ? localStorage.removeItem(k!) : localStorage.setItem(k!, v)), [key, value])
const origin = (p: Page) => new URL(p.url()).origin

test('a choice is there after a quit and a start, one removed stays removed, and no token is copied', async () => {
  test.setTimeout(240_000)
  let page = await start()
  const file = join(await app!.evaluate(({ app }) => app.getPath('userData')), 'choices.json')
  const first = origin(page)
  await set(page, 'conductor.joined', '[{"token":"a-links-token"}]')
  await set(page, 'conductor.workbenchToken', 'a-sign-in')
  await set(page, removed, 'control')
  await set(page, 'conductor.attention.settings', alerts)
  await set(page, 'conductor.chatWidth', 'centred')
  await quit()
  expect(statSync(file).mode & 0o777).toBe(0o600)
  expect(readFileSync(file, 'utf8')).not.toMatch(/a-links-token|a-sign-in/)

  page = await start()
  expect(origin(page)).not.toBe(first)
  expect(await get(page, 'conductor.chatWidth')).toBe('centred')
  expect(await get(page, 'conductor.attention.settings')).toBe(alerts)
  expect(await get(page, removed)).toBe('control')
  expect(await get(page, 'conductor.workbenchToken')).toBeNull()
  expect(await get(page, 'conductor.joined')).toBeNull()
  await set(page, removed, null)
  await quit()

  page = await start()
  expect(await get(page, removed)).toBeNull()
  expect(await get(page, 'conductor.chatWidth')).toBe('centred')
  await quit()

  // A broken file: the app starts as it did before there was one.
  writeFileSync(file, '{not json')
  page = await start()
  expect(await get(page, 'conductor.chatWidth')).not.toBe('centred')
})

test('a choice is there after the server restarts, a reload brings nothing back, and two windows agree', async () => {
  test.setTimeout(240_000)
  const page = await start()
  await set(page, 'conductor.chatWidth', 'centred')
  await set(page, removed, 'control')
  // Reloaded at the same address, a choice changed and one removed just before.
  await set(page, 'conductor.chatWidth', 'full')
  await set(page, removed, null)
  await page.reload()
  expect(await get(page, 'conductor.chatWidth')).toBe('full')
  expect(await get(page, removed)).toBeNull()

  // A second window: opened just after the first removed a choice, it sees what the first does.
  await set(page, removed, 'control')
  await page.reload()
  await set(page, removed, null)
  const opening = app!.waitForEvent('window')
  await page.evaluate(() => void window.open('/agents', '_blank'))
  const second = await opening
  await expect.poll(() => second.url(), { timeout: 30_000 }).toMatch(workbench)
  expect(await get(second, removed)).toBeNull()
  expect(await get(second, 'conductor.chatWidth')).toBe('full')
  await set(second, 'conductor.chatWidth', 'centred')
  await expect.poll(() => get(page, 'conductor.chatWidth')).toBe('centred')

  // Restart server, from the app's menu: both windows follow to the new address, their choices with them.
  const before = origin(page)
  await app!.evaluate(({ Menu }) => {
    const find = (items: Electron.MenuItem[]): Electron.MenuItem | undefined => {
      for (const i of items) {
        if (/^restart server/i.test(i.label)) return i
        const sub = i.submenu && find(i.submenu.items)
        if (sub) return sub
      }
    }
    find(Menu.getApplicationMenu()!.items)!.click()
  })
  for (const w of [page, second]) {
    await expect.poll(() => workbench.test(w.url()) && origin(w) !== before, { timeout: 60_000 }).toBe(true)
    await w.waitForLoadState()
    expect(await get(w, 'conductor.chatWidth')).toBe('centred')
    expect(await get(w, removed)).toBeNull()
  }
})
