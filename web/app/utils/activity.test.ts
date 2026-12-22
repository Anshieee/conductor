import { describe, expect, it } from 'vitest'
import { formedCrew } from './activity'
import type { ActivityEntry } from '~/utils/protocol'

const at = '2026-10-03T10:00:00Z'

describe('formedCrew', () => {
  const planned = (over: Partial<ActivityEntry> = {}): ActivityEntry => ({ at, type: 'link', message: 'planned WEB-7 for a crew', url: 'https://203.0.113.5/dispatch/WEB/7', ...over })

  it('offers the ticket whose plan waits, at its path on this workbench', () => {
    expect(formedCrew('lead', planned())).toEqual({ title: 'lead planned WEB-7 for a crew', path: '/dispatch/WEB/7' })
  })

  it('ignores other link entries and other types', () => {
    expect(formedCrew('s', planned({ message: 'link created: for the PR (view)' }))).toBeNull()
    expect(formedCrew('s', planned({ message: 'published at the rendezvous', url: 'http://h/sessions/s1' }))).toBeNull()
    expect(formedCrew('s', planned({ url: undefined }))).toBeNull()
    expect(formedCrew('s', planned({ type: 'status' }))).toBeNull()
  })

  it("refuses a URL that is not that ticket's page", () => {
    for (const url of ['http://h/sessions/s1', 'http://h/dispatch/WEB/8', 'http://h/dispatch/WEB/7/../../../admin', 'not a url']) expect(formedCrew('s', planned({ url })), url).toBeNull()
  })
})
