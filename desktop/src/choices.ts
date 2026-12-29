import { createHash } from 'node:crypto'
import { mkdirSync, readFileSync, renameSync, statSync, writeFileSync } from 'node:fs'
import { dirname, join } from 'node:path'

/**
 * The workbench page's choices (the chat's width, the alerts, the display name) as the app keeps them from one start to the next
 * (#1294). The page keeps them in its localStorage, which belongs to its address, and the server listens on a free port at every
 * start: so the app keeps a copy in a file of its own beside its settings, and the preload puts it back before the page starts. What
 * the page keeps there is of the server it shows (its pins, the changes not sent to it yet), so each data directory has its own.
 */
export type Choices = Record<string, string>

/** What of the page's storage is kept: the keys that begin so (`conductor-` names its theme and its last trial). */
export const CHOICE_KEY = /^conductor[.-]/

/**
 * The page's keys that hold a sign-in or a link's token: never copied, never put back. The preload keeps the same list, since it
 * imports nothing of the app's; a test holds the two equal, and equal to the names in the page's own source.
 */
export const SECRET_KEYS: readonly string[] = ['conductor.workbenchToken', 'conductor.adminToken', 'conductor.joined']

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
  const all = Object.entries(raw).filter(([k]) => CHOICE_KEY.test(k) && !SECRET_KEYS.includes(k))
  if (all.some(([, v]) => typeof v !== 'string')) return null
  const out = new Map<string, string>(all)
  const leave = (k: string) => {
    out.delete(k)
    left(k)
  }
  for (const [k, v] of all) if (k.length > CHOICE_BOUNDS.key || v.length > CHOICE_BOUNDS.value) leave(k)
  if (out.size > CHOICE_BOUNDS.keys) for (const k of [...out.keys()].sort((a, b) => a.length - b.length).slice(CHOICE_BOUNDS.keys)) leave(k)
  // As the file holds them: each record's name and value written as JSON, its colon and its comma, between two braces.
  const sizes = [...out].map(([k, v]) => [k, Buffer.byteLength(JSON.stringify(k) + JSON.stringify(v)) + 2] as const).sort((a, b) => b[1] - a[1])
  let bytes = sizes.reduce((n, [, size]) => n + size, 2)
  for (const [k, size] of sizes) {
    if (bytes <= CHOICE_BOUNDS.bytes) break
    leave(k)
    bytes -= size
  }
  return Object.fromEntries(out)
}

/** readChoices is the copy file holds; null when it is missing, broken or past the bound of the whole. */
export function readChoices(file: string): Choices | null {
  try {
    return statSync(file).size > CHOICE_BOUNDS.bytes ? null : checkedChoices(JSON.parse(readFileSync(file, 'utf8')))
  } catch {
    return null
  }
}

/** What the preload is answered before the page starts: what to set where the page's storage lacks it, once the choices there are dropped (fresh). */
export interface PutBack {
  fresh: boolean
  choices: Choices
}

/** How many names left out of a copy one keeper logs, each once. */
const LEFT_LOGGED = 100

/** ChoiceKeeper keeps the last copy, in memory and in file, and says what a page that starts puts back. */
export class ChoiceKeeper {
  private kept: Choices | null
  /** What the file holds, as written: a copy whose write failed differs from it, and is written with the next one or as the app quits. */
  private written: string
  /** The address a page was last answered for. */
  private asked = ''
  /** The address whose storage gave the last copy: what it lacks, a person removed. */
  private copied = ''
  private left = new Set<string>()

  constructor(
    private file: string,
    private log: (line: string) => void,
  ) {
    this.kept = readChoices(file)
    this.written = this.kept ? JSON.stringify(this.kept) : ''
  }

  /** begin is told that another server runs: its address is new, whatever an earlier one left at the same port. */
  begin(): void {
    this.asked = ''
    this.copied = ''
  }

  /**
   * putBack is what a page starting at origin puts back. The first page at an address takes the copy whole: what the storage of that
   * address holds already is of another server that happened on the same port. A second window starting beside it fills in what it does
   * not see yet. Once a copy came from the address, which the first page sends as soon as it has put the choices back, its storage is
   * the newest there is, and nothing is put back: a choice removed there stays removed.
   */
  putBack(origin: string): PutBack {
    const fresh = this.asked !== origin
    this.asked = origin
    return { fresh, choices: this.copied === origin ? {} : (this.kept ?? {}) }
  }

  /** take keeps raw, the copy a page at origin sent, in place of the one before; what is past a bound is left out, its name logged once. */
  take(origin: string, raw: unknown): void {
    this.copied = origin
    const next = checkedChoices(raw, (key) => {
      if (this.left.has(key) || this.left.size >= LEFT_LOGGED) return
      this.left.add(key)
      this.log(`choices: ${JSON.stringify(key.slice(0, CHOICE_BOUNDS.key))} is past the bounds of what is kept, and was left out`)
    })
    if (!next) return this.log('choices: a copy that is not one was not kept')
    this.kept = next
    this.save()
  }

  /** save writes the copy, unless the file holds it; one that cannot be written stays in memory, for the next page and the next try. */
  save(): void {
    if (!this.kept) return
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

/** choicesFile is the file in userData of the choices made on the server of dataDir, inside the WSL distribution distro on Windows. */
export function choicesFile(userData: string, dataDir: string, distro: string): string {
  const of = createHash('sha256').update(JSON.stringify([distro, dataDir.replace(/(?<=.)[\\/]+$/, '')])).digest('hex')
  return join(userData, `choices-${of.slice(0, 16)}.json`)
}

/** ServerChoices keeps the choices of each server apart, by its data directory, and knows whose pages are shown. */
export class ServerChoices {
  private keepers = new Map<string, ChoiceKeeper>()
  private next: ChoiceKeeper | null = null
  /** The server that runs, or ran last: a page is left once its server stops, and its last copy is that server's, whatever the settings say by then. */
  shown: { origin: string; keeper: ChoiceKeeper } | null = null

  constructor(
    private userData: string,
    private log: (line: string) => void,
  ) {}

  /** starting is told the data directory a server is started with. */
  starting(dataDir: string, distro = ''): void {
    const file = choicesFile(this.userData, dataDir, distro)
    this.next = this.keepers.get(file) ?? new ChoiceKeeper(file, this.log)
    this.keepers.set(file, this.next)
  }

  /** running is told that the server started last answers at origin. */
  running(origin: string): void {
    if (!origin || !this.next) return
    this.next.begin()
    this.shown = { origin, keeper: this.next }
  }

  /** save writes what is not written yet, of every server. */
  save(): void {
    for (const k of this.keepers.values()) k.save()
  }
}

/** What reads the choices in a page, there: choicesIn of the preload, as an expression. */
export const READ_CHOICES = `Object.fromEntries(Object.entries(localStorage).filter(([k]) => ${CHOICE_KEY}.test(k) && !${JSON.stringify(SECRET_KEYS)}.includes(k)))`

/**
 * lastCopy takes the choices of page, a workbench window's, as the app quits, before its server stops: the copy a page sends as
 * it is left comes too late where the server stops at once. The windows share one storage, so one is asked. It never fails, and a page
 * that does not answer holds the quit for ms at most. What an earlier write did not keep is written then too.
 */
export async function lastCopy(choices: ServerChoices, page: { executeJavaScriptInIsolatedWorld(world: number, scripts: { code: string }[]): Promise<unknown> } | undefined, ms = 1000): Promise<void> {
  const shown = choices.shown
  if (page && shown) {
    let timer: NodeJS.Timeout | undefined
    const late = new Promise<null>((resolve) => (timer = setTimeout(() => resolve(null), ms)))
    // In a script world of its own (0 is the page's, 999 the preload's), which the page's scripts do not reach.
    const copy = await Promise.race([page.executeJavaScriptInIsolatedWorld(1000, [{ code: READ_CHOICES }]).catch(() => null), late])
    clearTimeout(timer)
    if (copy) shown.keeper.take(shown.origin, copy)
  }
  choices.save()
}
