import { _electron as electron, expect, test, type ElectronApplication, type Page } from '@playwright/test'
import { chmodSync, existsSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'

// The app whose server cannot start says why in a window of its own, and Restart it goes on to the workbench (#1404), in the real app
// over a fresh HOME and settings (as choices.spec.ts). Needs a display (xvfb-run on Linux CI) and bin/conductor (make build-go).
const bin = process.env.CONDUCTOR_DESKTOP_BIN || join(__dirname, '..', '..', 'bin', 'conductor')

test.skip(!existsSync(bin), `no server binary at ${bin}: make build-go`)
test.skip(process.platform !== 'linux', "a fresh install of the test's own is placed with XDG_CONFIG_HOME, which Linux alone reads")
test.skip(process.getuid?.() === 0, 'root opens a folder of mode 000')

const workbench = /^http:\/\/127\.0\.0\.1:\d+\//

let root = ''
let wrapper = ''
let dataDir = ''
let env: Record<string, string> = {}
let app: ElectronApplication | undefined

/** The server the app runs: the checkout's, with reach and publishing off. */
const placeServer = () => writeFileSync(wrapper, `#!/bin/sh\nCONDUCTOR_REACH=off CONDUCTOR_RENDEZVOUS=0 exec ${JSON.stringify(bin)} "$@"\n`, { mode: 0o755 })

test.beforeEach(() => {
  root = mkdtempSync(join(tmpdir(), 'cd-stopped-'))
  mkdirSync(join(root, 'home'))
  wrapper = join(root, 'conductor')
  dataDir = ''
  env = {}
  for (const [k, v] of Object.entries(process.env)) if (v !== undefined && !k.startsWith('CONDUCTOR_')) env[k] = v
  Object.assign(env, { CONDUCTOR_DESKTOP_BIN: wrapper, ELECTRON_DISABLE_SANDBOX: '1', XDG_CONFIG_HOME: join(root, 'config'), HOME: join(root, 'home') })
})

test.afterEach(async () => {
  await app?.close().catch(() => {})
  app = undefined
  if (dataDir) chmodSync(dataDir, 0o700)
  rmSync(root, { recursive: true, force: true })
})

const launch = async () => (app = await electron.launch({ args: [join(__dirname, '..')], env }))

const at = (url: RegExp) => app!.windows().filter((p) => url.test(p.url()))

/** The window on a page of the app, found by its address: never the first window, which is the splash. */
async function windowAt(url: RegExp): Promise<Page> {
  await expect.poll(() => at(url).length, { timeout: 60_000 }).toBe(1)
  return at(url)[0]!
}

/** The workbench on its server, signed in: its agents are listed with no token asked for. */
async function onWork(): Promise<void> {
  const page = await windowAt(workbench)
  await expect(page.locator('[data-session-list], nav').first()).toBeVisible({ timeout: 30_000 })
  await page.goto(new URL('/agents', page.url()).toString())
  await expect(page.locator('[data-agent]').first()).toBeVisible({ timeout: 30_000 })
}

test('a data folder that cannot be opened is said in the window, and once mended Restart it opens the workbench', async () => {
  test.setTimeout(240_000)
  placeServer()
  await launch()
  await onWork()
  const folder = join(await app!.evaluate(({ app }) => app.getPath('userData')), 'conductor')
  expect(existsSync(folder)).toBe(true)
  await app!.close()

  dataDir = folder
  chmodSync(folder, 0)
  await launch()
  const stopped = await windowAt(/\/stopped\.html$/)
  await expect(stopped.locator('#why')).toContainText(`cannot open its data folder, ${folder}:`)
  expect(at(workbench)).toHaveLength(0)
  await expect.poll(() => at(/splash\.html/).length).toBe(0)
  await stopped.getByRole('button', { name: 'Read its log' }).click()
  const log = await windowAt(/\/log\.html$/)
  const failed = async () => (await log.locator('#log').innerText()).split('not started: ').length - 1
  await expect.poll(failed, { timeout: 30_000 }).toBe(1)

  // Pressed before the folder is mended: a second failure, said in the same window, whose button can be pressed again.
  const restart = stopped.getByRole('button', { name: 'Restart it' })
  await restart.click()
  await expect.poll(failed, { timeout: 60_000 }).toBe(2)
  await expect(restart).toBeEnabled()
  expect(at(/\/stopped\.html$/)).toHaveLength(1)

  chmodSync(folder, 0o700)
  await restart.click()
  await onWork()
  await expect.poll(() => at(/\/stopped\.html$/).length, { timeout: 30_000 }).toBe(0)
  expect(at(workbench)).toHaveLength(1)
  // One server, by the app's own count of the ones that came to listen.
  expect((await log.locator('#log').innerText()).split('server listening at ').length - 1).toBe(1)
})

test('a preparation that fails is said there too, and Restart it prepares again', async () => {
  test.setTimeout(240_000)
  await launch()
  const stopped = await windowAt(/\/stopped\.html$/)
  await expect(stopped.locator('#why')).toContainText('is missing from the app')
  placeServer()
  await stopped.getByRole('button', { name: 'Restart it' }).click()
  await onWork()
  await expect.poll(() => at(/\/stopped\.html$/).length, { timeout: 30_000 }).toBe(0)
})

test('closing the window quits the app, the log open or not', async () => {
  await launch()
  const stopped = await windowAt(/\/stopped\.html$/)
  await expect(stopped.locator('#why')).not.toBeEmpty()
  await stopped.getByRole('button', { name: 'Read its log' }).click()
  await windowAt(/\/log\.html$/)
  const exited = new Promise<number | null>((resolve) => app!.process().once('exit', resolve))
  // Closed from the app's own loop, as a press on the window's frame is. Closed inside this call, the app quits while the debugger is
  // still in it, and Electron at times never ends (seen in some of the runs): a hang no person can meet.
  await app!.evaluate(({ BrowserWindow }) => {
    const w = BrowserWindow.getAllWindows().find((w) => w.webContents.getURL().endsWith('/stopped.html'))!
    setTimeout(() => w.close(), 100)
  })
  expect(await exited).toBe(0)
  app = undefined
})
