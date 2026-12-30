import { EventEmitter } from 'node:events'
import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { pathToFileURL } from 'node:url'
import { beforeEach, describe, expect, it, vi } from 'vitest'

type Handler = (e: unknown, ...args: unknown[]) => unknown
const handlers = new Map<string, Handler>()
const made: FakeWindow[] = []

/** The parts of a BrowserWindow the stopped window uses; ran is every script it gave its page. */
class FakeWindow extends EventEmitter {
  ran: string[] = []
  loaded = ''
  menu = true
  webContents: EventEmitter & Record<string, unknown>
  constructor(readonly options: Record<string, unknown>) {
    super()
    const frame = { url: '', origin: 'file://', parent: null, processId: 1, routingId: made.length + 1, frameTreeNodeId: made.length + 1 }
    this.webContents = Object.assign(new EventEmitter(), {
      mainFrame: frame,
      isDestroyed: () => false,
      setWindowOpenHandler: () => {},
      executeJavaScript: (js: string) => {
        this.ran.push(js)
        return Promise.resolve()
      },
    })
    made.push(this)
  }
  removeMenu() {
    this.menu = false
  }
  loadFile(page: string) {
    this.loaded = page
    ;(this.webContents.mainFrame as { url: string }).url = pathToFileURL(page).toString()
    return Promise.resolve()
  }
  destroy() {
    this.emit('closed')
  }
}

vi.mock('electron', () => ({
  BrowserWindow: FakeWindow,
  ipcMain: { handle: (c: string, f: Handler) => handlers.set(c, f), removeHandler: (c: string) => handlers.delete(c), on: () => {} },
  app: {},
  shell: {},
  screen: {},
  session: {},
}))
const { ServerMissing, stoppedBy, StoppedWindow, stoppedWords } = await import('../src/stopped')
const { StartFailed } = await import('../src/server')

const desktop = join(__dirname, '..')
const read = (...p: string[]) => readFileSync(join(desktop, ...p), 'utf8')
const page = join(desktop, 'static', 'stopped.html')
const REASONS = ['folder', 'full', 'reserved', 'slow', 'several', 'missing', 'other'] as const

describe('why the server stopped', () => {
  it('has one sentence of its own for every reason', () => {
    const all = REASONS.map((reason) => stoppedWords({ reason }, '/home/me/data'))
    all.push(stoppedWords({ reason: 'other', code: 7 }, '/home/me/data'))
    for (const w of all) expect(w).toMatch(/^[^.]+\.$/)
    expect(new Set(all).size).toBe(all.length)
    expect(all[0]).toContain('/home/me/data')
    expect(all.at(-1)).toContain('exit code 7')
  })
  it('reads the reason off the exit code and the kind of error, never its text', () => {
    expect(stoppedBy(new StartFailed('x', 91))).toEqual({ reason: 'folder' })
    expect(stoppedBy(new StartFailed('x', 92))).toEqual({ reason: 'full' })
    expect(stoppedBy(new StartFailed('x', 93))).toEqual({ reason: 'reserved' })
    expect(stoppedBy(new StartFailed('x', null, true))).toEqual({ reason: 'slow' })
    expect(stoppedBy(new StartFailed('ended by a signal'))).toEqual({ reason: 'other' })
    expect(stoppedBy(new StartFailed('x', 1))).toEqual({ reason: 'other', code: 1 })
    expect(stoppedBy(new ServerMissing('/x'))).toEqual({ reason: 'missing' })
    // A preparation that threw with what a shell printed.
    expect(stoppedBy(new Error('could not install: token=abc'))).toEqual({ reason: 'other' })
  })
  it('holds the numbers the server exits with', () => {
    const go = read('..', 'internal', 'cli', 'serve.go')
    const code = (name: string) => Number(new RegExp(`\\b${name}\\s*=\\s*(\\d+)`).exec(go)?.[1])
    expect(stoppedBy(new StartFailed('x', code('exitDataDir')))).toEqual({ reason: 'folder' })
    expect(stoppedBy(new StartFailed('x', code('exitDiskFull')))).toEqual({ reason: 'full' })
    expect(stoppedBy(new StartFailed('x', code('exitDataDirReserved')))).toEqual({ reason: 'reserved' })
  })
})

describe('the stopped window', () => {
  const pressed: string[] = []
  const window = () =>
    new StoppedWindow({
      page,
      preload: '/dist/stopped-preload.js',
      dataDir: () => '/home/me/data',
      restart: () => pressed.push('restart'),
      showLog: () => pressed.push('log'),
      openExternal: () => {},
      closed: () => pressed.push('closed'),
    })
  beforeEach(() => {
    handlers.clear()
    made.length = 0
    pressed.length = 0
  })
  /** What the page was told last. */
  const told = (w: FakeWindow) => JSON.parse(/setStopped\((.*)\)$/.exec(w.ran.at(-1)!)![1]!) as Record<string, unknown>

  it("carries the splash's policy, and only its two buttons", () => {
    const policy = (html: string) => /http-equiv="Content-Security-Policy" content="([^"]+)"/.exec(html)?.[1]
    const html = read('static', 'stopped.html')
    expect(policy(html)).toBeTruthy()
    expect(policy(html)).toBe(policy(read('static', 'splash.html')))
    expect([...html.matchAll(/<button[^>]*>([^<]+)</g)].map((m) => m[1])).toEqual(['Restart it', 'Read its log'])
  })
  it('is one framed window with no node, told the sentence and whether a restart is under way, and nothing else', () => {
    const s = window()
    s.hold() // Before any failure: there is no window to hold.
    expect(made).toHaveLength(0)
    s.show({ reason: 'folder' })
    const w = made[0]!
    expect(w.loaded).toBe(page)
    expect(w.menu).toBe(false)
    expect(w.options.frame).toBeUndefined()
    expect(w.options.show).toBeUndefined()
    expect(w.options.webPreferences).toEqual({ preload: '/dist/stopped-preload.js', contextIsolation: true, nodeIntegration: false, sandbox: true })
    w.webContents.emit('did-finish-load')
    expect(told(w)).toEqual({ words: stoppedWords({ reason: 'folder' }, '/home/me/data'), held: false })
    s.hold()
    expect(told(w)).toEqual({ words: stoppedWords({ reason: 'folder' }, '/home/me/data'), held: true })
    // A second failure: its words replaced in the same window, its button free.
    s.show({ reason: 'full' })
    expect(made).toHaveLength(1)
    expect(told(w)).toEqual({ words: stoppedWords({ reason: 'full' }, '/home/me/data'), held: false })
    s.close()
    expect(pressed).toEqual(['closed'])
    expect(handlers.size).toBe(0)
  })
  it('answers its own page alone', () => {
    window().show({ reason: 'other' })
    const wc = made[0]!.webContents
    const own = wc.mainFrame as object
    const calls = ['conductor:stoppedRestart', 'conductor:stoppedLog']
    expect([...handlers.keys()].sort()).toEqual([...calls].sort())
    const others = [
      { sender: wc, senderFrame: null },
      // Another page in the window, another window on the page, a frame inside it, the workbench.
      { sender: wc, senderFrame: { ...own, url: pathToFileURL(join(desktop, 'static', 'log.html')).toString() } },
      { sender: {}, senderFrame: own },
      { sender: wc, senderFrame: { ...own, parent: own } },
      { sender: wc, senderFrame: { ...own, url: 'http://127.0.0.1:4000/' } },
    ]
    for (const c of calls) for (const e of others) expect(() => handlers.get(c)!(e)).toThrow(/refused/)
    expect(pressed).toEqual([])
    // Whatever a call carries is passed to nothing.
    for (const c of calls) handlers.get(c)!({ sender: wc, senderFrame: own }, 'argument')
    expect(pressed).toEqual(['restart', 'log'])
  })
  it('gives its page two calls that take no argument', () => {
    const src = read('src', 'stopped-preload.ts')
    expect([...src.matchAll(/ipcRenderer\.\w+\([^)]*\)/g)].map((m) => m[0])).toEqual(["ipcRenderer.invoke('conductor:stoppedRestart')", "ipcRenderer.invoke('conductor:stoppedLog')"])
  })
})
