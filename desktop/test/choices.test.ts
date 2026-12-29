import { existsSync, mkdtempSync, readdirSync, readFileSync, rmSync, statSync, writeFileSync } from 'node:fs'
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
const { CHOICE_BOUNDS, CHOICE_PREFIX, checkedChoices, ChoiceKeeper, lastCopy, READ_CHOICES, readChoices, SECRET_KEYS } = await import('../src/choices')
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

describe('what is copied', () => {
  const source = (path: string) => readFileSync(join(__dirname, '../../web/app', path), 'utf8')
  const named = (text: string, name: string) => new RegExp(`const ${name} = '([^']+)'`).exec(text)?.[1]
  it("is never a sign-in or a link's token: the list is the page's own names of them, the preload's the same", () => {
    const token = source('composables/useWorkbenchToken.ts')
    expect([...SECRET_KEYS]).toEqual([named(token, 'STORAGE_KEY'), named(token, 'OLD_STORAGE_KEY'), named(source('utils/joined.ts'), 'JOINED_KEY')])
    // Every key that file reads or writes in the browser's storage is one of the two.
    expect([...new Set([...token.matchAll(/localStorage\.\w+\((\w+)/g)].map((m) => m[1]))].sort()).toEqual(['OLD_STORAGE_KEY', 'STORAGE_KEY'])
    expect(preload.SECRET_KEYS).toEqual(SECRET_KEYS)
    expect(preload.CHOICE_PREFIX).toBe(CHOICE_PREFIX)
  })
  it("is the page's conductor. keys alone, at both ends", () => {
    const all = { 'conductor.chatWidth': 'full', 'nuxt-color-mode': 'dark', ...Object.fromEntries(SECRET_KEYS.map((k) => [k, 'secret'])) }
    expect(preload.choicesIn(storage(all))).toEqual({ 'conductor.chatWidth': 'full' })
    expect(checkedChoices(all)).toEqual({ 'conductor.chatWidth': 'full' })
    const s = storage()
    preload.putChoicesBack(s, { fresh: false, choices: all })
    expect({ ...s }).toEqual({ 'conductor.chatWidth': 'full' })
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
  it('keeps the copy before when the new one is past a bound, or is not one', () => {
    const file = fresh()
    const log = vi.fn()
    const k = new ChoiceKeeper(file, log)
    const { keys, key, value, bytes } = CHOICE_BOUNDS
    const many = (n: number) => Object.fromEntries(Array.from({ length: n }, (_, i) => [`conductor.${i}`, '1']))
    const long = (n: number) => 'conductor.'.padEnd(n, 'k')
    // At each bound: taken.
    for (const at of [many(keys), { [long(key)]: '1' }, { 'conductor.v': 'v'.repeat(value) }]) {
      k.take(A, at)
      expect(readChoices(file)).toEqual(at)
    }
    const before = { 'conductor.a': '1' }
    k.take(A, before)
    expect(log).not.toHaveBeenCalled()
    const whole = Object.fromEntries(Array.from({ length: Math.ceil(bytes / value) }, (_, i) => [`conductor.${i}`, 'v'.repeat(value)]))
    const past = [many(keys + 1), { [long(key + 1)]: '1' }, { 'conductor.v': 'v'.repeat(value + 1) }, whole, { 'conductor.a': 2 }, null, 'x', ['conductor.a']]
    for (const raw of past) {
      k.take(A, raw)
      expect(readChoices(file)).toEqual(before)
    }
    expect(log).toHaveBeenCalledTimes(past.length)
  })
  it('missing, empty, broken or past its bounds, gives no choices and touches nothing', () => {
    const file = fresh()
    const none = () => expect(new ChoiceKeeper(file, () => {}).putBack(A)).toEqual({ fresh: false, choices: {} })
    none()
    for (const text of ['', '{not json', '[]', 'null', '{"conductor.a":1}', JSON.stringify({ 'conductor.a': 'v'.repeat(CHOICE_BOUNDS.value + 1) }), ' '.repeat(CHOICE_BOUNDS.bytes) + '{}']) {
      writeFileSync(file, text)
      none()
    }
  })
  it('that cannot be written is logged, and throws nothing', () => {
    const log = vi.fn()
    const at = fresh()
    writeFileSync(at, '{}')
    new ChoiceKeeper(join(at, 'under-a-file', 'choices.json'), log).take(A, { 'conductor.a': '1' })
    expect(log).toHaveBeenCalledTimes(1)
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
  beforeEach(() => {
    vi.useFakeTimers()
    sent.length = 0
    for (const n of Object.keys(on)) delete on[n]
    s = storage()
    doc.visibilityState = 'visible'
    vi.stubGlobal('localStorage', s)
    vi.stubGlobal('document', doc)
    vi.stubGlobal('window', { addEventListener: doc.addEventListener })
    app = (channel, arg, sync) => {
      if (channel === 'conductor:choices:get') return { fresh: false, choices: { 'conductor.a': '1' } }
      return void sent.push([channel, arg, sync])
    }
  })
  afterEach(() => {
    vi.useRealTimers()
    vi.unstubAllGlobals()
  })
  const keep = 'conductor:choices:keep'
  it('go every few seconds when something changed, as the page is hidden, and as it is left, waited for', () => {
    preload.keepChoices()
    expect(s.getItem('conductor.a')).toBe('1')
    vi.advanceTimersByTime(preload.COPY_EVERY_MS)
    expect(sent).toEqual([[keep, { 'conductor.a': '1' }, false]])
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
    const file = fresh()
    const k = new ChoiceKeeper(file, () => {})
    const all = { 'conductor.a': '1', other: 'x', ...Object.fromEntries(SECRET_KEYS.map((n) => [n, 'secret'])) }
    const run = vi.fn(async (_world: number, [s]: { code: string }[]) => new Function('localStorage', `return ${s!.code}`)(all) as unknown)
    await lastCopy(k, A, { executeJavaScriptInIsolatedWorld: run })
    expect(await run.mock.results[0]!.value).toEqual({ 'conductor.a': '1' })
    expect(run.mock.calls[0]![1]).toEqual([{ code: READ_CHOICES }])
    expect(readChoices(file)).toEqual({ 'conductor.a': '1' })
    await lastCopy(k, A, undefined)
    await lastCopy(k, A, { executeJavaScriptInIsolatedWorld: () => Promise.reject(new Error('gone')) })
    await lastCopy(k, A, { executeJavaScriptInIsolatedWorld: () => new Promise(() => {}) }, 5)
    expect(readChoices(file)).toEqual({ 'conductor.a': '1' })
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
    origin = B
    expect(call('conductor:choices:keep', frame(A), { 'conductor.a': 'late' })).toBeNull()
    expect(readChoices(file)).toEqual({ 'conductor.a': '2' })
    expect(call('conductor:choices:get', frame(B))).toEqual({ fresh: true, choices: { 'conductor.a': '2' } })
  })
})
