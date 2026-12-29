import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, statSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { countUnread, UNREAD_KEY, writeUnread, type UnreadState } from '../../web/app/utils/chatUnread'
import { afterAll, afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

type Handler = (e: Record<string, unknown>, ...args: unknown[]) => void
const listeners = new Map<string, Handler>()
/** What the preload sends the app: answered by `app`, or thrown by it. */
let app: (channel: string, arg: unknown, sync: boolean) => unknown = () => null
vi.mock('electron', () => ({
  app: { getVersion: () => '0.0.0-test' },
  ipcMain: { handle: () => {}, on: (channel: string, f: Handler) => listeners.set(channel, f) },
  shell: { openExternal: async () => {} },
  contextBridge: { exposeInMainWorld: () => {} },
  ipcRenderer: {
    invoke: async () => {},
    on: () => {},
    removeListener: () => {},
    send: (channel: string, arg: unknown) => void app(channel, arg, false),
    sendSync: (channel: string, arg: unknown) => app(channel, arg, true),
  },
}))
const { CHOICE_BOUNDS, CHOICE_KEY, checkedChoices, ChoiceKeeper, choicesFile, lastCopy, READ_CHOICES, readChoices, SECRET_KEYS, ServerChoices } = await import('../src/choices')
const { registerIpc } = await import('../src/ipc')
const preload = await import('../src/preload')

const dirs: string[] = []
afterAll(() => dirs.forEach((d) => rmSync(d, { recursive: true, force: true })))
const fresh = () => {
  const dir = mkdtempSync(join(tmpdir(), 'cd-choices-'))
  dirs.push(dir)
  return join(dir, 'choices.json')
}
const A = 'http://127.0.0.1:4001'
const B = 'http://127.0.0.1:4002'

/** A page's localStorage: its keys its own, its calls the prototype's, as the browser's is. */
class FakeStorage {
  getItem(k: string) {
    return Object.hasOwn(this, k) ? (this as unknown as Record<string, string>)[k]! : null
  }
  setItem(k: string, v: string) {
    ;(this as unknown as Record<string, string>)[k] = v
  }
  removeItem(k: string) {
    delete (this as unknown as Record<string, string>)[k]
  }
}
const storage = (o: Record<string, string> = {}) => Object.assign(new FakeStorage(), o) as unknown as Storage

/** Every name in the page's source that begins as a choice's key does, by what it is. A new one fails the test below until it is put here. */
const NAMES = {
  /** Keys of localStorage the app keeps: a person's choices, and what the page remembers for them. */
  copied: [
    'conductor-color-mode', 'conductor-trial', 'conductor.attention.settings', 'conductor.brakeman.opened', 'conductor.brakeman.opened-begun',
    'conductor.carousel.settings', 'conductor.chat.unread', 'conductor.chatTermsNoted', 'conductor.chatWidth', 'conductor.crewGraph',
    'conductor.crewRuns.filter', 'conductor.dispatchAbout', 'conductor.dispatchView', 'conductor.displayName', 'conductor.editor.keymap',
    'conductor.editor.layout', 'conductor.editor.split', 'conductor.editor.split.side', 'conductor.events.routes', 'conductor.inbox.landed',
    'conductor.inbox.recent', 'conductor.inspectorOpen', 'conductor.launch.last', 'conductor.launch.runAs', 'conductor.markdownPreview',
    'conductor.palette.recent', 'conductor.pins', 'conductor.runTiles', 'conductor.runTilesLast', 'conductor.runView', 'conductor.share.role',
    'conductor.shell.drafts', 'conductor.sidebar.folds', 'conductor.sidebar.hidden', 'conductor.sidebar.mode', 'conductor.sidebar.size',
    'conductor.sidebar.width', 'conductor.terminal.rightClickPastes', 'conductor.ui.unsent', 'conductor.wall.settings',
  ],
  /** The same, each the start of a key that ends in an id. */
  copiedPrefixes: ['conductor.brakeman.kept-make:', 'conductor.brakeman.opened/', 'conductor.reviewDraft:'],
  /** Keys of localStorage that hold a sign-in or a link's token. */
  never: ['conductor.workbenchToken', 'conductor.adminToken', 'conductor.joined'],
  /** Keys of sessionStorage, which ends with the tab: never copied, being in no localStorage. */
  session: ['conductor.identityPass'],
  /** No key of any storage: classes, themes, layouts, notifications, messages and files. */
  other: [
    'conductor-', 'conductor-brakeman-needs-you', 'conductor-dark', 'conductor-handoff-edge', 'conductor-light', 'conductor-line-target',
    'conductor-review-mark', 'conductor-review-mark-gutter', 'conductor-revision', 'conductor-shell', 'conductor.capture/1',
    'conductor.manifest.json', 'conductor.previewBridge',
  ],
}

describe('what is copied', () => {
  const web = join(__dirname, '../../web')
  const source = (path: string) => readFileSync(join(web, 'app', path), 'utf8')
  const named = (text: string, name: string) => new RegExp(`const ${name} = '([^']+)'`).exec(text)?.[1]
  it("is never a sign-in or a link's token: the list is the page's own names of them, the preload's the same", () => {
    const token = source('composables/useWorkbenchToken.ts')
    expect([...SECRET_KEYS]).toEqual([named(token, 'STORAGE_KEY'), named(token, 'OLD_STORAGE_KEY'), named(source('utils/joined.ts'), 'JOINED_KEY')])
    expect([...SECRET_KEYS]).toEqual(NAMES.never)
    // Every key that file reads or writes in the browser's storage is one of the two.
    expect([...new Set([...token.matchAll(/localStorage\.\w+\((\w+)/g)].map((m) => m[1]))].sort()).toEqual(['OLD_STORAGE_KEY', 'STORAGE_KEY'])
    expect(preload.SECRET_KEYS).toEqual(SECRET_KEYS)
    expect(preload.CHOICE_KEY).toEqual(CHOICE_KEY)
  })
  it("is known name by name: every key in the page's source is listed as copied, or as never", () => {
    const files = (readdirSync(join(web, 'app'), { recursive: true }) as string[]).filter((f) => /\.(ts|vue)$/.test(f) && !/\.test\.ts$/.test(f)).map((f) => join(web, 'app', f))
    const found = new Map<string, string[]>()
    for (const f of [...files, join(web, 'nuxt.config.ts')]) {
      for (const m of readFileSync(f, 'utf8').matchAll(/['"`](conductor[.-][^'"`\s$,]*)/g)) found.set(m[1]!, [...(found.get(m[1]!) ?? []), f])
    }
    expect([...found.keys()].sort()).toEqual(Object.values(NAMES).flat().sort())
    // A sessionStorage key's file never touches localStorage, where it would be copied.
    for (const k of NAMES.session) for (const f of found.get(k)!) expect(readFileSync(f, 'utf8')).not.toContain('localStorage')
  })
  it("is the page's own keys alone, at both ends", () => {
    const kept = { ...Object.fromEntries(NAMES.copied.map((k) => [k, '1'])), ...Object.fromEntries(NAMES.copiedPrefixes.map((k) => [k + 'an-id', '1'])) }
    const all = { ...kept, 'nuxt-color-mode': 'dark', conductor: 'x', conductorial: 'x', ...Object.fromEntries(SECRET_KEYS.map((k) => [k, 'secret'])) }
    expect(preload.choicesIn(storage(all))).toEqual(kept)
    expect(checkedChoices(all)).toEqual(kept)
    const s = storage()
    preload.putChoicesBack(s, { fresh: false, choices: all })
    expect({ ...s }).toEqual(kept)
  })
})

describe('the kept file', () => {
  it('holds the last copy whole, for its owner alone, and a choice removed is gone from it', () => {
    const file = fresh()
    const k = new ChoiceKeeper(file, () => {})
    k.take(A, { 'conductor.a': '1', 'conductor.b': '2' })
    k.take(A, { 'conductor.b': '3' })
    expect(readChoices(file)).toEqual({ 'conductor.b': '3' })
    expect(readdirSync(join(file, '..'))).toEqual(['choices.json'])
    if (process.platform !== 'win32') expect(statSync(file).mode & 0o777).toBe(0o600)
  })
  it('leaves out what is past a bound, each name logged once and no value, and keeps the rest', () => {
    const file = fresh()
    const log = vi.fn()
    const k = new ChoiceKeeper(file, log)
    const { keys, key, value, bytes } = CHOICE_BOUNDS
    const ids = (n: number) => Object.fromEntries(Array.from({ length: n }, (_, i) => [`conductor.brakeman.opened/${String(i).padStart(5, '0')}`, '1']))
    const long = (n: number) => 'conductor.'.padEnd(n, 'k')
    // At each bound: taken whole.
    for (const at of [ids(keys), { [long(key)]: '1' }, { 'conductor.v': 'v'.repeat(value) }]) {
      k.take(A, at)
      expect(readChoices(file)).toEqual(at)
    }
    expect(log).not.toHaveBeenCalled()
    const width = { 'conductor.chatWidth': 'centred' }
    for (const past of [{ [long(key + 1)]: 'a-value' }, { 'conductor.big': 'a-value'.padEnd(value + 1, 'v') }]) {
      k.take(A, { ...past, ...width })
      k.take(A, { ...past, ...width })
      expect(readChoices(file)).toEqual(width)
    }
    expect(log).toHaveBeenCalledTimes(2)
    expect(log.mock.calls.flat().join()).not.toContain('a-value')
    // Too many: a record named with an id goes, never a setting.
    k.take(A, { ...ids(keys), ...width })
    expect(Object.keys(readChoices(file)!)).toHaveLength(keys)
    expect(readChoices(file)).toMatchObject(width)
    // Too large together: the largest go until it fits, counted as written (a quote is two bytes there).
    const n = Math.ceil(bytes / value)
    const whole = Object.fromEntries(Array.from({ length: n }, (_, i) => [`conductor.${i}`, '"'.repeat(value / 2 - i)]))
    k.take(A, { ...whole, ...width })
    const { 'conductor.0': _largest, ...rest } = whole
    expect(readChoices(file)).toEqual({ ...rest, ...width })
    expect(statSync(file).size).toBeLessThanOrEqual(bytes)
    // Not a copy at all: the one before stays.
    const before = readChoices(file)
    for (const raw of [{ 'conductor.a': 2 }, null, 'x', ['conductor.a']]) k.take(A, raw)
    expect(readChoices(file)).toEqual(before)
    // However many names a page sends, the log stays short.
    log.mockClear()
    k.take(A, Object.fromEntries(Array.from({ length: 500 }, (_, i) => [long(key + 1 + i), '1'])))
    expect(log.mock.calls.length).toBeLessThanOrEqual(100)
  })
  it("keeps a changed width beside the page's own record of unread chat, grown past its bound", () => {
    let unread: UnreadState = {}
    for (let t = 0; t < 412; t++) {
      let thread: UnreadState = {}
      for (let i = 0; i < 64; i++) thread = countUnread(thread, `session:${String(t).padStart(16, '0')}`, { id: String(t * 64 + i).padStart(16, '0'), kind: 'message', at: '2026-12-28T00:00:00Z', by: { id: 'other' } } as never, [])
      unread = { ...unread, ...thread }
    }
    const s = storage({ 'conductor.chatWidth': 'full' })
    writeUnread(s as never, unread)
    expect(s.getItem(UNREAD_KEY)!.length).toBeGreaterThan(CHOICE_BOUNDS.value)
    const file = fresh()
    const k = new ChoiceKeeper(file, () => {})
    k.take(A, { 'conductor.chatWidth': 'centred' })
    k.take(A, preload.choicesIn(s))
    expect(readChoices(file)).toEqual({ 'conductor.chatWidth': 'full' })
  })
  it('missing, empty, broken or past its bounds, gives no choices and says nothing', () => {
    const file = fresh()
    const log = vi.fn()
    const none = () => expect(new ChoiceKeeper(file, log).putBack(A).choices).toEqual({})
    none()
    for (const text of ['', '{not json', '[]', 'null', '{"conductor.a":1}', JSON.stringify({ 'conductor.a': 'v'.repeat(CHOICE_BOUNDS.value + 1) }), ' '.repeat(CHOICE_BOUNDS.bytes) + '{}']) {
      writeFileSync(file, text)
      none()
    }
    expect(log).not.toHaveBeenCalled()
  })
  it('that cannot be written once is logged, the copy held for the next page and written with the next, or at the quit', async () => {
    const file = fresh()
    const log = vi.fn()
    const choices = new ServerChoices(join(file, '..'), log)
    choices.starting('/data')
    choices.running(A)
    const at = choicesFile(join(file, '..'), '/data', '')
    choices.shown!.keeper.take(A, { 'conductor.a': 'old' })
    // Its temporary name taken by a folder: the write fails.
    mkdirSync(at + '.tmp')
    choices.shown!.keeper.take(A, { 'conductor.a': 'new' })
    expect(log).toHaveBeenCalledTimes(1)
    expect(readChoices(at)).toEqual({ 'conductor.a': 'old' })
    choices.starting('/data')
    choices.running(B)
    expect(choices.shown!.keeper.putBack(B)).toEqual({ fresh: true, choices: { 'conductor.a': 'new' } })
    rmSync(at + '.tmp', { recursive: true })
    // The same copy again, from the page at the new address.
    choices.shown!.keeper.take(B, { 'conductor.a': 'new' })
    expect(readChoices(at)).toEqual({ 'conductor.a': 'new' })
    mkdirSync(at + '.tmp')
    choices.shown!.keeper.take(B, { 'conductor.a': 'newer' })
    rmSync(at + '.tmp', { recursive: true })
    // At the quit, with no page left to ask, and another data directory's server shown.
    choices.starting('/other')
    choices.running(A)
    await lastCopy(choices, undefined)
    expect(readChoices(at)).toEqual({ 'conductor.a': 'newer' })
  })
})

describe('what a page puts back', () => {
  /** A page starting at origin over the storage of that address. */
  const page = (k: InstanceType<typeof ChoiceKeeper>, origin: string, s: Storage) => (preload.putChoicesBack(s, k.putBack(origin)), s)
  it('is the last copy, at a new address: the next start, or the server restarted', () => {
    const file = fresh()
    new ChoiceKeeper(file, () => {}).take(A, { 'conductor.a': '1' })
    const k = new ChoiceKeeper(file, () => {})
    expect({ ...page(k, A, storage()) }).toEqual({ 'conductor.a': '1' })
    k.take(A, { 'conductor.a': '2' })
    expect({ ...page(k, B, storage()) }).toEqual({ 'conductor.a': '2' })
  })
  it('takes the place of what an earlier start left at the same port, a sign-in there left alone', () => {
    const k = new ChoiceKeeper(fresh(), () => {})
    k.take(A, { 'conductor.a': 'new' })
    expect({ ...page(k, B, storage({ 'conductor.a': 'old', 'conductor.removed': 'old', 'conductor.joined': 'links', other: 'x' })) }).toEqual({ 'conductor.a': 'new', 'conductor.joined': 'links', other: 'x' })
  })
  it("is each data directory's own, and each WSL distribution's: another's never reaches it, at the same port either", () => {
    const dir = join(fresh(), '..')
    const choices = new ServerChoices(dir, () => {})
    const at = (dataDir: string, distro: string, origin: string, s: Storage) => {
      choices.starting(dataDir, distro)
      choices.running(origin)
      return page(choices.shown!.keeper, origin, s)
    }
    const s = at('/a', '', A, storage())
    s.setItem('conductor.pins', 'A-edited')
    s.setItem('conductor.ui.unsent', '["pins"]')
    choices.shown!.keeper.take(A, preload.choicesIn(s))
    expect({ ...at('/b', '', B, storage()) }).toEqual({})
    expect({ ...at('/b', '', A, s) }).toEqual({})
    choices.shown!.keeper.take(A, { 'conductor.pins': 'B' })
    expect({ ...at('/a/', '', A, s) }).toEqual({ 'conductor.pins': 'A-edited', 'conductor.ui.unsent': '["pins"]' })
    expect({ ...at('/a', 'Ubuntu', A, s) }).toEqual({})
    expect({ ...at('/b', '', B, storage()) }).toEqual({ 'conductor.pins': 'B' })
  })
  it('is nothing once a copy came from that address: a reload and a second window bring back nothing removed', () => {
    const file = fresh()
    new ChoiceKeeper(file, () => {}).take(B, { 'conductor.a': '1', 'conductor.b': '1' })
    const k = new ChoiceKeeper(file, () => {})
    const s = page(k, A, storage())
    // A second window starting beside the first fills in, and drops nothing.
    s.setItem('conductor.a', '2')
    expect({ ...page(k, A, s) }).toEqual({ 'conductor.a': '2', 'conductor.b': '1' })
    k.take(A, preload.choicesIn(s))
    s.removeItem('conductor.b')
    expect({ ...page(k, A, s) }).toEqual({ 'conductor.a': '2' })
  })
})

describe("the preload's copies", () => {
  const sent: Array<[string, unknown, boolean]> = []
  const on: Record<string, () => void> = {}
  const doc = { visibilityState: 'visible', addEventListener: (n: string, f: () => void) => void (on[n] = f) }
  let s: Storage
  let keeper: InstanceType<typeof ChoiceKeeper>
  beforeEach(() => {
    const file = fresh()
    new ChoiceKeeper(file, () => {}).take(B, { 'conductor.a': '1' })
    keeper = new ChoiceKeeper(file, () => {})
    vi.useFakeTimers()
    sent.length = 0
    for (const n of Object.keys(on)) delete on[n]
    s = storage()
    doc.visibilityState = 'visible'
    vi.stubGlobal('localStorage', s)
    vi.stubGlobal('document', doc)
    vi.stubGlobal('window', { addEventListener: doc.addEventListener })
    app = (channel, arg, sync) => {
      if (channel === 'conductor:choices:get') return keeper.putBack(A)
      keeper.take(A, arg)
      return void sent.push([channel, arg, sync])
    }
  })
  afterEach(() => {
    vi.useRealTimers()
    vi.unstubAllGlobals()
  })
  const keep = 'conductor:choices:keep'
  it('go at once, every few seconds when something changed, as the page is hidden, and as it is left', () => {
    preload.keepChoices()
    expect(s.getItem('conductor.a')).toBe('1')
    expect(sent).toEqual([[keep, { 'conductor.a': '1' }, true]])
    vi.advanceTimersByTime(preload.COPY_EVERY_MS * 5)
    expect(sent).toHaveLength(1)
    s.removeItem('conductor.a')
    vi.advanceTimersByTime(preload.COPY_EVERY_MS)
    expect(sent[1]).toEqual([keep, {}, false])
    s.setItem('conductor.b', '2')
    on.visibilitychange!()
    expect(sent).toHaveLength(2)
    doc.visibilityState = 'hidden'
    on.visibilitychange!()
    expect(sent[2]).toEqual([keep, { 'conductor.b': '2' }, false])
    s.setItem('conductor.b', '3')
    on.pagehide!()
    expect(sent[3]).toEqual([keep, { 'conductor.b': '3' }, true])
  })
  it('leave a second window nothing to bring back, opened before the first looked again', () => {
    preload.keepChoices()
    s.removeItem('conductor.a')
    preload.keepChoices()
    expect(s.getItem('conductor.a')).toBeNull()
  })
  it("go as the page is left though it sent the same before: another window's came in between", () => {
    s.setItem('conductor.a', 'full')
    keeper.take(A, {})
    preload.keepChoices()
    const first = { ...on }
    preload.keepChoices()
    s.setItem('conductor.a', 'left')
    on.pagehide!()
    s.setItem('conductor.a', 'full')
    first.pagehide!()
    keeper.begin()
    expect(keeper.putBack(B).choices).toEqual({ 'conductor.a': 'full' })
  })
  it('are none from a page the app refuses, and an app or a storage that fails stops no page', () => {
    app = () => null
    preload.keepChoices()
    expect(on).toEqual({})
    app = () => {
      throw new Error('no app')
    }
    expect(() => preload.keepChoices()).not.toThrow()
    expect(on).toEqual({})
  })
})

describe('the copy as the app quits', () => {
  it("is read in the page, tokens left out there, and nothing is taken from one that fails or does not answer in time", async () => {
    const dir = join(fresh(), '..')
    const k = new ServerChoices(dir, () => {})
    const file = choicesFile(dir, '/data', '')
    k.starting('/data')
    k.running(A)
    const all = { 'conductor.a': '1', 'conductor-color-mode': 'light', other: 'x', ...Object.fromEntries(SECRET_KEYS.map((n) => [n, 'secret'])) }
    const run = vi.fn(async (_world: number, [s]: { code: string }[]) => new Function('localStorage', `return ${s!.code}`)(all) as unknown)
    await lastCopy(k, { executeJavaScriptInIsolatedWorld: run })
    const copy = { 'conductor.a': '1', 'conductor-color-mode': 'light' }
    expect(await run.mock.results[0]!.value).toEqual(copy)
    expect(run.mock.calls[0]![1]).toEqual([{ code: READ_CHOICES }])
    expect(readChoices(file)).toEqual(copy)
    await lastCopy(k, undefined)
    await lastCopy(k, { executeJavaScriptInIsolatedWorld: () => Promise.reject(new Error('gone')) })
    await lastCopy(k, { executeJavaScriptInIsolatedWorld: () => new Promise(() => {}) }, 5)
    expect(readChoices(file)).toEqual(copy)
  })
})

describe('the two messages', () => {
  let origin = A
  const dir = join(fresh(), '..')
  const file = choicesFile(dir, '/a', '')
  const choices = new ServerChoices(dir, () => {})
  choices.starting('/a')
  choices.running(A)
  registerIpc({ origin: () => origin, choices } as never)
  const frame = (o: string, parent: unknown = null, id = 1) => ({ origin: o, url: o + '/', parent, frameTreeNodeId: id })
  const call = (channel: string, senderFrame: unknown, arg?: unknown, main: unknown = senderFrame) => {
    const e: Record<string, unknown> = { sender: { mainFrame: main }, senderFrame }
    listeners.get(channel)!(e, arg)
    return e.returnValue
  }
  it("answer the workbench's main frame alone, and every other page at once with nothing", () => {
    const main = frame(A)
    for (const f of [frame(B), frame('http://localhost:4001'), frame('https://evil.example'), null]) {
      expect(call('conductor:choices:get', f)).toBeNull()
      expect(call('conductor:choices:keep', f, { 'conductor.a': '1' })).toBeNull()
    }
    expect(call('conductor:choices:keep', frame(A, main, 2), { 'conductor.a': '1' }, main)).toBeNull()
    expect(existsSync(file)).toBe(false)
    expect(call('conductor:choices:keep', main, { 'conductor.a': '1' })).toBe(true)
    expect(readChoices(file)).toEqual({ 'conductor.a': '1' })
  })
  it('take the last copy of the page left as its server stops, answer it nothing, and take none once another server runs', () => {
    origin = ''
    expect(call('conductor:choices:get', frame(A))).toBeNull()
    expect(call('conductor:choices:keep', frame(B), { 'conductor.a': 'x' })).toBeNull()
    expect(call('conductor:choices:keep', frame(A), { 'conductor.a': '2' })).toBe(true)
    // The server of another data directory starts, and then answers: the page left meanwhile was the first one's.
    choices.starting('/b')
    expect(call('conductor:choices:keep', frame(A), { 'conductor.a': '3' })).toBe(true)
    origin = B
    choices.running(B)
    expect(call('conductor:choices:keep', frame(A), { 'conductor.a': 'late' })).toBeNull()
    expect(readChoices(file)).toEqual({ 'conductor.a': '3' })
    expect(call('conductor:choices:get', frame(B))).toEqual({ fresh: true, choices: {} })
    choices.starting('/a')
    choices.running(B)
    expect(call('conductor:choices:get', frame(B))).toEqual({ fresh: true, choices: { 'conductor.a': '3' } })
  })
})
