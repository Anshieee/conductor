import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { computed, nextTick, ref, watch, type Ref } from 'vue'
import { decisionsLive } from './useDecisions'
import { inboxLive } from './useInbox'
import { useAttention } from './useAttention'

// The events stream has one owner, whichever page asked for it (#1413): Try now from another caller ends the stream before and leaves
// one open, and what the stores say of a read that failed while the connection is away is the bar's. fetch and the app's other
// composables are stubbed; the owner's clock and timers are proved apart (utils/eventsLink.test.ts).
interface Stream {
  signal: AbortSignal
  answer: () => void
  end: () => void
}
const streams: Stream[] = []
const list = vi.fn()
const token = ref('workbench-token')
const gated = ref(false)

beforeEach(() => {
  streams.length = 0
  list.mockReset().mockResolvedValue([])
  token.value = 'workbench-token'
  gated.value = false
  const state = new Map<string, Ref<unknown>>()
  vi.stubGlobal('useState', (key: string, init: () => unknown) => {
    if (!state.has(key)) state.set(key, ref(init()))
    return state.get(key)
  })
  vi.stubGlobal('computed', computed)
  vi.stubGlobal('watch', watch)
  vi.stubGlobal('useWorkbenchToken', () => ({ token, gated, answered: () => {} }))
  vi.stubGlobal('useApiBase', () => ({ httpBase: ref('http://api.test') }))
  vi.stubGlobal('useSessions', () => ({ list, listRuns: async () => [], getRun: async () => null }))
  vi.stubGlobal('useEvents', () => ({ routes: ref({}), retain: () => {}, settle: () => {}, reset: () => {}, onEvent: () => () => {} }))
  vi.stubGlobal('useChatUnread', () => ({}))
  vi.stubGlobal('useLine', () => ({}))
  vi.stubGlobal('useLinkOpens', () => ({}))
  vi.stubGlobal('localStorage', { getItem: () => null, setItem: () => {} })
  vi.stubGlobal('window', globalThis)
  vi.stubGlobal('document', { visibilityState: 'visible' })
  vi.stubGlobal(
    'fetch',
    vi.fn(
      (_url: string, init: RequestInit) =>
        new Promise<Response>((resolve, reject) => {
          const signal = init.signal!
          signal.addEventListener('abort', () => reject(new DOMException('aborted', 'AbortError')))
          let body!: ReadableStreamDefaultController<Uint8Array>
          streams.push({
            signal,
            answer: () => {
              resolve(new Response(new ReadableStream({ start: (c) => void (body = c) }), { status: 200, headers: { 'content-type': 'text/event-stream' } }))
              body.enqueue(new TextEncoder().encode('event: snapshot\ndata: []\n\n'))
            },
            end: () => body.close(),
          })
        }),
    ),
  )
})
afterEach(() => {
  useAttention().stop()
  vi.unstubAllGlobals()
})

const open = () => streams.filter((s) => !s.signal.aborted).length

describe("the app's one events stream", () => {
  it('Try now from a second caller ends the first stream, and one is open after', async () => {
    const first = useAttention()
    first.start()
    expect(open()).toBe(1)
    const second = useAttention()
    second.start()
    expect(streams, 'started once').toHaveLength(1)
    second.tryNow()
    expect(streams).toHaveLength(2)
    expect([streams[0]!.signal.aborted, open()]).toEqual([true, 1])
    expect(first.trying.value).toBe(true)
    streams[1]!.answer()
    await vi.waitFor(() => expect(first.connected.value).toBe(true))
    expect([first.trying.value, open()]).toEqual([false, 1])
  })

  it('a drop leaves no error over what was read; before anything was read, and with another token, it does', async () => {
    const live = useAttention()
    live.start()
    list.mockRejectedValue(new Error('Cannot reach the server'))
    streams[0]!.answer()
    await vi.waitFor(() => expect(live.loaded.value).toBe(true))
    streams[0]!.end()
    await vi.waitFor(() => expect(list).toHaveBeenCalled())
    await new Promise((r) => setTimeout(r, 0))
    expect([live.connected.value, live.error.value]).toEqual([false, ''])
    expect([decisionsLive().away(), inboxLive().away()]).toEqual([true, true])
    token.value = 'another-token'
    await nextTick()
    await live.refresh()
    expect(live.error.value).toBe('Cannot reach the server')
    expect(decisionsLive().away()).toBe(false)
  })

  it('the page to connect ends the stream and opens none', async () => {
    const live = useAttention()
    live.start()
    gated.value = true
    await nextTick()
    expect([streams.length, open()]).toEqual([1, 0])
    live.tryNow()
    expect(streams).toHaveLength(1)
    gated.value = false
    await nextTick()
    expect([streams.length, open()]).toEqual([2, 1])
  })
})
