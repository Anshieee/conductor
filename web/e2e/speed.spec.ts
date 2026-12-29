import { mkdirSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import type { CDPSession, Page } from '@playwright/test'
import { budget, firstTurn, launch, LONG_MS, openSession, say, STEP_MS, toChat, turnWith } from './chat-fixtures'
import { dayPage, expect, test, type Session } from './fixtures'
import { ownServer, type OwnServer } from './own-server'

// How long an opening and a key take with thirty sessions running, on two builds side by side (`make speed-check`, #1396): the
// measure alone. scripts/speed_check.py builds the two, runs this and judges the times it writes; nothing here fails for a slow page.
// Every time is taken inside the page, from the event's own timeStamp to the end of the frame that shows what it asked for.

const BINS = { base: process.env.CONDUCTOR_SPEED_BASE ?? '', head: process.env.CONDUCTOR_SPEED_HEAD ?? '' }
const OUT = process.env.CONDUCTOR_SPEED_OUT ?? ''
test.skip(!BINS.base || !BINS.head || !OUT, 'make speed-check runs it')
// A trace keeps a copy of the page at every step, which costs more than what is measured.
test.use({ trace: 'off' })

/** The rounds measured, after one thrown away. Each measures both sides, the side that goes first changing every round. */
const ROUNDS = 15
const LETTERS = 'abcdefghij'
const SESSIONS = 30
const ASKING = 4
const TURNS = 20
const LINES = 1000
const VISIT_MS = (2 + LETTERS.length) * (STEP_MS + LONG_MS)
const LAST_LINE = `line ${LINES} of ${LINES}`
const LAST_TURN = `message ${TURNS} of ${TURNS}`

/** What the page's own terminal gives the marks: xterm's, as the frame seam hands it over. */
interface Term {
  element?: HTMLElement
  onRender(cb: () => void): void
  buffer: { active: { baseY: number; viewportY: number; cursorY: number; getLine(i: number): { translateToString(trim?: boolean): string } | undefined } }
}

interface Side {
  own: OwnServer
  page: Page
  cdp: CDPSession
  chat: string
  terminal: string
  requests: number
}

/**
 * A place that is measured: a fourth is one more row. `opened` and `typed` run inside the page, so they name nothing outside
 * themselves: once a frame with no terminal, and each time a terminal draws with that one, so that a terminal's mark is read off
 * what it has just drawn, never off a buffer it is still to draw.
 */
interface Place {
  name: string
  /** What is clicked, inside the app, to open it. */
  door: (s: Side) => string
  opened: (term: Term | undefined, last: string) => boolean
  /** The words `opened` looks for. */
  last: string
  /** What takes the typing. */
  field: string
  typed: (term: Term | undefined, text: string) => boolean
  /** The keys that leave it empty again. */
  clear: string[]
}

const row = (id: string) => `#dashboard-sidebar-main [data-sidebar-row="s:${id}"] a[href]`

const PLACES: Place[] = [
  {
    name: 'needs-you',
    door: () => '#dashboard-sidebar-main [data-sidebar-tile="decisions"]',
    opened: () => !!document.querySelector('[data-inbox-item] input[data-inbox-line-input]:enabled')?.getClientRects().length,
    last: '',
    field: 'input[data-inbox-line-input]',
    typed: (_, text) => document.querySelector<HTMLInputElement>('input[data-inbox-line-input]')?.value === text,
    clear: ['ControlOrMeta+a', 'Backspace'],
  },
  {
    name: 'chat',
    door: (s) => row(s.chat),
    opened: (_, last) =>
      !!document.querySelector('[data-session-way="protocol"][data-welcomed]') &&
      !!Array.from(document.querySelectorAll('[data-chat-turn]')).at(-1)?.textContent?.includes(last) &&
      !!document.querySelector('textarea[data-chat-input]:enabled')?.getClientRects().length,
    last: LAST_TURN,
    field: 'textarea[data-chat-input]',
    typed: (_, text) => document.querySelector<HTMLTextAreaElement>('textarea[data-chat-input]')?.value === text,
    clear: ['ControlOrMeta+a', 'Backspace'],
  },
  {
    name: 'terminal',
    door: (s) => row(s.terminal),
    opened: (term, last) => {
      const b = term?.buffer.active
      if (!b || b.viewportY !== b.baseY) return false
      // The view at the end: the prompt the cursor is at, the last line printed above it.
      return !!b.getLine(b.baseY + b.cursorY)?.translateToString().startsWith('> ') && !!b.getLine(b.baseY + b.cursorY - 1)?.translateToString().includes(last)
    },
    last: LAST_LINE,
    field: '[data-session-agent] .terminal-host .xterm-screen',
    typed: (term, text) => {
      const b = term?.buffer.active
      return !!b && b.viewportY === b.baseY && b.getLine(b.baseY + b.cursorY)?.translateToString().trimEnd() === `> ${text}`
    },
    clear: ['Control+u'],
  },
]

interface Probe {
  frames: number
  arm(event: 'click' | 'keydown', place: string, mark: 'opened' | 'typed', text: string): void
  /** The time of the act last armed; none in a page where nothing was, as in one loaded again under the act. */
  done?: Promise<number>
}

/** Before any page loads: the clock, the terminals and their frames through the frame seam, and one renderer (no WebGL) for both. */
function probe(): void {
  const w = window as unknown as { __speed: Probe; __marks: Record<string, Pick<Place, 'opened' | 'typed'>>; __conductorFrameSeam: unknown }
  let look: ((term?: Term) => void) | undefined
  const speed: Probe = {
    frames: 0,
    arm(event, place, mark, text) {
      const shows = w.__marks[place]![mark]
      speed.done = new Promise((resolve) => {
        window.addEventListener(
          event,
          (e) => {
            look = (term) => {
              if (!shows(term, text)) return
              look = undefined
              // A message posted within a frame is read once that frame's layout and paint are done.
              const { port1, port2 } = new MessageChannel()
              port1.onmessage = () => resolve(performance.now() - e.timeStamp)
              port2.postMessage(0)
            }
            const frame = () => {
              look?.()
              if (look) requestAnimationFrame(frame)
            }
            requestAnimationFrame(frame)
          },
          { capture: true, once: true },
        )
      })
    },
  }
  w.__speed = speed
  w.__conductorFrameSeam = {
    take: () => {
      speed.frames++
      return false
    },
    terminal: (t: Term) =>
      t.onRender(() => {
        if (t.element?.isConnected) look?.(t)
      }),
  }
  const get = HTMLCanvasElement.prototype.getContext as (...a: unknown[]) => unknown
  HTMLCanvasElement.prototype.getContext = function (this: HTMLCanvasElement, kind: string, ...rest: unknown[]) {
    return kind === 'webgl2' || kind === 'webgl' ? null : get.call(this, kind, ...rest)
  } as typeof HTMLCanvasElement.prototype.getContext
}

/** The marks as the page's own functions, from their source. */
const marks = `window.__marks = {${PLACES.map((p) => `${JSON.stringify(p.name)}: { opened: ${p.opened.toString()}, typed: ${p.typed.toString()} }`).join(',\n')}}`

/** A server of `bin` with its thirty sessions, and a page on it. */
async function side(own: OwnServer, page: Page): Promise<Side> {
  const make = (agentId: string, name: string, args?: string[]) => own.api.ok<Session>('POST', '/api/sessions', { agentId, name, ...(args ? { args } : {}) })
  // The Terminal's thousand lines are the conversation its stub resumes, which it prints as it starts.
  const conv = '00000000-0000-4000-8000-000000001396'
  mkdirSync(join(own.home, '.stub-sessions'), { recursive: true })
  writeFileSync(join(own.home, '.stub-sessions', `${conv}.txt`), Array.from({ length: LINES }, (_, i) => `line ${i + 1} of ${LINES}: ${'words of an agent at work '.repeat(1 + (i % 4))}`.trim() + '\n').join(''))
  for (let i = 1; i <= ASKING; i++) await make('asker', `asking ${i}`)
  const terminal = (await make('plain', 'the terminal', ['--resume', conv])).id
  for (let i = ASKING + 3; i <= SESSIONS; i++) await make('plain', `quiet ${i}`)
  const chat = (await launch(own.api, [], 'the chat')).s.id
  const view = await openSession(page, chat)
  await firstTurn(page, own.api, chat)
  await toChat(own.api, chat, view)
  for (let i = 1; i <= TURNS; i++) {
    const text = `message ${i} of ${TURNS}`
    budget(LONG_MS)
    await say(page, i % 4 ? text : `${text}, in markdown`)
    await expect(turnWith(page, text)).toHaveAttribute('data-turn-outcome', /./, { timeout: LONG_MS })
  }
  budget(STEP_MS)
  await expect.poll(async () => (await listed(own)).filter((s) => s.attention?.state === 'needs_input').length, { timeout: STEP_MS }).toBe(ASKING)
  const cdp = await page.context().newCDPSession(page)
  await cdp.send('Performance.enable')
  const s: Side = { own, page, cdp, chat, terminal, requests: 0 }
  page.on('request', () => s.requests++)
  return s
}

async function listed(own: OwnServer): Promise<Session[]> {
  return (await own.api.ok<{ sessions: Session[] }>('GET', '/api/sessions')).sessions
}

/**
 * The milliseconds the page's main thread has worked, its styles and layouts left out: its script, nearly all of it. (Chromium's own
 * ScriptDuration leaves out what runs in a microtask, which is where Vue draws: 30 ms of an opening's 4,000.)
 */
async function script(s: Side): Promise<number> {
  const { metrics } = await s.cdp.send('Performance.getMetrics')
  const seconds = (name: string) => metrics.find((m) => m.name === name)!.value
  return (seconds('TaskDuration') - seconds('LayoutDuration') - seconds('RecalcStyleDuration')) * 1000
}

/** The time the page's probe took, or a throw when nothing was armed in this page. */
function taken(): Promise<number> {
  const { done } = (window as unknown as { __speed: Probe }).__speed
  if (!done) throw new Error('the page was loaded again under the act: its time is lost')
  return done
}

/** The milliseconds from the event `act` makes to the end of the frame that shows `text` as the place's `mark` reads it. */
async function timed(s: Side, p: Place, event: 'click' | 'keydown', mark: 'opened' | 'typed', text: string, act: () => Promise<void>): Promise<number> {
  await s.page.evaluate(([event, place, mark, text]) => (window as unknown as { __speed: Probe }).__speed.arm(event, place, mark, text), [event, p.name, mark, text] as const)
  await act()
  let timer: NodeJS.Timeout | undefined
  const late = new Promise<never>((_, no) => (timer = setTimeout(() => no(new Error(`${p.name}: "${text}" was not ${mark} within ${LONG_MS / 1000} s`)), LONG_MS)))
  try {
    return await Promise.race([s.page.evaluate(taken), late])
  } finally {
    clearTimeout(timer)
  }
}

const frames = (s: Side) => s.page.evaluate(() => (window as unknown as { __speed: Probe }).__speed.frames)
const median = (xs: number[]) => [...xs].sort((a, b) => a - b)[Math.floor(xs.length / 2)]!
const round = (n: number) => Math.round(n * 10) / 10

/** One place opened by a click and typed in: each act's time and the counts that say why. */
async function visit(s: Side, p: Place): Promise<Record<'open' | 'type', Record<string, number>>> {
  const { page } = s
  const door = page.locator(p.door(s)).first()
  let ran = await script(s)
  s.requests = 0
  const ms = await timed(s, p, 'click', 'opened', p.last, () => door.click())
  const open = { ms, requests: s.requests, 'DOM nodes': await page.evaluate(() => document.querySelectorAll('*').length), 'script ms': round((await script(s)) - ran) }
  await page.locator(p.field).first().click()
  ran = await script(s)
  const before = await frames(s)
  const keys: number[] = []
  for (let i = 1; i <= LETTERS.length; i++) keys.push(await timed(s, p, 'keydown', 'typed', LETTERS.slice(0, i), () => page.keyboard.press(LETTERS[i - 1]!)))
  const type = { ms: median(keys), 'frames a key': ((await frames(s)) - before) / keys.length, 'script ms a key': round(((await script(s)) - ran) / keys.length) }
  for (const k of p.clear) await page.keyboard.press(k)
  return { open, type }
}

/** Both sides made at once, and both ended with before either's failure is thrown: nothing still starts when the servers stop. */
async function both(base: Promise<Side>, head: Promise<Side>): Promise<Record<keyof typeof BINS, Side>> {
  await Promise.allSettled([base, head])
  return { base: await base, head: await head }
}

const owns: OwnServer[] = []
test.afterAll(async () => {
  test.setTimeout(10 * 60_000)
  // Each side on its own, its server whatever became of its sessions; a failure fails the run once both were tried.
  const ends = await Promise.allSettled(
    owns.map(async (own) => {
      try {
        for (const s of await listed(own)) await own.api.stopSession(s.id)
      } finally {
        await own.stop()
      }
    }),
  )
  const failed = ends.flatMap((e) => (e.status === 'rejected' ? [e.reason] : []))
  if (failed.length) throw new AggregateError(failed, `a side did not end: ${failed.join('; ')}`)
})

test('an opening and a key in each place, on both builds', async ({ browser }) => {
  test.setTimeout(10 * 60_000)
  const began = Date.now()
  const start = async (name: keyof typeof BINS) => {
    const own = await ownServer(`speed-${name}`, {
      bin: BINS[name],
      agents: [{ id: 'claude-proto', from: 'claude', env: { STUB_CLAUDE_VERSION: '2.1.331', STUB_NODE: process.execPath }, protocol: { name: 'claude-stream-json' } }],
    })
    owns.push(own)
    const page = await dayPage(browser, { server: own.started })
    // dayPage's standing route sends every request through this process: it would be measured with the page.
    await page.context().unrouteAll()
    await page.context().addInitScript(probe)
    await page.context().addInitScript({ content: marks })
    return side(own, page)
  }
  const sides = await both(start('base'), start('head'))
  const rounds: Array<Record<string, Record<string, unknown>>> = []
  for (let i = 0; i <= ROUNDS; i++) {
    const r: (typeof rounds)[number] = {}
    for (const name of i % 2 ? (['head', 'base'] as const) : (['base', 'head'] as const)) {
      r[name] = {}
      for (const p of PLACES) {
        // The caps of this one visit's waits, from now: a page that hangs ends the run within them, however many visits went before.
        test.setTimeout(Date.now() - began + VISIT_MS)
        r[name][p.name] = await visit(sides[name], p)
      }
    }
    if (i) rounds.push(r)
  }
  for (const own of owns) expect((await listed(own)).filter((s) => s.status === 'running')).toHaveLength(SESSIONS)
  writeFileSync(OUT, JSON.stringify(rounds))
})
