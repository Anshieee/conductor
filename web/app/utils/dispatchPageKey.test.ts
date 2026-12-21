import { describe, expect, it } from 'vitest'
import { effect } from 'vue'
import { makeProjectPageAgain, projectPageKey } from './dispatchPageKey'

describe("a project's page key", () => {
  it("is the page's address until the page is made again for its key, then changes, for that key alone, as Nuxt's render reads it", () => {
    const route = (project: string) => ({ params: { project } })
    expect(projectPageKey(route('PKA'))).toBe('/dispatch/PKA')
    let seen = ''
    let runs = 0
    effect(() => {
      runs++
      seen = projectPageKey(route('PKA'))
    })
    expect(runs).toBe(1)
    makeProjectPageAgain('pka')
    expect(seen).toBe('/dispatch/PKA#1')
    expect(runs).toBe(2)
    expect(projectPageKey(route('PKB'))).toBe('/dispatch/PKB')
    makeProjectPageAgain('PKA')
    expect(seen).toBe('/dispatch/PKA#2')
  })
})
