import { mkdirSync, readFileSync, renameSync, statSync, writeFileSync } from 'node:fs'
import { dirname } from 'node:path'

/**
 * The workbench page's choices (the chat's width, the alerts, the display name) as the app keeps them from one start to the next
 * (#1294). The page keeps them in its localStorage, which belongs to its address, and the server listens on a free port at every
 * start: so the app keeps a copy in a file of its own (userData/choices.json), and the preload puts it back before the page starts.
 */
export type Choices = Record<string, string>

/** What of the page's storage is kept: the keys that begin so (`conductor-` names its theme). */
export const CHOICE_KEY = /^conductor[.-]/

/**
 * The page's keys that hold a sign-in or a link's token: never copied, never put back. The preload keeps the same list, since it
 * imports nothing of the app's; a test holds the two equal, and equal to the names in the page's own source.
 */
export const SECRET_KEYS: readonly string[] = ['conductor.workbenchToken', 'conductor.adminToken', 'conductor.joined']

/**
 * The page's keys that mirror what its server keeps (the layout, the palette's recents, the pins), and the mark of what the server
 * has not taken yet: never copied, never put back, since another server would be sent them. So too what belongs to one server's data
 * folder: the last launch, the last trial and the answered items of the last day. Held as SECRET_KEYS is.
 */
export const SERVER_KEYS: readonly string[] = [
  'conductor.editor.layout', 'conductor.editor.split', 'conductor.editor.split.side', 'conductor.sidebar.mode', 'conductor.sidebar.hidden', 'conductor.sidebar.width',
  'conductor.sidebar.size', 'conductor.sidebar.folds', 'conductor.crewGraph', 'conductor.runTiles', 'conductor.runTilesLast', 'conductor.runView',
  'conductor.dispatchView', 'conductor.palette.recent', 'conductor.pins', 'conductor.ui.unsent',
  'conductor.launch.last', 'conductor-trial', 'conductor.inbox.recent',
]
const NEVER = [...SECRET_KEYS, ...SERVER_KEYS]

/**
 * The bounds of a copy: how many keys (the page keeps up to 500 of Brakeman's marks, each a key), how long a key and a value may be
 * in characters, and the whole file in bytes. What is past one of them is left out of the copy, never the rest with it.
 */
export const CHOICE_BOUNDS = { keys: 2000, key: 512, value: 512 * 1024, bytes: 4 * 1024 * 1024 } as const

/**
 * checkedChoices is raw as a copy the app keeps, a key that is not a choice left out; null for what is not a copy. A record past its
 * own bound is left out alone; of too many, those of the longest names go first (a record per session or message is named with its id,
 * a setting is not), and of a copy too large, the largest. left is told the name of each.
 */
export function checkedChoices(raw: unknown, left: (key: string) => void = () => {}): Choices | null {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null
  const all = Object.entries(raw).filter(([k]) => CHOICE_KEY.test(k) && !NEVER.includes(k))
  if (all.some(([, v]) => typeof v !== 'string')) return null
  const out = new Map<string, string>(all)
  const leave = (k: string) => {
    out.delete(k)
    left(k)
  }
  for (const [k, v] of all) if (k.length > CHOICE_BOUNDS.key || v.length > CHOICE_BOUNDS.value) leave(k)
  if (out.size > CHOICE_BOUNDS.keys) for (const k of [...out.keys()].sort((a, b) => a.length - b.length).slice(CHOICE_BOUNDS.keys)) leave(k)
  // As the file holds them: each record's name and value written as JSON, its colon and its comma, between two braces, no comma after the last.
  const sizes = [...out].map(([k, v]) => [k, Buffer.byteLength(JSON.stringify(k) + JSON.stringify(v)) + 2] as const).sort((a, b) => b[1] - a[1])
  let bytes = sizes.reduce((n, [, size]) => n + size, 1)
  for (const [k, size] of sizes) {
    if (bytes <= CHOICE_BOUNDS.bytes) break
    leave(k)
    bytes -= size
  }
  return Object.fromEntries(out)
}

/** readChoices is the copy file holds; null when there is none, or what it holds is not one. It throws when the file cannot be read. */
export function readChoices(file: string): Choices | null {
  let text = ''
  try {
    if (statSync(file).size <= CHOICE_BOUNDS.bytes) text = readFileSync(file, 'utf8')
  } catch (e) {
    if ((e as NodeJS.ErrnoException).code !== 'ENOENT') throw e
  }
  try {
    return checkedChoices(JSON.parse(text))
  } catch {
    return null
  }
}

/** How many names left out of a copy one keeper logs, each once. */
const LEFT_LOGGED = 100

/** ChoiceKeeper keeps the last copy, in memory and in file, and says what a page that starts puts back. */
export class ChoiceKeeper {
  private kept: Choices | null = null
  /** What the file holds, as written, so that a copy whose write failed is tried again; null until the file was read: nothing is written before. */
  private written: string | null = null
  private unread = ''
  /** The addresses of the servers this run of the app showed a page of: each may send a copy, the last one as it is left. */
  readonly opened = new Set<string>()
  /** Those a page was answered at with what the file holds: what its copy lacks, a person removed. */
  private given = new Set<string>()
  /** The last of those, and the last one a copy came back from: that storage is the newest there is until a page starts at another. */
  private asked = ''
  private shown = ''
  private left = new Set<string>()

  constructor(
    private file: string,
    private log: (line: string) => void,
  ) {}

  /** check is checkedChoices of raw, the name of what it leaves out logged once. */
  private check(raw: unknown): Choices | null {
    return checkedChoices(raw, (key) => {
      if (this.left.has(key) || this.left.size >= LEFT_LOGGED) return
      this.left.add(key)
      this.log(`choices: ${JSON.stringify(key.slice(0, CHOICE_BOUNDS.key))} is past the bounds of what is kept, and was left out`)
    })
  }

  /** read reads the file, once it can be; what pages sent before then lies over what it holds. */
  private read(): boolean {
    if (this.written !== null) return true
    try {
      const held = readChoices(this.file)
      this.written = held ? JSON.stringify(held) : ''
      if (held) this.kept = this.check({ ...held, ...this.kept })
    } catch (e) {
      const why = (e as Error).message
      if (why !== this.unread) this.log(`choices: not read, and not written until they are: ${why}`)
      this.unread = why
    }
    return this.written !== null
  }

  /**
   * putBack is the copy that the storage of a page starting at origin, the server's that runs, is made to hold whole: an earlier start
   * may have had that port, and its old choices are there still. Null leaves the storage as it is: with no copy, with a file not read
   * yet, and once a copy came back from the address, since its storage is the newest there is. Until then every page there is given it:
   * two windows that start together, each in a process of its own, do not see yet what the other wrote.
   */
  putBack(origin: string): Choices | null {
    this.opened.add(origin)
    if (!this.read() || this.shown === origin) return null
    this.asked = origin
    this.given.add(origin)
    return this.kept
  }

  /** take keeps raw, the copy a page at origin sent, in place of the one before; what is past a bound is left out, its name logged once. */
  take(origin: string, raw: unknown): void {
    const next = this.check(raw)
    if (!next) return this.log('choices: a copy that is not one was not kept')
    // Not the late copy of a page left at an older address.
    if (origin === this.asked) this.shown = origin
    this.kept = this.given.has(origin) ? next : this.check({ ...this.kept, ...next })
    this.save()
  }

  /** save writes the copy, unless the file holds it; one that cannot be written stays in memory, for the next page and the next try. */
  save(): void {
    if (!this.read() || !this.kept) return
    const text = JSON.stringify(this.kept)
    if (text === this.written) return
    try {
      mkdirSync(dirname(this.file), { recursive: true })
      const tmp = this.file + '.tmp'
      writeFileSync(tmp, text, { mode: 0o600 })
      renameSync(tmp, this.file)
      this.written = text
    } catch (e) {
      this.log(`choices: not written: ${(e as Error).message}`)
    }
  }
}

/** What reads the choices in a page, there: choicesIn of the preload, as an expression. */
export const READ_CHOICES = `Object.fromEntries(Object.entries(localStorage).filter(([k]) => ${CHOICE_KEY}.test(k) && !${JSON.stringify(NEVER)}.includes(k)))`

/**
 * lastCopy takes the choices of page, a workbench window's at origin, as the app quits, before its server stops: the copy a page sends
 * as it is left comes too late where the server stops at once. The windows share one storage, so one is asked. It never fails, and a
 * page that does not answer holds the quit for ms at most. What an earlier write did not keep is written then too.
 */
export async function lastCopy(keeper: ChoiceKeeper, origin: string, page: { executeJavaScriptInIsolatedWorld(world: number, scripts: { code: string }[]): Promise<unknown> } | undefined, ms = 1000): Promise<void> {
  if (page) {
    let timer: NodeJS.Timeout | undefined
    const late = new Promise<null>((resolve) => (timer = setTimeout(() => resolve(null), ms)))
    // In a script world of its own (0 is the page's, 999 the preload's), which the page's scripts do not reach.
    const copy = await Promise.race([page.executeJavaScriptInIsolatedWorld(1000, [{ code: READ_CHOICES }]).catch(() => null), late])
    clearTimeout(timer)
    if (copy) keeper.take(origin, copy)
  }
  keeper.save()
}
