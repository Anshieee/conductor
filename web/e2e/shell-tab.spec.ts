import { spawn } from 'node:child_process'
import { randomUUID } from 'node:crypto'
import { closeSync, existsSync, mkdirSync, openSync, readFileSync, realpathSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import type { Locator, Page, Route, WebSocket } from '@playwright/test'
import { firstDraw } from './decisions-helpers'
import { budget, endHosted, expect, holdWelcome, hostedName, hostedSession, showView, test, type Api, type Session } from './fixtures'
import { serverBinary, stubBash, stubPath } from './server'

// The Shell tab (#1188): the first tab of the editor beside an agent, the operator's own shell in the agent's folder. The editor
// opens on it only when asked (the head's Shell button, Ctrl+`); it keeps going behind a file's tab, comes back with what it printed
// when the folded editor is shown again, ends with `exit` ("Shell ended.", Start again), and is nowhere on a guest's page or beside
// an ended session. What the shell prints is read off the page's own socket to it, as it arrives: with WebGL the screen is a canvas.

/** The cap of one expect (the config's), and of a connection's wait: a step raises the test's timeout by its own (budget). */
const STEP_MS = 15_000
const LONG_MS = 30_000

declare global {
  interface Window {
    /** The deadlines of the page's file reads, kept and never fired (noReadDeadline): how many are kept and not yet cleared. */
    __readDeadlines: { held: () => number }
  }
}

const made: string[] = []
/** The shell's route and its socket (docs/protocol.md, An agent's side shell). */
const SHELL_URL = /\/(api|ws)\/sessions\/[^/?]+\/shell(\?|$)/

test.afterEach(async ({ api }) => {
  for (const id of made.splice(0)) {
    await api.stopSession(id)
    await expect.poll(async () => (await api.call<{ session?: Session }>('GET', `/api/sessions/${id}`)).body?.session?.status ?? 'gone', { timeout: 15_000 }).toMatch(/exited|stopped|gone/)
    await api.stopSession(id)
  }
})

async function launch(api: Api, root: string, name: string, folder: string): Promise<Session & { cwd: string }> {
  const cwd = join(root, folder)
  mkdirSync(cwd, { recursive: true })
  writeFileSync(join(cwd, 'orders.go'), 'package api\n')
  const s = await api.ok<Session & { cwd: string }>('POST', '/api/sessions', { agentId: 'claude', name, cwd })
  made.push(s.id)
  return s
}

/** What the page's sockets to the session's shell were sent of the shell's bytes (output and the replay a new one is given), each apart. */
function shellSockets(page: Page, sessionId: string) {
  const sockets: Array<{ ws: WebSocket; text: string; closed: boolean }> = []
  page.on('websocket', (ws) => {
    if (!ws.url().includes(`/ws/sessions/${sessionId}/shell`)) return
    const s = { ws, text: '', closed: false }
    sockets.push(s)
    ws.on('close', () => (s.closed = true))
    ws.on('framereceived', (f) => {
      if (typeof f.payload === 'string') return
      // The protocol's frames: a type byte, then the payload; 0x01 is output, 0x04 the scrollback a new viewer is sent.
      if (f.payload[0] !== 0x01 && f.payload[0] !== 0x04) return
      // eslint-disable-next-line no-control-regex
      s.text += f.payload.subarray(1).toString('utf8').replace(/\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)/g, '').replace(/\x1b\[[0-?]*[ -/]*[@-~]/g, '').replace(/\r/g, '')
    })
  })
  return sockets
}

/** The keys the page sent the agent (INPUT frames, 0x02, on its own socket), or its shell, counted, and as sent. */
function agentInputs(page: Page, sessionId: string, of: '' | '/shell' = '') {
  const seen = { count: 0, text: '' }
  page.on('websocket', (ws) => {
    const path = new URL(ws.url()).pathname
    if (path !== `/ws/sessions/${sessionId}${of}`) return
    ws.on('framesent', (f) => {
      if (typeof f.payload === 'string' || f.payload[0] !== 0x02) return
      seen.count++
      seen.text += f.payload.subarray(1).toString('utf8')
    })
  })
  return seen
}

/**
 * Each start of the shell held at the route until its round's `release`: what the page shows and does meanwhile is judged with nothing
 * answered. One route, set before the page loads and kept for the test (a route removed while the page works can leave a request
 * unanswered).
 */
async function holdStarts(page: Page) {
  const rounds: Array<{ askedFor: Promise<void>; asked: () => void; released: Promise<void>; release: () => void }> = []
  const round = (n: number) => {
    while (rounds.length <= n) {
      let asked!: () => void
      let release!: () => void
      const askedFor = new Promise<void>((done) => (asked = done))
      const released = new Promise<void>((done) => (release = done))
      rounds.push({ askedFor, asked, released, release })
    }
    return rounds[n]!
  }
  let next = 0
  await page.route(/\/api\/sessions\/[^/]+\/shell$/, async (route: Route) => {
    const r = round(next++)
    r.asked()
    await r.released
    await route.continue()
  })
  return round
}

/** The page drawn and the agent's terminal connected: the page's badge says open, and the head's controls are live. */
async function connected(page: Page) {
  budget(LONG_MS + STEP_MS)
  await expect(page.locator('[data-transport-state="open"]')).toHaveCount(1, { timeout: LONG_MS })
  await expect(page.locator('[data-session-controls]')).not.toHaveAttribute('inert')
}

/** The session's page loaded: its head's controls drawn (unseen until the session is read), then the terminal connected. */
async function openSession(page: Page, id: string) {
  await page.goto(`/sessions/${id}`)
  await firstDraw(page.locator('[data-more-button]'))
  await connected(page)
}

const area = (page: Page) => page.locator('[data-editor-area]')
const shellTab = (page: Page) => page.locator('[data-editor-shell-tab]')
const shellTerminal = (page: Page) => page.locator('[data-editor-shell-pane] [data-shell-terminal]')
const shellKeys = (page: Page) => page.locator('[data-editor-shell-pane] .xterm-helper-textarea')
const agentKeys = (page: Page) => page.locator('[data-session-agent] .xterm-helper-textarea')

/** The first tab of the strip is the Shell tab. */
async function shellFirst(page: Page) {
  await expect.poll(() => page.locator('[data-editor-tabs] > div').first().evaluate((el) => el.firstElementChild?.hasAttribute('data-editor-shell-tab') ?? false)).toBe(true)
}

/** The shell up and taking keys: its connection welcomed, the cursor in it. */
async function shellReady(page: Page) {
  budget(LONG_MS + STEP_MS)
  await expect(shellTerminal(page)).toHaveAttribute('data-welcomed', 'true', { timeout: LONG_MS })
  await expect(shellKeys(page)).toBeFocused()
}

test("an agent's page looks as today until asked; Shell opens the editor on a shell in the agent's folder, kept behind a file's tab and back with what it printed after a fold", async ({ page, api, state }) => {
  const s = await launch(api, state.root, 'e2e shell tab', 'shell-tab')
  const asked: string[] = []
  page.on('request', (r) => {
    if (SHELL_URL.test(r.url())) asked.push(r.url())
  })
  const sockets = shellSockets(page, s.id)
  await page.goto(`/sessions/${s.id}`)
  await connected(page)
  // Nothing asked: no editor, no shell started; the Shell button beside Files.
  await expect(page.locator('[data-shell-button]')).toBeVisible()
  await expect(page.locator('[data-shell-button]')).toHaveAccessibleName('Shell')
  await expect(area(page)).toHaveCount(0)
  expect(asked, 'no shell asked for before the person asks').toEqual([])

  await page.locator('[data-shell-button]').click()
  await expect(area(page)).toBeVisible()
  await expect(shellTab(page)).toHaveText('Shell')
  await expect(shellTab(page)).toHaveAttribute('data-editor-shell-active', '')
  await expect(area(page).locator('[data-editor-tab]')).toHaveCount(0)
  await expect(page.locator('[data-editor-shell-folder]')).toHaveText(s.cwd)
  await shellReady(page)
  await page.keyboard.type('echo shell-$((6*7)); printf "in:%s\\n" "$(pwd -P)"\n')
  await expect.poll(() => sockets[0]?.text ?? '', { timeout: 15_000 }).toContain('shell-42')
  await expect.poll(() => sockets[0]?.text ?? '').toContain(`in:${realpathSync(s.cwd)}`)

  // A file opened: its tab after the Shell's, in front; the shell goes on behind it on the same connection.
  await showView(page, 'explorer')
  await page.locator(`[data-files-mode] [data-file-node="${join(s.cwd, 'orders.go')}"]`).click()
  const file = area(page).locator(`[data-editor-tab="file:${join(s.cwd, 'orders.go')}"]`)
  await expect(file).toHaveAttribute('data-editor-tab-active', '')
  await shellFirst(page)
  await expect(page.locator('[data-editor-shell-pane]')).toBeHidden()
  await shellTab(page).getByRole('button').click()
  await expect(page.locator('[data-editor-shell-pane]')).toBeVisible()
  await expect(shellKeys(page), 'the tab pressed, the cursor in the shell').toBeFocused()
  expect(sockets.length, 'the same shell, on the same connection').toBe(1)
  expect(sockets[0]!.closed).toBe(false)

  // Terminal only: the bar names the Shell first, then the files; the Shell's press shows the editor on it again, attached afresh,
  // its replay holding what it printed.
  await page.locator('[data-editor-fold]').click()
  const folded = page.locator('[data-editor-folded]')
  await expect(folded).toBeVisible()
  await expect(folded.locator('[data-editor-count]')).toHaveText('1 file open')
  await expect.poll(() => folded.evaluate((el) => Array.from(el.querySelectorAll('button'), (b) => b.textContent?.trim()))).toEqual(['Shell', 'orders.go', '', ''])
  await expect.poll(() => sockets[0]!.closed).toBe(true)
  await folded.locator('[data-editor-folded-shell]').click()
  await expect(shellTab(page)).toHaveAttribute('data-editor-shell-active', '')
  await shellReady(page)
  await expect.poll(() => sockets[1]?.text ?? '', { timeout: 15_000 }).toContain('shell-42')

  // The last file closed: the Shell tab stays, alone, never counted, never closed.
  await file.locator('[data-editor-close]').click()
  await expect(area(page).locator('[data-editor-tab]')).toHaveCount(0)
  await expect(shellTab(page)).toHaveAttribute('data-editor-shell-active', '')
  await expect(shellTab(page).locator('[data-editor-close]')).toHaveCount(0)
})

test('the Shell button is a toggle (#1285): pressed with the shell showing it hides it, pressed again it shows it as it was left', async ({ page, api, state }) => {
  const s = await launch(api, state.root, 'e2e shell toggle', 'shell-toggle')
  const sockets = shellSockets(page, s.id)
  await openSession(page, s.id)
  const button = page.locator('[data-shell-button]')
  budget(STEP_MS)
  await expect(button).toHaveAttribute('aria-pressed', 'false')

  // Pressed: the shell shows. A line is run in it, and one more typed and not entered.
  await button.click()
  await shellReady(page)
  budget(3 * STEP_MS)
  await expect(button).toHaveAttribute('aria-pressed', 'true')
  await page.keyboard.type('kept=42; echo ran-$kept\n')
  await expect.poll(() => sockets[0]?.text ?? '', { timeout: STEP_MS }).toContain('ran-42')
  await page.keyboard.type('echo typed-$kept')
  await expect.poll(() => sockets[0]!.text, { message: 'the shell has the line typed', timeout: STEP_MS }).toContain('typed-$kept')

  // Pressed again: hidden, the editor folded to its strip as "Terminal only" folds it.
  budget(4 * STEP_MS)
  await button.click()
  await expect(area(page)).toHaveAttribute('data-editor-area', 'folded')
  await expect(page.locator('[data-editor-shell-pane]')).toHaveCount(0)
  await expect(button).toHaveAttribute('aria-pressed', 'false')
  await expect(button).toHaveAccessibleName('Shell')

  // Pressed again: the same shell, the cursor in it, what it printed and the line typed still there; the line runs as it is entered.
  budget(5 * STEP_MS)
  await button.click()
  await expect(area(page)).toHaveAttribute('data-editor-area', 'open')
  await expect(shellTab(page)).toHaveAttribute('data-editor-shell-active', '')
  await shellReady(page)
  await expect(button).toHaveAttribute('aria-pressed', 'true')
  await expect.poll(() => sockets[1]?.text ?? '', { timeout: STEP_MS }).toContain('ran-42')
  expect(sockets[1]!.text, 'not entered yet').not.toContain('typed-42')
  await page.keyboard.press('Enter')
  await expect.poll(() => sockets[1]!.text, { timeout: STEP_MS }).toContain('typed-42')

  // The Shell tab's own press is no toggle: the shell stays, the cursor in it.
  budget(2 * STEP_MS)
  await shellTab(page).getByRole('button').click()
  await expect(shellKeys(page)).toBeFocused()
  await expect(area(page)).toHaveAttribute('data-editor-area', 'open')
})

test('hidden, the Shell puts back what it covered (#1285): the file in front, the editor open; an editor that was folded, folded', async ({ page, api, state }) => {
  const s = await launch(api, state.root, 'e2e shell covers', 'shell-covers')
  const sockets = shellSockets(page, s.id)
  await openSession(page, s.id)
  const button = page.locator('[data-shell-button]')
  const file = area(page).locator(`[data-editor-tab="file:${join(s.cwd, 'orders.go')}"]`)
  budget(STEP_MS)
  await showView(page, 'explorer')
  await page.locator(`[data-files-mode] [data-file-node="${join(s.cwd, 'orders.go')}"]`).click()
  await expect(file).toHaveAttribute('data-editor-tab-active', '')

  // Over the file: hidden, the file is in front again, the Shell's tab behind it and its pane kept.
  await button.click()
  await shellReady(page)
  budget(7 * STEP_MS)
  await button.click()
  await expect(file).toHaveAttribute('data-editor-tab-active', '')
  await expect(area(page)).toHaveAttribute('data-editor-area', 'open')
  await expect(area(page).locator('.monaco-editor .view-lines')).toContainText('package api')
  await expect(agentKeys(page), 'the cursor in the agent, not in the file that came back').toBeFocused()
  await expect(page.locator('[data-editor-shell-pane]')).toHaveCount(1)
  await expect(page.locator('[data-editor-shell-pane]')).toBeHidden()
  await expect(button).toHaveAttribute('aria-pressed', 'false')
  await button.click()
  await shellReady(page)
  expect(sockets.length, 'the same shell, on the same connection').toBe(1)
  expect(sockets[0]!.closed).toBe(false)

  // Over a folded editor, the file parked in its strip: hidden, it is folded again, and brought back it shows the file.
  budget(6 * STEP_MS)
  await button.click()
  await expect(file).toHaveAttribute('data-editor-tab-active', '')
  await page.locator('[data-editor-fold]').click()
  await expect(area(page)).toHaveAttribute('data-editor-area', 'folded')
  await button.click()
  await expect(shellTab(page)).toHaveAttribute('data-editor-shell-active', '')
  await button.click()
  await expect(page.locator('[data-editor-folded] [data-editor-count]')).toHaveText('1 file open')
  await expect(button).toHaveAttribute('aria-pressed', 'false')
  await page.locator('[data-editor-unfold]').click()
  await expect(file).toHaveAttribute('data-editor-tab-active', '')
})

test("hidden by the button, the Shell leaves the cursor in the agent (#1285): what is typed next is the agent's, never the page's keys", async ({ page, api, state }) => {
  const s = await launch(api, state.root, 'e2e shell cursor', 'shell-cursor')
  const sockets = shellSockets(page, s.id)
  const inputs = agentInputs(page, s.id)
  /** What the stub agent was given, as it writes it down. */
  const given = async () => {
    const file = join(state.home, '.stub-sessions', `${(await api.session(s.id)).agentSession?.id ?? ''}.txt`)
    return existsSync(file) ? readFileSync(file, 'utf8') : ''
  }
  await openSession(page, s.id)
  const button = page.locator('[data-shell-button]')
  await button.click()
  await shellReady(page)
  budget(5 * STEP_MS)
  await page.keyboard.type('echo in-shell-$((6*7))\n')
  await expect.poll(() => sockets[0]?.text ?? '', { timeout: STEP_MS }).toContain('in-shell-42')
  await button.click()
  await expect(area(page)).toHaveAttribute('data-editor-area', 'folded')
  await expect(agentKeys(page)).toBeFocused()
  // Typed with no click. S is the page's Share and X its Stop: neither opens.
  await page.keyboard.type('sx typed next\n')
  await expect.poll(given, { timeout: STEP_MS }).toContain('sx typed next')
  await expect(page.getByRole('dialog')).toHaveCount(0)

  // By the keyboard: the Enter that presses the button is the button's, and the agent is given the next key alone.
  await button.focus()
  await page.keyboard.press('Enter')
  await shellReady(page)
  budget(3 * STEP_MS)
  const before = inputs.text.length
  await button.focus()
  await page.keyboard.press('Enter')
  await expect(area(page)).toHaveAttribute('data-editor-area', 'folded')
  await expect(agentKeys(page)).toBeFocused()
  await page.keyboard.press('z')
  await expect.poll(() => inputs.text.slice(before), { timeout: STEP_MS }).toBe('z')

  // An agent that does not show, its terminal collapsed under a file, is not brought back for it: the cursor stays on the button.
  budget(5 * STEP_MS)
  await showView(page, 'explorer')
  await page.locator(`[data-files-mode] [data-file-node="${join(s.cwd, 'orders.go')}"]`).click()
  const file = area(page).locator(`[data-editor-tab="file:${join(s.cwd, 'orders.go')}"]`)
  await expect(file).toHaveAttribute('data-editor-tab-active', '')
  await page.locator('[data-editor-collapse-terminal]').click()
  await expect(page.locator('[data-terminal-slot]')).toHaveAttribute('data-terminal-slot', 'folded')
  await button.click()
  await shellReady(page)
  await button.click()
  await expect(file).toHaveAttribute('data-editor-tab-active', '')
  await expect(page.locator('[data-terminal-slot]')).toHaveAttribute('data-terminal-slot', 'folded')
  await expect(button).toBeFocused()
})

/**
 * The session's answers to the page's reads of `path` held on their way to the page while `on`, every other frame handed through: a
 * FILE frame is 0x06, the request's 8 bytes, the header's length and the header (docs/protocol.md). `held` is what waits, each one
 * handed over by `release`. Made before the page loads.
 */
async function holdReads(page: Page, id: string, path: string) {
  const reads = { on: false, held: [] as Array<() => void>, release: () => reads.held.splice(0).forEach((hand) => hand()) }
  await page.routeWebSocket(
    (url) => url.pathname === `/ws/sessions/${id}`,
    (ws) => {
      ws.connectToServer().onMessage((m) => {
        const file = typeof m !== 'string' && m[0] === 0x06 ? (JSON.parse(m.subarray(13, 13 + m.readUInt32BE(9)).toString('utf8')) as { path?: string }) : null
        if (reads.on && file?.path === path) reads.held.push(() => ws.send(m))
        else ws.send(m)
      })
    },
  )
  return reads
}

/** What the page says of a file's read it gave up (requestFile, web/app/utils/transport/base.ts): the words its deadline's timer carries. */
const READ_GIVEN_UP = 'file request timed out'

/**
 * The page's deadline for a file's read never comes: a timer that would give a read up (its callback says READ_GIVEN_UP) is kept and
 * never fired, and every other timer of the page is left as it is, whatever its length. A read the test holds (holdReads) then waits as
 * long as the test's own steps take, a shell's first connection on a loaded machine among them: the product's bound is not the test's.
 * `held` counts the reads' deadlines kept and not yet cleared, nothing else: none where the page words or times a read's end another
 * way, which fails the case that counts on this and says why. Made before the page loads.
 */
async function noReadDeadline(page: Page) {
  await page.addInitScript((words) => {
    const setTimeout = window.setTimeout.bind(window)
    const clearTimeout = window.clearTimeout.bind(window)
    const held = new Set<number>()
    let id = 1 << 30
    window.setTimeout = ((fn: TimerHandler, ms?: number, ...a: unknown[]) => {
      if (typeof fn !== 'function' || !String(fn).includes(words)) return setTimeout(fn, ms, ...a)
      held.add(++id)
      return id
    }) as typeof window.setTimeout
    window.clearTimeout = ((t?: number) => {
      if (t !== undefined && held.delete(t)) return
      clearTimeout(t)
    }) as typeof window.clearTimeout
    window.__readDeadlines = { held: () => held.size }
  }, READ_GIVEN_UP)
}

test("a plan's preview whose read lands after the Shell over it was hidden leaves the cursor in the agent (#1285)", async ({ page, api, state }) => {
  const s = await launch(api, state.root, 'e2e shell plan', 'shell-plan')
  const plan = join(state.home, '.claude', 'plans', 'plan.md')
  await noReadDeadline(page)
  const reads = await holdReads(page, s.id, plan)
  const inputs = agentInputs(page, s.id)
  await openSession(page, s.id)
  budget(LONG_MS + 5 * STEP_MS)
  await agentKeys(page).focus()
  await page.keyboard.type('stub plan\n')
  await expect.poll(async () => (await api.session(s.id)).attention?.plan, { timeout: LONG_MS, message: 'the approval names the plan' }).toBe(plan)
  reads.on = true
  await page.locator('[data-quick-reply] [data-quick-reply-plan-preview]').click()
  const tab = area(page).locator(`[data-editor-tab="file:${plan}"]`)
  await expect(tab).toHaveAttribute('data-editor-tab-active', '')
  await expect.poll(() => reads.held.length, { timeout: STEP_MS, message: "the session has answered the plan's read" }).toBe(1)
  // The read waits on the test alone from here: its deadline is kept, and only a read's deadline is counted.
  expect(await page.evaluate(() => window.__readDeadlines.held()), "the page's deadline for the plan's read is kept").toBeGreaterThan(0)

  const button = page.locator('[data-shell-button]')
  await button.click()
  await shellReady(page)
  await button.click()
  budget(5 * STEP_MS)
  await expect(tab).toHaveAttribute('data-editor-tab-active', '')
  await expect(page.locator('[data-editor-state]')).toHaveAttribute('data-editor-state', 'loading')
  await expect(agentKeys(page)).toBeFocused()
  const before = inputs.text.length
  reads.release()
  await expect(area(page).locator('[data-md-preview] h1')).toHaveText('Plan')
  // The preview takes the focus as it is made, before its words are drawn: by now it would have it.
  await expect(agentKeys(page)).toBeFocused()
  await page.keyboard.press('z')
  await expect.poll(() => inputs.text.slice(before), { timeout: STEP_MS }).toBe('z')
})

/**
 * Enter pressed on `on` and held: the cursor where `arrived` waits for it, then three of the key's repeats there (a key already down is
 * sent again as one), the key let go, and z. All that `sent` was given of it is the z.
 */
async function holdEnter(page: Page, on: Locator, arrived: () => Promise<void>, sent: { text: string }) {
  budget(3 * STEP_MS)
  await on.focus()
  const before = sent.text.length
  await page.keyboard.down('Enter')
  await arrived()
  for (let i = 0; i < 3; i++) await page.keyboard.down('Enter')
  await page.keyboard.up('Enter')
  await page.keyboard.press('z')
  await expect.poll(() => sent.text.slice(before), { timeout: STEP_MS }).toBe('z')
}

test('the key that presses Shell types nothing where the cursor goes, however long it is held (#1285)', async ({ page, api, state }) => {
  const s = await launch(api, state.root, 'e2e shell held key', 'shell-held-key')
  const agent = agentInputs(page, s.id)
  const shell = agentInputs(page, s.id, '/shell')
  const sockets = shellSockets(page, s.id)
  await openSession(page, s.id)
  const button = page.locator('[data-shell-button]')
  const inShell = () => shellReady(page)
  const inAgent = () => expect(agentKeys(page)).toBeFocused()
  await holdEnter(page, button, inShell, shell)
  // A line left at the prompt is not run by the press that shows the shell again.
  budget(2 * STEP_MS)
  await page.keyboard.press('Backspace')
  await page.keyboard.type('echo ran-$((6*7))')
  await expect.poll(() => sockets[0]?.text ?? '', { timeout: STEP_MS }).toContain('echo ran-')
  await holdEnter(page, button, inAgent, agent)
  await holdEnter(page, button, inShell, shell)
  expect(sockets.map((x) => x.text).join('')).not.toContain('ran-42')
  // The Shell's tab, over a file.
  await openByPath(page)
  await holdEnter(page, shellTab(page).getByRole('button'), inShell, shell)

  // Where the cursor stays on the button, its agent collapsed, the key held is one press still.
  budget(5 * STEP_MS)
  await page.locator('[data-editor-collapse-terminal]').click()
  await expect(page.locator('[data-terminal-slot]')).toHaveAttribute('data-terminal-slot', 'folded')
  await button.focus()
  await page.keyboard.down('Enter')
  await expect(button).toHaveAttribute('aria-pressed', 'false')
  await page.keyboard.down('Enter')
  await page.keyboard.up('Enter')
  await expect(button).toBeFocused()
  await expect(button).toHaveAttribute('aria-pressed', 'false')
  await page.keyboard.press('Enter')
  await expect(button, 'the next press is a press').toHaveAttribute('aria-pressed', 'true')
})

type HeldPage = { __welcomeHeld?: boolean; __releaseWelcome: () => void; __holdWelcome: () => void }

/** The session's page loaded with the seam that holds a connection's welcome in it (holdWelcome), and orders.go open in its editor: the file's tab id. */
async function openWithFile(page: Page, s: { id: string; cwd: string }): Promise<string> {
  await page.addInitScript(holdWelcome)
  await page.goto(`/sessions/${s.id}`)
  await page.evaluate(() => (window as unknown as HeldPage).__releaseWelcome())
  await firstDraw(page.locator('[data-more-button]'))
  await connected(page)
  await openByPath(page)
  return `file:${join(s.cwd, 'orders.go')}`
}
/** orders.go opened by its path in the palette, which asks the session nothing: the same with its connection held. */
async function openByPath(page: Page) {
  budget(6 * STEP_MS)
  await page.keyboard.press('Alt+/')
  const palette = page.locator('[data-palette]')
  await palette.locator('input[data-palette-input]').fill(':orders.go')
  await expect(palette.locator('[data-palette-group="open"] [data-palette-row]').first()).toContainText('orders.go')
  await page.keyboard.press('ArrowDown')
  await page.keyboard.press('Enter')
  await expect(palette).toBeHidden()
  await expect(area(page).locator('[data-editor-tab$="/orders.go"]')).toHaveAttribute('data-editor-tab-active', '')
}
/**
 * Away to a page that shows no session, and back inside the app, which keeps the session's tabs until its terminal has connected: the
 * connection held before its welcome, the tabs not back yet.
 */
async function returnHeld(page: Page, id: string) {
  budget(6 * STEP_MS)
  await page.locator('a[href="/crews"]').first().click()
  await expect(page).toHaveURL(/\/crews$/)
  await page.evaluate(() => (window as unknown as HeldPage).__holdWelcome())
  await page.locator(`[data-sidebar-row="s:${id}"] a[href]`).first().click()
  await expect.poll(() => page.evaluate(() => !!(window as unknown as HeldPage).__welcomeHeld), { timeout: STEP_MS }).toBe(true)
  await expect(page.locator('[data-shell-button]')).toHaveAttribute('aria-pressed', 'false')
  await expect(area(page), 'the tabs are not back yet').toHaveCount(0)
}
/**
 * The welcome let through and the agent's terminal connected, with its Reconnect where a loaded machine took longer over the steps before
 * than the page waits for a welcome (the click given to the button: a pointer does not reach it under a collapsed terminal). The Shell's
 * own connection, held too, may have a Reconnect of its own by then: it is left as it is, and no step after asks the shell for anything.
 */
async function letIn(page: Page) {
  await page.evaluate(() => (window as unknown as HeldPage).__releaseWelcome())
  const again = page.locator('[data-session-agent]').getByRole('button', { name: 'Reconnect', exact: true })
  budget(2 * STEP_MS)
  await expect(page.locator('[data-transport-state="open"]').or(again)).toHaveCount(1)
  if (await again.count()) await again.dispatchEvent('click')
  await connected(page)
}

test('the Shell shown and hidden before the terminal has connected stays hidden as the tabs of before come back (#1285)', async ({ page, api, state }) => {
  const s = await launch(api, state.root, 'e2e shell return', 'shell-return')
  const id = await openWithFile(page, s)
  await returnHeld(page, s.id)
  budget(5 * STEP_MS)
  const button = page.locator('[data-shell-button]')
  await button.click()
  await expect(shellTab(page)).toHaveAttribute('data-editor-shell-active', '')
  await button.click()
  await expect(area(page)).toHaveAttribute('data-editor-area', 'folded')
  await expect(page.locator('[data-editor-folded-tab]')).toHaveCount(0)

  await letIn(page)
  budget(3 * STEP_MS)
  await expect(page.locator(`[data-editor-folded-tab="${id}"]`), 'the file is back, in the folded strip').toBeVisible()
  await expect(area(page)).toHaveAttribute('data-editor-area', 'folded')
  await expect(button).toHaveAttribute('aria-pressed', 'false')
})

test('what was done before the terminal has connected holds as the tabs of before come back (#1285): the Shell shown, the terminal collapsed or brought back', async ({ page, api, state }) => {
  const s = await launch(api, state.root, 'e2e shell meanwhile', 'shell-meanwhile')
  const id = await openWithFile(page, s)
  const button = page.locator('[data-shell-button]')
  const file = area(page).locator(`[data-editor-tab="${id}"]`)
  const slot = page.locator('[data-terminal-slot]')
  const collapse = page.locator('[data-editor-collapse-terminal]')

  // The Shell shown and hidden over the file, opened again by its path: the close of the last file leaves the Shell in front.
  await returnHeld(page, s.id)
  await openByPath(page)
  budget(5 * STEP_MS)
  await button.click()
  await expect(shellTab(page)).toHaveAttribute('data-editor-shell-active', '')
  await button.click()
  await expect(file).toHaveAttribute('data-editor-tab-active', '')
  await letIn(page)
  budget(3 * STEP_MS)
  await area(page).locator(`[data-editor-close="${id}"]`).click()
  await expect(file).toHaveCount(0)
  await expect(shellTab(page), 'the Shell, shown meanwhile, is what the last file leaves').toHaveAttribute('data-editor-shell-active', '')

  // The terminal collapsed under the Shell: it stays collapsed as the file comes back behind it.
  await openByPath(page)
  await expect(slot).toHaveAttribute('data-terminal-slot', 'open')
  await returnHeld(page, s.id)
  budget(4 * STEP_MS)
  await button.click()
  await collapse.click()
  await expect(slot).toHaveAttribute('data-terminal-slot', 'folded')
  await letIn(page)
  budget(3 * STEP_MS)
  await expect(file).toHaveCount(1)
  await expect(shellTab(page)).toHaveAttribute('data-editor-shell-active', '')
  await expect(slot, 'collapsed meanwhile, it stays collapsed').toHaveAttribute('data-terminal-slot', 'folded')

  // Left collapsed, brought back meanwhile: it stays.
  await returnHeld(page, s.id)
  budget(6 * STEP_MS)
  await button.click()
  await collapse.click()
  await expect(slot).toHaveAttribute('data-terminal-slot', 'folded')
  await collapse.click()
  await expect(slot).toHaveAttribute('data-terminal-slot', 'open')
  await letIn(page)
  budget(2 * STEP_MS)
  await expect(file).toHaveCount(1)
  await expect(slot, 'brought back meanwhile, it stays').toHaveAttribute('data-terminal-slot', 'open')
})

test("the Shell button's tooltip says what a press does (#1285): open, with its key, and hide, with none, while the shell shows", async ({ page, api, state }) => {
  const s = await launch(api, state.root, 'e2e shell tooltip', 'shell-tooltip')
  await openSession(page, s.id)
  const button = page.locator('[data-shell-button]')
  // The box drawn, and the role reka keeps on a copy of its words for the button's description (tooltips.spec.ts).
  const role = page.getByRole('tooltip', { includeHidden: true })
  const tip = page.locator('[data-slot="content"]').filter({ has: role })
  /** The pointer off the button until the last tooltip is gone (a closing one is still drawn through its animation), then on it. */
  const says = async (words: string, keys: string[]) => {
    budget(4 * STEP_MS)
    await page.locator('[data-session-title]').hover()
    await expect(role).toHaveCount(0)
    await button.hover()
    await expect(tip).toBeVisible()
    await expect(tip.locator('[data-slot="text"]')).toHaveText(words)
    await expect(tip.locator('[data-slot="kbds"] > *')).toHaveText(keys)
  }
  await says('Open your shell here', ['Ctrl', '`'])
  await button.click()
  await shellReady(page)
  await says('Hide your shell', [])
  await button.click()
  budget(STEP_MS)
  await expect(area(page)).toHaveAttribute('data-editor-area', 'folded')
  await says('Open your shell here', ['Ctrl', '`'])
})

test('exit ends the shell: Shell ended. and Start again, which starts a new one in the same folder', async ({ page, api, state }) => {
  const s = await launch(api, state.root, 'e2e shell exit', 'shell-exit')
  const sockets = shellSockets(page, s.id)
  await page.goto(`/sessions/${s.id}`)
  await connected(page)
  await page.locator('[data-shell-button]').click()
  await shellReady(page)
  await page.keyboard.type('exit\n')
  const ended = page.locator('[data-shell-ended]')
  await expect(ended).toBeVisible({ timeout: 15_000 })
  await expect(ended).toHaveText(/^\s*Shell ended\.\s*Start again\s*$/)
  await expect(shellTab(page)).toBeVisible()
  await ended.getByRole('button', { name: 'Start again' }).click()
  await shellReady(page)
  await page.keyboard.type('echo again-$((7*6)); printf "in:%s\\n" "$(pwd -P)"\n')
  await expect.poll(() => sockets[1]?.text ?? '', { timeout: 15_000 }).toContain('again-42')
  await expect.poll(() => sockets[1]?.text ?? '').toContain(`in:${realpathSync(s.cwd)}`)
})

test('Ctrl+` from the agent opens the Shell with the cursor in it and from the shell goes back to the agent, the editor above or beside', async ({ page, api, state }) => {
  const s = await launch(api, state.root, 'e2e shell key', 'shell-key')
  await page.goto(`/sessions/${s.id}`)
  await connected(page)
  await expect(agentKeys(page)).toBeFocused({ timeout: 30_000 })
  await page.keyboard.press('Control+Backquote')
  await shellReady(page)
  // Stacked: the shell above the agent.
  await expect(page.locator('[data-editor-column]')).toHaveAttribute('data-editor-layout', 'stacked')
  const above = async () => {
    const shell = (await page.locator('[data-editor-shell-pane]').boundingBox())!
    const agent = (await page.locator('[data-session-agent]').boundingBox())!
    return { stacked: shell.y + shell.height <= agent.y + 1, side: shell.x + shell.width <= agent.x + 1 }
  }
  expect((await above()).stacked, 'the shell above the agent').toBe(true)
  await page.keyboard.press('Control+Backquote')
  await expect(agentKeys(page)).toBeFocused()
  await page.keyboard.press('Control+Backquote')
  await expect(shellKeys(page)).toBeFocused()

  // Beside: the editor's other layout, the shell sized to its pane.
  await page.locator('[data-editor-layout-switch]').click()
  await expect(page.locator('[data-editor-column]')).toHaveAttribute('data-editor-layout', 'side')
  await expect.poll(async () => (await above()).side, { message: 'the shell beside the agent, on its left' }).toBe(true)
  const host = page.locator('[data-editor-shell-pane] .terminal-host')
  await expect.poll(async () => Number(await host.getAttribute('data-cols'))).toBeGreaterThan(0)
  await expect(page.locator('[data-editor-shell-pane]')).toBeVisible()
  await page.locator('[data-editor-layout-switch]').click()
  await expect(page.locator('[data-editor-column]')).toHaveAttribute('data-editor-layout', 'stacked')
})

test("on a phone the Shell is More's, beside Files, the name keeping its room; it opens the editor above the agent, the Shell tab first", async ({ page, api, state }) => {
  const s = await launch(api, state.root, 'e2e shell phone', 'shell-phone')
  await page.setViewportSize({ width: 390, height: 844 })
  await page.goto(`/sessions/${s.id}`)
  await connected(page)
  await expect(page.locator('[data-shell-button]')).toBeHidden()
  await page.locator('[data-more-button]').click()
  const menu = page.getByRole('menu')
  await expect.poll(() => menu.getByRole('menuitem').allTextContents()).toEqual(expect.arrayContaining(['Files', 'Shell', 'Share']))
  const items = await menu.getByRole('menuitem').allTextContents()
  expect(items.indexOf('Shell'), 'Shell right after Files').toBe(items.indexOf('Files') + 1)
  await menu.getByRole('menuitem', { name: 'Shell' }).click()
  await expect(page.getByRole('menu')).toHaveCount(0)
  await expect(area(page)).toBeVisible()
  await shellFirst(page)
  // The cursor in the shell once the menu has gone, not back on More's button.
  await shellReady(page)
  // The agent folds to its bar under the editor, as for a file on a phone.
  const bar = (await page.locator('[data-terminal-bar]').boundingBox())!
  const shell = (await page.locator('[data-editor-shell-pane]').boundingBox())!
  expect(shell.y + shell.height, 'the editor above the agent').toBeLessThanOrEqual(bar.y + 1)
})

test("on a phone More's Shell is the same toggle (#1285): it hides the shell that shows, the agent back in front, and shows it again, the item saying which", async ({ page, api, state }) => {
  const s = await launch(api, state.root, 'e2e shell phone toggle', 'shell-phone-toggle')
  const shell = agentInputs(page, s.id, '/shell')
  await page.setViewportSize({ width: 390, height: 844 })
  await openSession(page, s.id)
  /** More opened, its one item for the shell saying `label`, and that item pressed. */
  const pressShell = async (label: string) => {
    budget(2 * STEP_MS)
    await page.locator('[data-more-button]').click()
    const item = page.getByRole('menu').getByRole('menuitem').filter({ hasText: /shell/i })
    await expect(item).toHaveText([label])
    await item.click()
    await expect(page.getByRole('menu')).toHaveCount(0)
  }
  await pressShell('Shell')
  await shellReady(page)
  budget(STEP_MS)
  await expect(page.locator('[data-terminal-slot]')).toHaveAttribute('data-terminal-slot', 'folded')

  // Hidden: the editor is its strip, the agent has the column, and the cursor is back on More's button as after any item of it.
  await pressShell('Hide shell')
  budget(3 * STEP_MS)
  await expect(area(page)).toHaveAttribute('data-editor-area', 'folded')
  await expect(page.locator('[data-terminal-slot]')).toHaveAttribute('data-terminal-slot', 'open')
  await expect(page.locator('[data-more-button]')).toBeFocused()

  await pressShell('Shell')
  budget(STEP_MS)
  await expect(area(page)).toHaveAttribute('data-editor-area', 'open')
  await shellReady(page)

  // The item chosen with Enter, held: it types nothing in the shell once the menu has handed it the cursor.
  await pressShell('Hide shell')
  budget(2 * STEP_MS)
  await page.locator('[data-more-button]').click()
  const item = page.getByRole('menu').getByRole('menuitem').filter({ hasText: /shell/i })
  await expect(item).toHaveText(['Shell'])
  await holdEnter(page, item, () => shellReady(page), shell)
})

test('a page through a control link has no Shell, and Ctrl+` there does nothing', async ({ page, browser, api, state }) => {
  const s = await launch(api, state.root, 'e2e shell link', 'shell-link')
  const { token } = await api.ok<{ token: string }>('POST', `/api/sessions/${s.id}/links`, { role: 'control' })
  const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 } })
  await ctx.addInitScript(() => localStorage.setItem('conductor.displayName', 'Ada'))
  try {
    const guest = await ctx.newPage()
    const asked: string[] = []
    guest.on('request', (r) => {
      if (SHELL_URL.test(r.url())) asked.push(r.url())
    })
    await guest.goto(`/join/${token}`)
    await guest.getByRole('button', { name: 'Join session' }).click()
    await expect(guest.locator('[data-transport-state]').first()).toHaveAttribute('data-transport-state', 'open', { timeout: 15_000 })
    await expect(guest.locator('.terminal-host .xterm-helper-textarea').first()).toBeFocused({ timeout: 15_000 })
    await guest.keyboard.press('Control+Backquote')
    await guest.locator('body').press('Control+Backquote')
    await expect(guest.locator('[data-shell-button]')).toHaveCount(0)
    await expect(guest.locator('[data-editor-shell-tab]')).toHaveCount(0)
    await expect(guest.locator('[data-editor-area]')).toHaveCount(0)
    expect(asked, 'the guest page asks for no shell').toEqual([])
    // The operator's page meanwhile has it.
    await page.goto(`/sessions/${s.id}`)
    await connected(page)
    await expect(page.locator('[data-shell-button]')).toBeVisible()
  } finally {
    await ctx.close()
  }
})

test('an ended session has no Shell: the tab goes, the button goes, and Ctrl+` does nothing', async ({ page, api, state }) => {
  const s = await launch(api, state.root, 'e2e shell ended', 'shell-ended')
  await page.goto(`/sessions/${s.id}`)
  await connected(page)
  await page.locator('[data-shell-button]').click()
  await shellReady(page)
  await api.stopSession(s.id)
  await expect(page.locator('[data-session-ended]')).toBeVisible({ timeout: 15_000 })
  await expect(shellTab(page)).toHaveCount(0)
  await expect(page.locator('[data-shell-button]')).toHaveCount(0)
  await expect(area(page)).toHaveCount(0)
  await page.locator('body').press('Control+Backquote')
  await expect(area(page)).toHaveCount(0)
})

test('a session hosted from another machine has no Shell, and Ctrl+` there does nothing', async ({ page, api, state }) => {
  const logFile = join(state.root, `shell-host-${randomUUID()}.log`)
  const log = openSync(logFile, 'a')
  const name = hostedName('shell-hosted')
  const bash = stubBash()
  const host = spawn(serverBinary(), ['host', '--server', state.baseURL, '--token', state.hostToken, '--host-name', 'studio', '--name', name, '--agent', 'claude', '--cwd', state.home, '--relay-only', '--no-local', '--', bash.command, stubPath, '--session-id', randomUUID()], {
    env: { PATH: bash.path, LANG: 'C.UTF-8', HOME: state.home, STUB_IDENTITY: 'claude', STUB_REPORT: 'plain' },
    stdio: ['ignore', log, log],
  })
  try {
    const hosted = await hostedSession(api, logFile, name)
    const asked: string[] = []
    page.on('request', (r) => {
      if (SHELL_URL.test(r.url())) asked.push(r.url())
    })
    await page.goto(`/sessions/${hosted.id}`)
    await connected(page)
    await expect(page.locator('[data-share-button]')).toBeVisible()
    await expect(page.locator('[data-shell-button]')).toHaveCount(0)
    await page.locator('body').press('Control+Backquote')
    await expect(area(page)).toHaveCount(0)
    expect(asked, 'no shell asked for a hosted session').toEqual([])
  } finally {
    await endHosted(api, name, host)
    closeSync(log)
  }
})

test('keys typed while the shell starts go nowhere; the cursor goes to the shell once it is up, unless the person went back to the agent', async ({ page, api, state }) => {
  const s = await launch(api, state.root, 'e2e shell start', 'shell-start')
  const inputs = agentInputs(page, s.id)
  const sockets = shellSockets(page, s.id)
  const round = await holdStarts(page)
  const start = round(0)
  await page.goto(`/sessions/${s.id}`)
  await connected(page)
  await expect(agentKeys(page)).toBeFocused({ timeout: 30_000 })
  await page.keyboard.press('Control+Backquote')
  await start.askedFor
  const pane = page.locator('[data-editor-shell-pane] [data-shell-state]')
  await expect(pane).toHaveAttribute('data-shell-state', 'starting')
  await expect(pane, 'the pane holds the cursor while the shell starts').toBeFocused()
  const before = inputs.count
  // Letters the page's keys take (G S Settings, T the fold, X Stop, S Share) and a line for the agent: none reaches anything.
  await page.keyboard.type('gstx echo held\n')
  expect(inputs.count, 'nothing typed into the agent').toBe(before)
  await expect(page).toHaveURL(new RegExp(`/sessions/${s.id}$`))
  await expect(page.getByRole('dialog')).toHaveCount(0)
  await expect(area(page)).toHaveAttribute('data-editor-area', 'open')
  start.release()
  await shellReady(page)
  expect(sockets[0]?.text ?? '', 'nothing typed into the shell').not.toContain('held')

  // Asked again while it starts, then back to the agent: the cursor stays in the agent once the shell is up.
  const again = round(1)
  await page.locator('[data-editor-fold]').click()
  await page.locator('[data-editor-folded-shell]').click()
  await again.askedFor
  await expect(pane).toBeFocused()
  await page.keyboard.press('Control+Backquote')
  await expect(agentKeys(page)).toBeFocused()
  again.release()
  await expect(shellTerminal(page)).toHaveAttribute('data-welcomed', 'true', { timeout: 30_000 })
  await expect(agentKeys(page), 'the agent keeps the cursor its person chose').toBeFocused()
})

test("Ctrl+` from the shell brings the agent back when it is folded away, on a phone and collapsed on a desktop, and puts the cursor in it", async ({ page, api, state }) => {
  const s = await launch(api, state.root, 'e2e shell back', 'shell-back')
  await page.goto(`/sessions/${s.id}`)
  await connected(page)
  await page.locator('[data-shell-button]').click()
  await shellReady(page)
  // Collapsed: the agent is a bar under the editor; the key ends the collapse and the agent takes the cursor.
  await page.locator('[data-editor-collapse-terminal]').click()
  await expect(page.locator('[data-terminal-slot]')).toHaveAttribute('data-terminal-slot', 'folded')
  await shellKeys(page).focus()
  await page.keyboard.press('Control+Backquote')
  await expect(page.locator('[data-terminal-slot]')).toHaveAttribute('data-terminal-slot', 'open')
  await expect(agentKeys(page)).toBeFocused()

  // A phone: the editor takes the column and the agent is its bar; the key folds the editor to its strip, the agent in front.
  await page.setViewportSize({ width: 390, height: 844 })
  await page.keyboard.press('Control+Backquote')
  await shellReady(page)
  await expect(page.locator('[data-terminal-slot]')).toHaveAttribute('data-terminal-slot', 'folded')
  await page.keyboard.press('Control+Backquote')
  await expect(page.locator('[data-editor-folded]')).toBeVisible()
  await expect(page.locator('[data-terminal-slot]')).toHaveAttribute('data-terminal-slot', 'open')
  await expect(agentKeys(page)).toBeFocused()
})

test("Ctrl+` opens the Shell after an editor's list of suggestions was shown and closed", async ({ page, api, state }) => {
  const s = await launch(api, state.root, 'e2e shell suggest', 'shell-suggest')
  const file = join(s.cwd, 'orders.go')
  await page.goto(`/sessions/${s.id}`)
  await connected(page)
  await showView(page, 'explorer')
  await page.locator(`[data-files-mode] [data-file-node="${file}"]`).click()
  const lines = area(page).locator('.monaco-editor .view-lines')
  await expect(lines).toContainText('package api', { timeout: 30_000 })
  await lines.click()
  await page.keyboard.press('Control+End')
  await page.keyboard.type('pa')
  await page.keyboard.press('Control+Space')
  // The editor's list of suggestions shown, then closed: the editor keeps it in the page, hidden, for the next time.
  const suggest = area(page).locator('.monaco-editor .suggest-widget')
  await expect(suggest).toBeVisible()
  await page.keyboard.press('Escape')
  await expect(suggest).toBeHidden()
  await expect.poll(() => suggest.locator('[role="listbox"]').count(), { message: 'the closed list is still in the page: what the key must not take for an open one' }).toBeGreaterThan(0)
  await page.keyboard.press('Control+Backquote')
  await expect(shellTab(page)).toHaveAttribute('data-editor-shell-active', '')
  await shellReady(page)
})

test("Ctrl+` while a file's save dialog is open does nothing, and Save saves that file's edits", async ({ page, api, state }) => {
  const s = await launch(api, state.root, 'e2e shell save', 'shell-save')
  const file = join(s.cwd, 'orders.go')
  await page.goto(`/sessions/${s.id}`)
  await connected(page)
  await showView(page, 'explorer')
  await page.locator(`[data-files-mode] [data-file-node="${file}"]`).click()
  const tab = area(page).locator(`[data-editor-tab="file:${file}"]`)
  await expect(tab).toHaveAttribute('data-editor-tab-active', '')
  const lines = area(page).locator('.monaco-editor .view-lines')
  await expect(lines).toContainText('package api', { timeout: 30_000 })
  await lines.click()
  await page.keyboard.press('Control+End')
  await page.keyboard.type('// edited\n')
  await expect(tab.locator('[data-editor-dirty]')).toHaveCount(1)
  await tab.locator('[data-editor-close]').click()
  const prompt = page.locator('[role="dialog"]', { hasText: 'Save orders.go?' })
  await expect(prompt).toBeVisible()
  await page.keyboard.press('Control+Backquote')
  await expect(prompt).toBeVisible()
  await expect(tab).toHaveAttribute('data-editor-tab-active', '')
  await expect(shellTab(page)).not.toHaveAttribute('data-editor-shell-active', '')
  await prompt.locator('[data-editor-close-save]').click()
  await expect(prompt).toHaveCount(0)
  await expect.poll(() => readFileSync(file, 'utf8'), { timeout: 15_000 }).toContain('// edited')
  await expect(tab).toHaveCount(0)
})
