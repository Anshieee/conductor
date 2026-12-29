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
  const userData = await app!.evaluate(({ app }) => app.getPath('userData'))
  const first = origin(page)
  await set(page, 'conductor.joined', '[{"token":"a-links-token"}]')
  await set(page, 'conductor.workbenchToken', 'a-sign-in')
  await set(page, removed, 'control')
  await set(page, 'conductor.attention.settings', alerts)
  await set(page, 'conductor.chatWidth', 'centred')
  // The theme's key is named otherwise. And a record past its bound (unread chat grows so) takes no other choice with it.
  await set(page, 'conductor-color-mode', 'light')
  await page.evaluate(() => localStorage.setItem('conductor.chat.unread', JSON.stringify({ 'session:a': { count: 0, openedAt: '', ids: ['x'.repeat(600_000)] } })))
  await quit()
  const file = join(userData, 'choices.json')
  expect(statSync(file).mode & 0o777).toBe(0o600)
  expect(readFileSync(file, 'utf8')).not.toMatch(/a-links-token|a-sign-in/)

  page = await start()
  expect(origin(page)).not.toBe(first)
  expect(await get(page, 'conductor.chatWidth')).toBe('centred')
  expect(await get(page, 'conductor.attention.settings')).toBe(alerts)
  expect(await get(page, removed)).toBe('control')
  await expect(page.locator('html')).toHaveClass(/\blight\b/)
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

  // A second window: opened just after the first removed a choice, it sees what the first does. Opened with window.open it shares the
  // first one's process; two windows of a process each that start together are tried in test/choices.test.ts.
  await set(page, removed, 'control')
  await set(page, removed, null)
  const opening = app!.waitForEvent('window')
  await page.evaluate(() => void window.open('/agents', '_blank'))
  const second = await opening
  await expect.poll(() => second.url(), { timeout: 30_000 }).toMatch(workbench)
  expect(await get(second, removed)).toBeNull()
  expect(await get(second, 'conductor.chatWidth')).toBe('full')
  await set(second, 'conductor.chatWidth', 'centred')
  await expect.poll(() => get(page, 'conductor.chatWidth'), { timeout: 30_000 }).toBe('centred')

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

/** The app's start on a server that already kept `removed`: put back, removed at once, and a second window opened before anything else. */
test('a second window opened as the first has just started brings back nothing removed there', async () => {
  test.setTimeout(240_000)
  let page = await start()
  await set(page, removed, 'control')
  await quit()
  page = await start()
  expect(await get(page, removed)).toBe('control')
  // Held as removed whatever the page does next, with no reload between; the copy every few seconds may or may not have come.
  await set(page, removed, null)
  const opening = app!.waitForEvent('window')
  await page.evaluate(() => void window.open('/agents', '_blank'))
  const second = await opening
  await expect.poll(() => second.url(), { timeout: 30_000 }).toMatch(workbench)
  expect(await get(second, removed)).toBeNull()
  await quit()
  page = await start()
  expect(await get(page, removed)).toBeNull()
})

test("another data directory's server has its own pins, is sent none of the first's, and shows the same choices", async () => {
  test.setTimeout(240_000)
  const pin = (name: string) => ({ session: 's-' + name, name, agent: 'shell', at: 1_798_416_000_000 })
  /** The pins the page's server keeps. */
  const pins = (p: Page) =>
    p.evaluate(async () => {
      const token = await (window as unknown as { conductorDesktop: { token(): Promise<string> } }).conductorDesktop.token()
      const res = await fetch('/api/ui/pins', { headers: { Authorization: `Bearer ${token}` } })
      return ((await res.json()) as { pins?: { name: string }[] }).pins?.map((x) => x.name) ?? []
    })
  const keepPins = (p: Page, name: string) =>
    p.evaluate(async (pin) => {
      const token = await (window as unknown as { conductorDesktop: { token(): Promise<string> } }).conductorDesktop.token()
      const res = await fetch('/api/ui/pins', { method: 'PUT', headers: { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json' }, body: JSON.stringify({ v: 1, pins: [pin] }) })
      return res.status
    }, pin(name))
  /** Saves the data directory as Settings does, and waits for the page on the server that follows. */
  const moveTo = async (p: Page, dataDir: string) => {
    const before = origin(p)
    // The save takes the page away, at times before this call is answered: the settings file says whether it was made.
    await p.evaluate((dataDir) => {
      const { settings } = (window as unknown as { conductorDesktop: { settings: { set(x: unknown): Promise<unknown> } } }).conductorDesktop
      void settings.set({ dataDir }).catch(() => {})
    }, dataDir).catch(() => {})
    const saved = () => (JSON.parse(readFileSync(join(userData, 'settings.json'), 'utf8')) as { dataDir: string }).dataDir
    await expect.poll(saved, { timeout: 30_000 }).toBe(dataDir)
    await expect.poll(() => workbench.test(p.url()) && origin(p) !== before, { timeout: 60_000 }).toBe(true)
    await expect(p.locator('[data-session-list], nav').first()).toBeVisible({ timeout: 30_000 })
  }
  const page = await start()
  const userData = await app!.evaluate(({ app }) => app.getPath('userData'))
  const a = join(root, 'data-a')
  const b = join(root, 'data-b')
  await moveTo(page, b)
  expect(await keepPins(page, 'B')).toBeLessThan(300)
  await moveTo(page, a)
  expect(await keepPins(page, 'A')).toBeLessThan(300)
  await set(page, 'conductor.chatWidth', 'centred')
  await set(page, 'conductor.pins', JSON.stringify([pin('A-edited')]))
  await set(page, 'conductor.sidebar.mode', 'rail')
  await set(page, 'conductor.ui.unsent', '["pins","layout"]')

  await moveTo(page, b)
  expect((await get(page, 'conductor.ui.unsent')) ?? '').not.toMatch(/pins|layout/)
  expect(await get(page, 'conductor.sidebar.mode')).not.toBe('rail')
  expect(await get(page, 'conductor.chatWidth')).toBe('centred')
  // The page has read its server's documents once its own copy of the pins is B's.
  await expect.poll(() => get(page, 'conductor.pins'), { timeout: 30_000 }).toContain('"B"')
  expect(await pins(page)).toEqual(['B'])
  expect(await get(page, 'conductor.pins')).not.toContain('A-edited')

  // Back again: A's pins are what its server kept, and the choice is there still.
  await moveTo(page, a)
  expect(await get(page, 'conductor.chatWidth')).toBe('centred')
  await expect.poll(() => get(page, 'conductor.pins'), { timeout: 30_000 }).toContain('"A"')
  expect(await pins(page)).toEqual(['A'])
})
