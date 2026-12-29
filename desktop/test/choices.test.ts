import { chmodSync, existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, statSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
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
const { CHOICE_BOUNDS, CHOICE_KEY, checkedChoices, ChoiceKeeper, lastCopy, READ_CHOICES, readChoices, SECRET_KEYS, SERVER_KEYS } = await import('../src/choices')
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
/** A keeper whose page at A was answered. */
const keeperAt = (file: string, log: (line: string) => void = () => {}) => {
  const k = new ChoiceKeeper(file, log)
  k.putBack(A)
  return k
}
/** What the preload does with the app's answer to a page starting at origin over s. */
const page = (k: InstanceType<typeof ChoiceKeeper>, origin: string, s: Storage) => {
  const copy = k.putBack(origin)
  if (copy) preload.putChoicesBack(s, copy)
  return s
}
const storage = (o: Record<string, string> = {}) => Object.assign(new FakeStorage(), o) as unknown as Storage

/** The page's source, read as text and never imported: CI runs these tests where the page's packages are not installed. */
const web = join(__dirname, '../../web')
const source = (path: string) => readFileSync(join(web, 'app', path), 'utf8')
const named = (text: string, name: string) => new RegExp(`const ${name} = '([^']+)'`).exec(text)?.[1]

/** Every name in the page's source that begins as a choice's key does, by what it is. A new one fails the test below until it is put here. */
const NAMES = {
  /** Keys of localStorage the app keeps: a person's choices, and what the page remembers for them. */
  copied: [
    'conductor-color-mode', 'conductor.attention.settings', 'conductor.brakeman.opened', 'conductor.brakeman.opened-begun',
    'conductor.carousel.settings', 'conductor.chat.unread', 'conductor.chatTermsNoted', 'conductor.chatWidth', 'conductor.crewRuns.filter',
    'conductor.dispatchAbout', 'conductor.displayName', 'conductor.editor.keymap', 'conductor.events.routes',
    'conductor.inspectorOpen', 'conductor.launch.runAs', 'conductor.markdownPreview', 'conductor.share.role',
    'conductor.shell.drafts', 'conductor.terminal.rightClickPastes', 'conductor.wall.settings',
  ],
  /** The same, each the start of a key that ends in an id. */
  copiedPrefixes: ['conductor.brakeman.kept-make:', 'conductor.brakeman.opened/', 'conductor.reviewDraft:'],
  /** The server's: the page's mirrors of the documents it keeps (layout, palette, pins), the names earlier versions gave them, and the mark of what it has not taken yet; and what belongs to its data folder: the last launch, the last trial and the answered items of the last day. */
  server: [
    'conductor-trial', 'conductor.crewGraph', 'conductor.dispatchView', 'conductor.editor.layout', 'conductor.editor.split', 'conductor.editor.split.side',
    'conductor.inbox.recent', 'conductor.launch.last', 'conductor.palette.recent', 'conductor.pins', 'conductor.runTiles', 'conductor.runTilesLast', 'conductor.runView',
    'conductor.sidebar.folds', 'conductor.sidebar.hidden', 'conductor.sidebar.mode', 'conductor.sidebar.size', 'conductor.sidebar.width',
    'conductor.ui.unsent',
  ],
  /** Keys of localStorage that hold a sign-in or a link's token. */
  never: ['conductor.workbenchToken', 'conductor.adminToken', 'conductor.joined'],
  /** Keys of sessionStorage, which ends with the tab: never copied, being in no localStorage. */
  session: ['conductor.identityPass', 'conductor.inbox.landed'],
  /** No key of any storage: classes, themes, layouts, notifications, messages and files. */
  other: [
    'conductor-', 'conductor-brakeman-needs-you', 'conductor-dark', 'conductor-handoff-edge', 'conductor-light', 'conductor-line-target',
    'conductor-review-mark', 'conductor-review-mark-gutter', 'conductor-revision', 'conductor-shell', 'conductor.capture/1',
    'conductor.manifest.json', 'conductor.previewBridge',
  ],
}

describe('what is copied', () => {
  it("is never a sign-in or a link's token: the list is the page's own names of them, the preload's the same", () => {
    const token = source('composables/useWorkbenchToken.ts')
    expect([...SECRET_KEYS]).toEqual([named(token, 'STORAGE_KEY'), named(token, 'OLD_STORAGE_KEY'), named(source('utils/joined.ts'), 'JOINED_KEY')])
    expect([...SECRET_KEYS]).toEqual(NAMES.never)
    // Every key that file reads or writes in the browser's storage is one of the two.
    expect([...new Set([...token.matchAll(/localStorage\.\w+\((\w+)/g)].map((m) => m[1]))].sort()).toEqual(['OLD_STORAGE_KEY', 'STORAGE_KEY'])
    expect(preload.SECRET_KEYS).toEqual(SECRET_KEYS)
    expect(preload.CHOICE_KEY).toEqual(CHOICE_KEY)
  })
  it('is never what the server keeps: the list is every name the page reads its documents from and writes them to, and the three of its data folder, the preload\'s the same', () => {
    const uiState = source('composables/useUiState.ts')
    // The layout's: every key uiState.ts names. The sidebar's two older names are read into its own.
    const layout = source('utils/uiState.ts')
    const defined = ['uiState', 'editorLayout', 'editorTabs', 'sidebar'].map((f) => source(`utils/${f}.ts`)).join('\n')
    const layoutKeys = [...new Set([...layout.matchAll(/\b[A-Z_]+_KEY\b/g)].map((m) => m[0])), 'LEGACY_SIDEBAR_KEY', 'LEGACY_SIDEBAR_SIZE_KEY']
    const used = [
      ...layoutKeys.map((k) => named(defined, k)),
      named(source('utils/palette.ts'), 'RECENT_KEY'),
      named(source('utils/pins.ts'), 'PINS_KEY'),
      named(source('utils/runTiles.ts'), 'RUN_TILES_KEY'),
      named(uiState, 'UI_UNSENT_KEY'),
      named(source('utils/lastLaunch.ts'), 'LAST_LAUNCH_KEY'),
      named(source('utils/trialMemory.ts'), 'TRIAL_MEMORY_KEY'),
      named(source('utils/inbox.ts'), 'RECENT_KEY'),
    ]
    expect([...used].sort()).toEqual([...SERVER_KEYS].sort())
    expect([...SERVER_KEYS].sort()).toEqual(NAMES.server)
    expect(preload.SERVER_KEYS).toEqual(SERVER_KEYS)
    // The storage is read and written there by these alone, whose keys are the ones above; uiState.ts names each key it reads.
    expect(layout).not.toMatch(/(?:get|set)\(storage, (?![A-Z_]+_KEY\b)/)
    expect([...new Set([...uiState.matchAll(/\b(\w+)\(storage\(\)[,)]/g)].map((m) => m[1]))].sort()).toEqual(['layoutFromStorage', 'layoutToStorage', 'readPins', 'readRecent', 'readRunTiles', 'writePins', 'writeRecent', 'writeRunTiles'])
  })
  it("is known name by name: every key in the page's source is listed as copied, as the server's, or as never", () => {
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
    const all = { ...kept, 'nuxt-color-mode': 'dark', conductor: 'x', conductorial: 'x', ...Object.fromEntries([...SECRET_KEYS, ...SERVER_KEYS].map((k) => [k, 'never'])) }
    expect(preload.choicesIn(storage(all))).toEqual(kept)
    expect(checkedChoices(all)).toEqual(kept)
    const s = storage()
    preload.putChoicesBack(s, all)
    expect({ ...s }).toEqual(kept)
  })
})

describe('the kept file', () => {
  it('holds the last copy whole, for its owner alone, and a choice removed is gone from it', () => {
    const file = fresh()
    const k = keeperAt(file)
    k.take(A, { 'conductor.a': '1', 'conductor.b': '2' })
    k.take(A, { 'conductor.b': '3' })
    expect(readChoices(file)).toEqual({ 'conductor.b': '3' })
    expect(readdirSync(join(file, '..'))).toEqual(['choices.json'])
    if (process.platform !== 'win32') expect(statSync(file).mode & 0o777).toBe(0o600)
  })
  it('leaves out what is past a bound, each name logged once and no value, and keeps the rest', () => {
    const file = fresh()
    const log = vi.fn()
    const k = keeperAt(file, log)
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
    // At the bound of the whole exactly, all of it is kept; a byte past it, not.
    const exact = (more: number) => {
      const c: Record<string, string> = Object.fromEntries(Array.from({ length: n - 1 }, (_, i) => [`conductor.${i}`, 'v'.repeat(value)]))
      c['conductor.last'] = ''
      c['conductor.last'] = 'v'.repeat(bytes - Buffer.byteLength(JSON.stringify(c)) + more)
      return c
    }
    k.take(A, exact(0))
    expect(statSync(file).size).toBe(bytes)
    expect(readChoices(file)).toEqual(exact(0))
    k.take(A, exact(1))
    expect(Object.keys(readChoices(file)!)).toHaveLength(n - 1)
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
    // As chatUnread.ts writes it: 412 threads, each with the 64 message ids it remembers.
    const key = named(source('utils/chatUnread.ts'), 'UNREAD_KEY')!
    expect(key).toBe('conductor.chat.unread')
    const id = (n: number) => String(n).padStart(16, '0')
    const unread = Object.fromEntries(Array.from({ length: 412 }, (_, t) => [`session:${id(t)}`, { count: 64, openedAt: '', ids: Array.from({ length: 64 }, (_, i) => id(t * 64 + i)) }]))
    const s = storage({ 'conductor.chatWidth': 'full' })
    s.setItem(key, JSON.stringify(unread))
    expect(s.getItem(key)!.length).toBeGreaterThan(CHOICE_BOUNDS.value)
    const file = fresh()
    const k = keeperAt(file)
    k.take(A, { 'conductor.chatWidth': 'centred' })
    k.take(A, preload.choicesIn(s))
    expect(readChoices(file)).toEqual({ 'conductor.chatWidth': 'full' })
  })
  it('missing, broken or past its bounds, gives no choices and is made by the first copy', () => {
    const file = fresh()
    const log = vi.fn()
    for (const text of [undefined, '', '{not json', '[]', 'null', '{"conductor.a":1}', JSON.stringify({ 'conductor.a': 'v'.repeat(CHOICE_BOUNDS.value + 1) }), ' '.repeat(CHOICE_BOUNDS.bytes) + '{}']) {
      if (text !== undefined) writeFileSync(file, text)
      const k = new ChoiceKeeper(file, log)
      expect(k.putBack(A) ?? {}).toEqual({})
      k.take(A, { 'conductor.a': '1' })
      expect(readChoices(file)).toEqual({ 'conductor.a': '1' })
    }
    expect(log).not.toHaveBeenCalled()
  })
  it.skipIf(process.platform === 'win32' || process.getuid?.() === 0)('that could not be read is not replaced: nothing is written until a read succeeds, and what it holds is kept then', async () => {
    const file = fresh()
    const good = JSON.stringify({ 'conductor.chatWidth': 'centred', 'conductor.share.role': 'control' })
    writeFileSync(file, good)
    const untouched = () => {
      chmodSync(file, 0o600)
      expect(readFileSync(file, 'utf8')).toBe(good)
      chmodSync(file, 0)
    }
    chmodSync(file, 0)
    const log = vi.fn()
    const k = new ChoiceKeeper(file, log)
    const s = storage()
    page(k, A, s)
    k.take(A, preload.choicesIn(s))
    s.setItem('conductor.displayName', 'Ada')
    k.take(A, preload.choicesIn(s))
    await lastCopy(k, A, undefined)
    untouched()
    expect(log).toHaveBeenCalledTimes(1)
    // Read at last, as the page sends a copy: the page was never given what the file holds, so what it lacks was not removed.
    chmodSync(file, 0o600)
    const both = { ...JSON.parse(good), 'conductor.displayName': 'Ada' }
    for (let i = 0; i < 2; i++) {
      k.take(A, preload.choicesIn(s))
      expect(readChoices(file)).toEqual(both)
    }
    // The next page there is given it, and one removed from then on is gone.
    page(k, A, s)
    expect({ ...s }).toEqual(both)
    s.removeItem('conductor.share.role')
    k.take(A, preload.choicesIn(s))
    expect(readChoices(file)).toEqual({ 'conductor.chatWidth': 'centred', 'conductor.displayName': 'Ada' })
  })
  it('read late is held to the bounds with what the pages sent since', () => {
    const file = fresh()
    const { value, bytes } = CHOICE_BOUNDS
    const full = Object.fromEntries(Array.from({ length: bytes / value - 1 }, (_, i) => [`conductor.${i}`, 'v'.repeat(value)]))
    // Its name taken by a folder, the file cannot be read, on any system.
    mkdirSync(file)
    const log = vi.fn()
    const k = keeperAt(file, log)
    k.take(A, { 'conductor.a': 'a'.repeat(value), 'conductor.b': 'b' })
    expect(log.mock.calls.flat().join()).toContain('not read')
    rmSync(file, { recursive: true })
    writeFileSync(file, JSON.stringify(full))
    k.save()
    expect(statSync(file).size).toBeLessThanOrEqual(bytes)
    // One the page sent, and one the file alone held.
    expect(readChoices(file)).toMatchObject({ 'conductor.b': 'b', 'conductor.6': full['conductor.6'] })
  })
  it('that cannot be written once is logged, the copy held for the next page and written with the next, or at the quit', async () => {
    const file = fresh()
    const log = vi.fn()
    const k = keeperAt(file, log)
    k.take(A, { 'conductor.a': 'old' })
    // Its temporary name taken by a folder: the write fails.
    mkdirSync(file + '.tmp')
    k.take(A, { 'conductor.a': 'new' })
    expect(log).toHaveBeenCalledTimes(1)
    expect(readChoices(file)).toEqual({ 'conductor.a': 'old' })
    expect(k.putBack(B)).toEqual({ 'conductor.a': 'new' })
    rmSync(file + '.tmp', { recursive: true })
    // The same copy again, from the page at the new address.
    k.take(B, { 'conductor.a': 'new' })
    expect(readChoices(file)).toEqual({ 'conductor.a': 'new' })
    mkdirSync(file + '.tmp')
    k.take(B, { 'conductor.a': 'newer' })
    rmSync(file + '.tmp', { recursive: true })
    // At the quit, with no page left to ask.
    await lastCopy(k, B, undefined)
    expect(readChoices(file)).toEqual({ 'conductor.a': 'newer' })
  })
})

describe('what a page puts back', () => {
  it('is the last copy, at a new address: the next start, or the server restarted', () => {
    const file = fresh()
    keeperAt(file).take(A, { 'conductor.a': '1' })
    const k = new ChoiceKeeper(file, () => {})
    expect({ ...page(k, A, storage()) }).toEqual({ 'conductor.a': '1' })
    k.take(A, { 'conductor.a': '2' })
    expect({ ...page(k, B, storage()) }).toEqual({ 'conductor.a': '2' })
  })
  it("is nothing with no file yet: the released app's storage at a port that repeats is kept as it is, and makes the first file", () => {
    const file = fresh()
    const released = { 'conductor.chatWidth': 'centred', 'conductor.attention.settings': '{"chime":true}' }
    const all = { ...released, 'conductor.pins': '[]', 'conductor.joined': 'links', other: 'x' }
    const k = new ChoiceKeeper(file, () => {})
    const s = page(k, A, storage(all))
    expect({ ...s }).toEqual(all)
    k.take(A, preload.choicesIn(s))
    expect(readChoices(file)).toEqual(released)
  })
  it('is the copy whole at a port an earlier start had: the old values and a name removed since do not come back, there or in the file', () => {
    const file = fresh()
    const never = { ...Object.fromEntries([...SECRET_KEYS, ...SERVER_KEYS].map((n) => [n, 'its own'])), other: 'x' }
    const atA = page(new ChoiceKeeper(file, () => {}), A, storage({ ...never, 'conductor.x': '1', 'conductor.y': '1' }))
    keeperAt(file).take(A, preload.choicesIn(atA))
    const second = new ChoiceKeeper(file, () => {})
    const atB = page(second, B, storage())
    atB.setItem('conductor.x', '2')
    atB.removeItem('conductor.y')
    second.take(B, preload.choicesIn(atB))
    const third = new ChoiceKeeper(file, () => {})
    expect({ ...page(third, A, atA) }).toEqual({ ...never, 'conductor.x': '2' })
    third.take(A, preload.choicesIn(atA))
    expect(readChoices(file)).toEqual({ 'conductor.x': '2' })
    // The same where the server comes back to a port of this run, after another.
    page(third, B, atB).setItem('conductor.x', '3')
    third.take(B, preload.choicesIn(atB))
    expect({ ...page(third, A, atA) }).toEqual({ ...never, 'conductor.x': '3' })
  })
  it("is never the server's: a pins mirror and the unsent mark in an older file are not put back", () => {
    const file = fresh()
    writeFileSync(file, JSON.stringify({ 'conductor.pins': '[{"name":"A"}]', 'conductor.ui.unsent': '["pins"]', 'conductor.chatWidth': 'full' }))
    expect({ ...page(new ChoiceKeeper(file, () => {}), A, storage()) }).toEqual({ 'conductor.chatWidth': 'full' })
  })
  it('is never the last launch, the last trial or the answered items, which belong to one data folder: not from a page, nor from an older file', () => {
    const three = { 'conductor.launch.last': '{"agent":"codex"}', 'conductor-trial': '{"folder":"/a"}', 'conductor.inbox.recent': '[{"id":"a"}]' }
    const width = { 'conductor.chatWidth': 'full' }
    const older = fresh()
    writeFileSync(older, JSON.stringify({ ...three, ...width }))
    const sent = fresh()
    const k = keeperAt(sent)
    k.take(A, { ...three, ...width })
    expect(JSON.parse(readFileSync(sent, 'utf8'))).toEqual(width)
    for (const file of [older, sent]) expect({ ...page(new ChoiceKeeper(file, () => {}), B, storage()) }).toEqual(width)
    expect(preload.choicesIn(storage({ ...three, ...width }))).toEqual(width)
  })
  it('is nothing for a later page at the address, whose storage is the newest: a reload and a second window before the next copy', () => {
    const file = fresh()
    keeperAt(file).take(A, { 'conductor.x': '1', 'conductor.z': '1' })
    const k = new ChoiceKeeper(file, () => {})
    const s = page(k, A, storage())
    k.take(A, preload.choicesIn(s))
    s.setItem('conductor.x', '2')
    s.removeItem('conductor.z')
    expect({ ...page(k, A, s) }).toEqual({ 'conductor.x': '2' })
  })
  it('is given to every page that asks at a new address before a copy came from there: two windows that start together, the storage empty for both', () => {
    const file = fresh()
    const copy = { 'conductor.x': '1', 'conductor.z': '1' }
    const k = keeperAt(file)
    k.take(A, copy)
    const first = k.putBack(B)
    const second = k.putBack(B)
    expect([first, second]).toEqual([copy, copy])
    // Each in a process of its own: the second sees nothing yet of what the first wrote.
    for (const given of [first, second]) {
      const s = storage()
      preload.putChoicesBack(s, given!)
      expect(preload.choicesIn(s)).toEqual(copy)
      k.take(B, preload.choicesIn(s))
      expect(readChoices(file)).toEqual(copy)
      expect(k.putBack(B)).toBeNull()
    }
  })
  it("is nothing for a reload at the new address, after its first copy and then the late one of a page left at the old", () => {
    const k = keeperAt(fresh())
    k.take(A, { 'conductor.x': '1' })
    k.putBack(B)
    k.take(B, { 'conductor.x': '1' })
    k.take(A, { 'conductor.x': 'late' })
    expect(k.putBack(B)).toBeNull()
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
    keeperAt(file).take(A, { 'conductor.a': '1' })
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
      if (channel === 'conductor:choices:get') return { copy: keeper.putBack(A) }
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
  it("go as the page is left though it sent the same before: another window's came in between", () => {
    preload.keepChoices()
    const first = { ...on }
    expect(sent).toEqual([[keep, { 'conductor.a': '1' }, true]])
    preload.keepChoices()
    s.setItem('conductor.a', 'left')
    on.pagehide!()
    // As the first window sent it, and no look of its own in between.
    s.setItem('conductor.a', '1')
    sent.length = 0
    first.pagehide!()
    expect(sent).toEqual([[keep, { 'conductor.a': '1' }, true]])
    expect(keeper.putBack(B)).toEqual({ 'conductor.a': '1' })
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
  it("is read in the page, tokens and what the server keeps left out there, and nothing is taken from one that fails or does not answer in time", async () => {
    const file = fresh()
    const k = keeperAt(file)
    const all = { 'conductor.a': '1', 'conductor-color-mode': 'light', other: 'x', ...Object.fromEntries([...SECRET_KEYS, ...SERVER_KEYS].map((n) => [n, 'never'])) }
    const run = vi.fn(async (_world: number, [s]: { code: string }[]) => new Function('localStorage', `return ${s!.code}`)(all) as unknown)
    await lastCopy(k, A, { executeJavaScriptInIsolatedWorld: run })
    const copy = { 'conductor.a': '1', 'conductor-color-mode': 'light' }
    expect(await run.mock.results[0]!.value).toEqual(copy)
    expect(run.mock.calls[0]![1]).toEqual([{ code: READ_CHOICES }])
    expect(readChoices(file)).toEqual(copy)
    await lastCopy(k, A, undefined)
    await lastCopy(k, A, { executeJavaScriptInIsolatedWorld: () => Promise.reject(new Error('gone')) })
    await lastCopy(k, A, { executeJavaScriptInIsolatedWorld: () => new Promise(() => {}) }, 5)
    expect(readChoices(file)).toEqual(copy)
  })
})

describe('the two messages', () => {
  let origin = A
  const file = fresh()
  registerIpc({ origin: () => origin, choices: new ChoiceKeeper(file, () => {}) } as never)
  const frame = (o: string, parent: unknown = null, id = 1) => ({ origin: o, url: o + '/', parent, frameTreeNodeId: id })
  const call = (channel: string, senderFrame: unknown, arg?: unknown, main: unknown = senderFrame) => {
    const e: Record<string, unknown> = { sender: { mainFrame: main }, senderFrame }
    listeners.get(channel)!(e, arg)
    return e.returnValue
  }
  it("answer the workbench's main frame alone, and every other page at once with nothing", () => {
    const main = frame(A)
    expect(call('conductor:choices:get', main)).toEqual({ copy: null })
    for (const f of [frame(B), frame('http://localhost:4001'), frame('https://evil.example'), null]) {
      expect(call('conductor:choices:get', f)).toBeNull()
      expect(call('conductor:choices:keep', f, { 'conductor.a': '1' })).toBeNull()
    }
    expect(call('conductor:choices:keep', frame(A, main, 2), { 'conductor.a': '1' }, main)).toBeNull()
    expect(existsSync(file)).toBe(false)
    expect(call('conductor:choices:keep', main, { 'conductor.a': '1' })).toBe(true)
    expect(readChoices(file)).toEqual({ 'conductor.a': '1' })
  })
  it('take the last copy of a page left once its server stopped, and once another took its place; that page is given nothing', () => {
    for (const [now, value] of [['', '2'], [B, '3']] as const) {
      origin = now
      if (now) expect(call('conductor:choices:get', frame(B))).toEqual({ copy: { 'conductor.a': '2' } })
      expect(call('conductor:choices:get', frame(A))).toBeNull()
      expect(call('conductor:choices:keep', frame(A), { 'conductor.a': value })).toBe(true)
      expect(readChoices(file)).toEqual({ 'conductor.a': value })
    }
    expect(call('conductor:choices:keep', frame('http://127.0.0.1:4003'), { 'conductor.a': 'x' })).toBeNull()
  })
})
