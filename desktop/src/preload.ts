import { contextBridge, ipcRenderer } from 'electron'

/**
 * The app on Windows offers no Allow this folder until one press has been seen to work there: allow.ts's ALLOW_ON_WINDOWS, copied
 * here because a sandboxed preload imports nothing of the app's (a test holds the two equal).
 */
export const ALLOW_FOLDER_ON_WINDOWS = false

/** What became of Allow this folder: ok with the folder and whether the settings file holds it, or why not. */
export type AllowFolderAnswer =
  | { ok: true; root: string; saved: boolean; error?: string }
  | { ok: false; code: string; message: string; real?: string; wide?: string; reason?: string }

/** allowFolderCall is the bridge's allowFolder on platform, or none where the app does not offer the press. */
export function allowFolderCall(platform: string): ((path: string, confirmed?: string) => Promise<AllowFolderAnswer>) | undefined {
  if (platform === 'win32' && !ALLOW_FOLDER_ON_WINDOWS) return undefined
  return (path, confirmed) => ipcRenderer.invoke('conductor:allowFolder', path, confirmed ?? '')
}

const allowFolder = allowFolderCall(process.platform)

/** The page's keys that are never copied or put back: choices.ts's SECRET_KEYS, SERVER_KEYS and CHOICE_KEY, copied here for the same reason (a test holds them equal). */
export const SECRET_KEYS: readonly string[] = ['conductor.workbenchToken', 'conductor.adminToken', 'conductor.joined']
export const SERVER_KEYS: readonly string[] = [
  'conductor.editor.layout', 'conductor.editor.split', 'conductor.editor.split.side', 'conductor.sidebar.mode', 'conductor.sidebar.hidden', 'conductor.sidebar.width',
  'conductor.sidebar.size', 'conductor.sidebar.folds', 'conductor.crewGraph', 'conductor.runTiles', 'conductor.runTilesLast', 'conductor.runView',
  'conductor.dispatchView', 'conductor.palette.recent', 'conductor.pins', 'conductor.ui.unsent',
  'conductor.launch.last', 'conductor-trial', 'conductor.inbox.recent',
]
export const CHOICE_KEY = /^conductor[.-]/
const isChoice = (k: string) => CHOICE_KEY.test(k) && !SECRET_KEYS.includes(k) && !SERVER_KEYS.includes(k)
/** How often the page's choices are looked at for a change to copy. */
export const COPY_EVERY_MS = 2000

/** choicesIn are the choices storage holds, in the order of their names. */
export function choicesIn(storage: Storage): Record<string, string> {
  const out: Record<string, string> = {}
  for (const k of Object.keys(storage).sort()) if (isChoice(k)) out[k] = storage.getItem(k) ?? ''
  return out
}

/** putChoicesBack makes storage hold the choices of copy and no other; what is never copied is left as it is. */
export function putChoicesBack(storage: Storage, copy: Record<string, string>): void {
  for (const k of Object.keys(choicesIn(storage))) if (!Object.hasOwn(copy, k)) storage.removeItem(k)
  for (const [k, v] of Object.entries(copy)) if (isChoice(k)) storage.setItem(k, v)
}

/**
 * keepChoices keeps the page's choices from one start of the app to the next (#1294, choices.ts): put back here, before any script of
 * the page runs, and copied to the app: at once; when they changed, every COPY_EVERY_MS and as the page is hidden; and as the page is
 * left, changed or not, since another window's copy may have come after this one's. The first and the last are waited for. A page that
 * is not the workbench's own is answered null, and keeps nothing.
 */
export function keepChoices(): void {
  try {
    const back = ipcRenderer.sendSync('conductor:choices:get') as { copy: Record<string, string> | null } | null
    if (!back) return
    if (back.copy) putChoicesBack(localStorage, back.copy)
    let sent = ''
    const copy = (wait: boolean) => {
      try {
        const now = choicesIn(localStorage)
        const text = JSON.stringify(now)
        if (!wait && text === sent) return
        if (wait) ipcRenderer.sendSync('conductor:choices:keep', now)
        else ipcRenderer.send('conductor:choices:keep', now)
        sent = text
      } catch {
        // The storage refused, or the app is going: the copy before stays.
      }
    }
    copy(true)
    setInterval(() => copy(false), COPY_EVERY_MS)
    document.addEventListener('visibilitychange', () => {
      if (document.visibilityState === 'hidden') copy(false)
    })
    window.addEventListener('pagehide', () => copy(true))
  } catch {
    // The page starts as it would without the app's copy.
  }
}

/** The bridge the workbench sees as window.conductorDesktop (web/app/utils/desktop.ts mirrors it). */
const bridge = {
  version: process.env.CONDUCTOR_DESKTOP_VERSION ?? '',
  platform: process.platform,
  token: (): Promise<string> => ipcRenderer.invoke('conductor:token'),
  openExternal: (url: string): Promise<void> => ipcRenderer.invoke('conductor:openExternal', url),
  /**
   * Opens an agent's link in the browser its settings name (#436), on this computer, one tab; with none named, or one not installed
   * here, in the default browser. What became of it: 'browser', 'default', 'missing' (not installed) or 'failed' (did not start).
   */
  openUrl: (url: string, browser?: { name: string; profile?: string } | null): Promise<{ outcome: string }> =>
    ipcRenderer.invoke('conductor:openUrl', url, browser ?? null),
  /** The browsers of the five an agent may name that are installed on this computer. */
  browsers: (): Promise<string[]> => ipcRenderer.invoke('conductor:browsers'),
  settings: {
    get: () => ipcRenderer.invoke('conductor:settings:get'),
    set: (patch: Record<string, unknown>) => ipcRenderer.invoke('conductor:settings:set', patch),
    outcome: (): Promise<string> => ipcRenderer.invoke('conductor:settings:outcome'),
  },
  /**
   * Allow this folder: agents may use path from now on, with nothing restarted, and the settings keep it (saved false, with why,
   * when the file could not be written). confirmed names a wide folder's kind ('home', 'above_home', 'holds_data') once asked.
   * Absent where the app does not offer it.
   */
  ...(allowFolder ? { allowFolder } : {}),
  /** The settings changed outside the Settings page (a folder allowed): read them again. */
  onSettings: (cb: () => void): (() => void) => {
    const handler = () => cb()
    ipcRenderer.on('conductor:settings', handler)
    return () => ipcRenderer.removeListener('conductor:settings', handler)
  },
  restartServer: (): Promise<void> => ipcRenderer.invoke('conductor:restartServer'),
  openInBrowser: (): Promise<void> => ipcRenderer.invoke('conductor:openInBrowser'),
  showLog: (): Promise<void> => ipcRenderer.invoke('conductor:showLog'),
  serverState: () => ipcRenderer.invoke('conductor:serverState'),
  notice: (): Promise<string> => ipcRenderer.invoke('conductor:notice'),
  ice: () => ipcRenderer.invoke('conductor:ice'),
  allowIceFirewall: (): Promise<string> => ipcRenderer.invoke('conductor:allowIceFirewall'),
  versions: () => ipcRenderer.invoke('conductor:versions'),
  /**
   * Puts the server's preview bridge into the workbench's preview frames at origin (a page on this machine's loopback, not the
   * workbench's own): how many took it, or why the app refused.
   */
  previewBridge: (origin: string): Promise<{ injected: number } | { refused: string }> => ipcRenderer.invoke('conductor:previewBridge', origin),
  /**
   * The pixels of rect (the workbench's CSS pixels, whole numbers, inside the window) of this window, as PNG at most 2,048 pixels on
   * its long side, with the image's pixels to one of the rect's; or why the app refused (one at a time, at most 4 MiB).
   */
  capturePreview: (rect: { x: number; y: number; width: number; height: number }): Promise<{ png: Uint8Array; width: number; height: number; scale: number } | { refused: string }> =>
    ipcRenderer.invoke('conductor:capturePreview', rect),
  /**
   * The update downloaded ('' for none), whether to say so (the first page to ask, once per version), the version the tray's
   * Restart to update asked for, to ask in the dialog (once), and one whose install did not take, said once (#290).
   */
  update: (): Promise<{ ready: string; announce: boolean; restart: string; failed: string }> => ipcRenderer.invoke('conductor:update'),
  /**
   * Installs the update downloaded now, the version offered: the app quits, its server and the sessions on it with it
   * ('started'). 'gone' when that version is no longer ready, 'busy' while a check for updates is under way: nothing stops then.
   */
  installUpdate: (version: string): Promise<'started' | 'gone' | 'busy'> => ipcRenderer.invoke('conductor:installUpdate', version),
  /** A check found an update downloaded, the one downloaded is gone, or the tray asked for the restart: ask update() what to say. */
  onUpdate: (cb: () => void): (() => void) => {
    const handler = () => cb()
    ipcRenderer.on('conductor:update', handler)
    return () => ipcRenderer.removeListener('conductor:update', handler)
  },
  /** The workbench's zoom now (its level, the percent it reads, 'largest' or 'smallest' at a bound), and whether to say it: a level kept from before, to the first page that asks after a start. */
  zoom: (): Promise<{ level: number; percent: number; bound: string; announce: boolean }> => ipcRenderer.invoke('conductor:zoom'),
  /** Each zoom move by key or menu, one at a bound that changed nothing included: the status after it, to show. */
  onZoom: (cb: (zoom: { level: number; percent: number; bound: string }) => void): (() => void) => {
    const handler = (_e: unknown, zoom: { level: number; percent: number; bound: string }) => cb(zoom)
    ipcRenderer.on('conductor:zoom', handler)
    return () => ipcRenderer.removeListener('conductor:zoom', handler)
  },
  onServerState: (cb: (state: unknown) => void): (() => void) => {
    const handler = (_e: unknown, state: unknown) => cb(state)
    ipcRenderer.on('conductor:serverState', handler)
    return () => ipcRenderer.removeListener('conductor:serverState', handler)
  },
  /**
   * An invite the app was handed while this page is open: the page routes to its join page in place of a reload. cb says whether it
   * did, once its navigation has finished, and an invite routed is reported taken; one refused is left to the app, which loads the
   * join page for it.
   */
  onInvite: (cb: (invite: { server: string; token: string }) => boolean | Promise<boolean>): (() => void) => {
    const handler = (_e: unknown, invite: { server: string; token: string }, id: number) => {
      void Promise.resolve()
        .then(() => cb(invite))
        .then((routed) => {
          if (routed) void ipcRenderer.invoke('conductor:inviteTaken', id)
        })
        .catch(() => {})
    }
    const ask = () => void ipcRenderer.invoke('conductor:inviteReady')
    ipcRenderer.on('conductor:invite', handler)
    ipcRenderer.on('conductor:inviteAsk', ask)
    ask()
    return () => {
      ipcRenderer.removeListener('conductor:invite', handler)
      ipcRenderer.removeListener('conductor:inviteAsk', ask)
    }
  },
}

contextBridge.exposeInMainWorld('conductorDesktop', bridge)
keepChoices()
