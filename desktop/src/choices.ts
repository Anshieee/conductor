import { mkdirSync, readFileSync, renameSync, statSync, writeFileSync } from 'node:fs'
import { dirname } from 'node:path'

/**
 * The workbench page's choices (the chat's width, the alerts, the display name) as the app keeps them from one start to the next
 * (#1294). The page keeps them in its localStorage, which belongs to its address, and the server listens on a free port at every
 * start: so the app keeps a copy in a file of its own (userData/choices.json), and the preload puts it back before the page starts.
 */
export type Choices = Record<string, string>

/** What of the page's storage is kept: the keys that begin so. */
export const CHOICE_PREFIX = 'conductor.'

/**
 * The page's keys that hold a sign-in or a link's token: never copied, never put back. The preload keeps the same list, since it
 * imports nothing of the app's; a test holds the two equal, and equal to the names in the page's own source.
 */
export const SECRET_KEYS: readonly string[] = ['conductor.workbenchToken', 'conductor.adminToken', 'conductor.joined']

/**
 * The bounds of a copy: how many keys (the page keeps up to 500 of Brakeman's marks, each a key), how long a key and a value may be
 * in characters, and the whole file in bytes. A copy past one of them is not kept.
 */
export const CHOICE_BOUNDS = { keys: 2000, key: 512, value: 512 * 1024, bytes: 4 * 1024 * 1024 } as const

/** checkedChoices is raw as a copy the app keeps, a key that is not a choice left out; null for what is not a copy, or is past a bound. */
export function checkedChoices(raw: unknown): Choices | null {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null
  const entries = Object.entries(raw).filter(([k]) => k.startsWith(CHOICE_PREFIX) && !SECRET_KEYS.includes(k))
  if (entries.length > CHOICE_BOUNDS.keys) return null
  for (const [k, v] of entries) if (typeof v !== 'string' || k.length > CHOICE_BOUNDS.key || v.length > CHOICE_BOUNDS.value) return null
  const out = Object.fromEntries(entries) as Choices
  return Buffer.byteLength(JSON.stringify(out)) > CHOICE_BOUNDS.bytes ? null : out
}

/** readChoices is the copy file holds; null when it is missing, broken or past its bounds. */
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

/** ChoiceKeeper keeps the last copy in file, and says what a page that starts puts back. */
export class ChoiceKeeper {
  private kept: Choices | null
  /** The address a page was last answered for. */
  private asked = ''
  /** The address whose storage gave the last copy: what it lacks, a person removed. */
  private copied = ''

  constructor(
    private file: string,
    private log: (line: string) => void,
  ) {
    this.kept = readChoices(file)
  }

  /**
   * putBack is what a page starting at origin puts back. The first page at an address takes the copy whole: what the storage of that
   * address holds already is an earlier start's that happened on the same port, older than the copy. A second window starting beside
   * it fills in what it does not see yet. Once a copy came from the address, its storage is the newest there is, and nothing is put
   * back: a choice removed there stays removed.
   */
  putBack(origin: string): PutBack {
    const fresh = this.asked !== origin && this.kept !== null
    this.asked = origin
    return { fresh, choices: this.copied === origin ? {} : (this.kept ?? {}) }
  }

  /** take keeps raw, the copy a page at origin sent, in place of the one before; past a bound, or not written, the one before stays. */
  take(origin: string, raw: unknown): void {
    this.copied = origin
    const next = checkedChoices(raw)
    if (!next) return this.log('choices: a copy that is not one, or is past its bounds, was not kept')
    const text = JSON.stringify(next)
    if (this.kept && text === JSON.stringify(this.kept)) return
    try {
      mkdirSync(dirname(this.file), { recursive: true })
      const tmp = this.file + '.tmp'
      writeFileSync(tmp, text, { mode: 0o600 })
      renameSync(tmp, this.file)
      this.kept = next
    } catch (e) {
      this.log(`choices: not kept: ${(e as Error).message}`)
    }
  }
}

/** What reads the choices in a page, there: choicesIn of the preload, as an expression. */
export const READ_CHOICES = `Object.fromEntries(Object.entries(localStorage).filter(([k]) => k.startsWith(${JSON.stringify(CHOICE_PREFIX)}) && !${JSON.stringify(SECRET_KEYS)}.includes(k)))`

/**
 * lastCopy takes the choices of page, a workbench window's at origin, as the app quits, before its server stops: the copy a page sends as
 * it is left comes too late where the server stops at once. The windows share one storage, so one is asked. It never fails, and a page
 * that does not answer holds the quit for ms at most.
 */
export async function lastCopy(keeper: ChoiceKeeper, origin: string, page: { executeJavaScriptInIsolatedWorld(world: number, scripts: { code: string }[]): Promise<unknown> } | undefined, ms = 1000): Promise<void> {
  if (!page) return
  let timer: NodeJS.Timeout | undefined
  const late = new Promise<null>((resolve) => (timer = setTimeout(() => resolve(null), ms)))
  // In a script world of its own (0 is the page's, 999 the preload's), which the page's scripts do not reach.
  const copy = await Promise.race([page.executeJavaScriptInIsolatedWorld(1000, [{ code: READ_CHOICES }]).catch(() => null), late])
  clearTimeout(timer)
  if (copy) keeper.take(origin, copy)
}
