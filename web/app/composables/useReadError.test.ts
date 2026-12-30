import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from './useApi'
import { connection, useReadError } from './useReadError'

// A page that reads again by itself says no failure to reach the server over what it shows while the connection is away (#1413): the
// bar at the foot does, and an alert would move the page.

const network = () => new ApiError(0, 'network', 'Cannot reach the server')
const busy = () => new ApiError(503, 'busy', 'the server is busy')
const drop = () => {
  away = true
  for (const f of connection.dropped) f()
}
let away: boolean
let shown: boolean
let unmount: Array<() => void>

beforeEach(() => {
  away = false
  shown = true
  unmount = []
  connection.away = () => away
  vi.stubGlobal('onBeforeUnmount', (f: () => void) => unmount.push(f))
})
afterEach(() => {
  for (const f of unmount) f()
  connection.away = () => false
  vi.unstubAllGlobals()
})

describe("a page's own failed read", () => {
  it('is not said over what is shown while the connection is away, and is said while it is up', () => {
    const r = useReadError(() => shown)
    drop()
    r.failed(network())
    r.failed(new ApiError(502, 'http_error', 'Bad Gateway'))
    expect(r.error.value).toBe('')
    away = false
    r.failed(network())
    expect(r.error.value).toBe('Cannot reach the server')
  })

  it('that failed just before the drop was noticed is taken back', () => {
    const r = useReadError(() => shown)
    r.failed(network())
    expect(r.error.value).toBe('Cannot reach the server')
    drop()
    expect(r.error.value).toBe('')
  })

  it('is said while nothing is shown, and a drop leaves it', () => {
    shown = false
    const r = useReadError(() => shown)
    drop()
    r.failed(network())
    drop()
    expect(r.error.value).toBe('Cannot reach the server')
  })

  it("is said in the server's own words, which a drop and a read that reaches nothing leave", () => {
    const r = useReadError(() => shown)
    drop()
    r.failed(busy())
    r.failed(network())
    drop()
    expect(r.error.value).toBe('the server is busy')
  })

  it('leaves what a write said, and is told nothing once the page is gone', () => {
    const r = useReadError(() => shown)
    r.failed(network())
    r.error.value = 'Not sent'
    drop()
    expect(r.error.value).toBe('Not sent')
    const before = connection.dropped.size
    for (const f of unmount.splice(0)) f()
    expect(connection.dropped.size).toBe(before - 1)
  })
})
