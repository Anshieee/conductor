import { BrowserWindow, ipcMain } from 'electron'
import { ownPage } from './ipc'
import { StartFailed } from './server'
import { fenceLocalPage, type FenceContents } from './window'

/** Why the server has not started, as the app says it: one of a closed set, whose words are the app's own (stoppedWords). */
export type StoppedReason = 'folder' | 'full' | 'reserved' | 'slow' | 'several' | 'missing' | 'other'

export interface Stopped {
  reason: StoppedReason
  /** The server's exit code, said when no reason names it. */
  code?: number
}

/** The server's exit codes that name a reason (serve --print-listen, internal/cli/serve.go, holds the same numbers). */
const EXIT_REASONS: Readonly<Record<number, StoppedReason>> = { 91: 'folder', 92: 'full', 93: 'reserved' }

/** The app's own server is not where the app keeps it. */
export class ServerMissing extends Error {
  constructor(path: string) {
    super(`the server binary is missing: ${path}`)
    this.name = 'ServerMissing'
  }
}

/**
 * stoppedBy is the reason for a start, or its preparation, that failed with e: read off the exit code and the error's kind alone,
 * never its text, which may hold what a login shell printed.
 */
export function stoppedBy(e: unknown): Stopped {
  if (e instanceof ServerMissing) return { reason: 'missing' }
  if (!(e instanceof StartFailed)) return { reason: 'other' }
  if (e.late) return { reason: 'slow' }
  if (e.code === null) return { reason: 'other' }
  const reason = EXIT_REASONS[e.code]
  return reason ? { reason } : { reason: 'other', code: e.code }
}

/** stoppedWords is what the window says: one sentence. dataDir is the app's own setting. */
export function stoppedWords(s: Stopped, dataDir: string): string {
  switch (s.reason) {
    case 'folder':
      return `Conductor cannot open its data folder, ${dataDir}: check that it is a folder you can read and write, then restart it.`
    case 'full':
      return 'The disk that holds Conductor’s data folder is full: free some space, then restart it.'
    case 'reserved':
      return 'Conductor’s data folder is in use by another start, a restore or an export, or one was cut short: let it finish, or read the log for the file to remove.'
    case 'slow':
      return 'Conductor’s server gave no answer within a minute: restart it, or read its log.'
    case 'several':
      return 'Conductor’s server stopped several times in a row: its log says more.'
    case 'missing':
      return 'Conductor’s server is missing from the app: install Conductor again.'
    case 'other':
      return s.code === undefined ? 'Conductor’s server could not start: its log says more.' : `Conductor’s server stopped as it started, with exit code ${s.code}: its log says more.`
  }
}

export interface StoppedDeps {
  /** static/stopped.html and dist/stopped-preload.js. */
  page: string
  preload: string
  icon?: string
  dataDir: () => string
  restart: () => void
  showLog: () => void
  openExternal: (url: string) => void
  /** The window is gone, closed by the person or by close. */
  closed: () => void
}

/**
 * StoppedWindow is the one window that says why the server has not started, with Restart it and Read its log. It is given the
 * sentence and whether a restart is under way, and nothing else: no token, no settings, no line of the log.
 */
export class StoppedWindow {
  private w: BrowserWindow | null = null
  private said = { words: '', held: false }

  constructor(private d: StoppedDeps) {}

  /** show says why, in the window already open when there is one; its button can be pressed. */
  show(why: Stopped): void {
    this.said = { words: stoppedWords(why, this.d.dataDir()), held: false }
    if (this.w) this.push()
    else this.open()
  }

  /** hold keeps Restart it from being pressed while a restart is under way. */
  hold(): void {
    this.said.held = true
    this.push()
  }

  focus(): void {
    if (this.w?.isMinimized()) this.w.restore()
    this.w?.focus()
  }

  close(): void {
    this.w?.destroy()
  }

  private push(): void {
    if (this.w) void this.w.webContents.executeJavaScript(`window.setStopped && window.setStopped(${JSON.stringify(this.said)})`).catch(() => {})
  }

  private open(): void {
    // Shown at once, not when its page is drawn: the splash goes as this returns, and the app is never without a window.
    const w = new BrowserWindow({
      width: 520,
      height: 260,
      center: true,
      title: 'Conductor',
      icon: this.d.icon,
      webPreferences: { preload: this.d.preload, contextIsolation: true, nodeIntegration: false, sandbox: true },
    })
    this.w = w
    // Its two buttons are all it has: no menu bar over them (Windows, Linux).
    w.removeMenu()
    fenceLocalPage(w.webContents as unknown as FenceContents, this.d.openExternal)
    const answer = (channel: string, act: () => void) => {
      ipcMain.removeHandler(channel)
      ipcMain.handle(channel, (e) => {
        if (!ownPage(e as never, w.webContents as never, this.d.page)) throw new Error("refused: not the stopped server's page")
        act()
      })
    }
    answer('conductor:stoppedRestart', this.d.restart)
    answer('conductor:stoppedLog', this.d.showLog)
    // At every load, a reload from the menu included.
    w.webContents.on('did-finish-load', () => this.push())
    w.on('closed', () => {
      this.w = null
      ipcMain.removeHandler('conductor:stoppedRestart')
      ipcMain.removeHandler('conductor:stoppedLog')
      this.d.closed()
    })
    void w.loadFile(this.d.page)
  }
}
