import { afterEach, describe, expect, it, vi } from 'vitest'
import { sha256Hex } from './publication'
import { MAX_TICKET_EXTERNAL_SEARCH } from './protocol'
import { descriptionDiffersFrom, externalSearchable, imageCaption, importReady, sendPress } from './tracker'
import { checkHost, checksWords, githubHref, githubStateWords, linkStateWords, ownersWords, parseGitHubRef, readAge, readIsStale, refWords, trackerRefusalWords, type GitHubRef } from './tracker'
import { MAX_TRIED_IMAGES, pendingImages, READ_CLAIM_MS, readsOnOpen, SYNC_NO_REPLY, syncFailureWords, syncWords, TriedImages, type SyncResult } from './tracker'
import type { ExternalSnapshot } from '~/composables/useDispatch'

// A GitHub item's reference as the server's parse reads it (internal/tracker/ref.go): the same table as TestParseGitHubURLs in
// internal/tracker/ref_test.go, row for row, so the app and the server never disagree on what a reference is.

const o = { hosts: ['ghe.example.test'] }
const lo = { loopback: true }
const ref = (host: string, space: string, kind: GitHubRef['kind'], id: string): GitHubRef => ({ host, space, kind, id })

describe("a GitHub item's reference (TestParseGitHubURLs' table)", () => {
  const ok: Array<[string, string, typeof o | typeof lo, GitHubRef]> = [
    ['https://github.com/octo-example/widgets/issues/42', '', o, ref('github.com', 'octo-example/widgets', 'issue', '42')],
    ['https://github.com/octo-example/widgets/pull/43', '', o, ref('github.com', 'octo-example/widgets', 'change', '43')],
    ['  https://GitHub.com/Octo-Example/Widgets.js/pull/43  ', '', o, ref('github.com', 'Octo-Example/Widgets.js', 'change', '43')],
    ['octo-example/widgets#12', '', o, ref('github.com', 'octo-example/widgets', 'issue', '12')],
    ['#12', 'octo-example/widgets', o, ref('github.com', 'octo-example/widgets', 'issue', '12')],
    ['#12', 'https://github.com/octo-example/widgets', o, ref('github.com', 'octo-example/widgets', 'issue', '12')],
    ['#12', 'https://github.com/octo-example/widgets.git/', o, ref('github.com', 'octo-example/widgets', 'issue', '12')],
    ['#12', 'https://github.com/octo-example/widgets/issues', o, ref('github.com', 'octo-example/widgets', 'issue', '12')],
    ['#12', 'https://github.com/octo-example/widgets/issues/', o, ref('github.com', 'octo-example/widgets', 'issue', '12')],
    ['octo-example/other#5', 'https://ghe.example.test/team/tool/issues', o, ref('ghe.example.test', 'octo-example/other', 'issue', '5')],
    ['#12', 'git@github.com:octo-example/widgets.git', o, ref('github.com', 'octo-example/widgets', 'issue', '12')],
    ['#12', 'ssh://git@github.com:22/octo-example/widgets.git', o, ref('github.com', 'octo-example/widgets', 'issue', '12')],
    ['#12', 'git@ghe.example.test:team/tool.git', o, ref('ghe.example.test', 'team/tool', 'issue', '12')],
    ['team/other#3', 'git@ghe.example.test:team/tool.git', o, ref('ghe.example.test', 'team/other', 'issue', '3')],
    ['https://ghe.example.test/team/tool/issues/9', '', o, ref('ghe.example.test', 'team/tool', 'issue', '9')],
    ['http://127.0.0.1:8123/team/tool/issues/9', '', lo, ref('127.0.0.1:8123', 'team/tool', 'issue', '9')],
    ['https://github.com/octo-example/widgets/issues/18446744073709551615', '', o, ref('github.com', 'octo-example/widgets', 'issue', '18446744073709551615')],
  ]
  it.each(ok)('reads %j (in %j)', (raw, def, opts, want) => {
    expect(parseGitHubRef(raw, def, opts)).toEqual(want)
  })

  const refused: Array<[string, string, Record<string, unknown>]> = [
    ['https://gitlab.example/octo/widgets/issues/1', '', o],
    ['https://ghe.other.test/team/tool/issues/9', '', o],
    ['https://github.com/octo-example/widgets/issues/42?x=1', '', o],
    ['https://github.com/octo-example/widgets/issues/42?', '', o],
    ['https://github.com/octo-example/widgets/issues/42#issuecomment-1', '', o],
    ['https://github.com/octo-example/widgets/issues/42/files', '', o],
    ['https://github.com/octo-example/widgets/pulls/42', '', o],
    ['https://github.com/octo-example/widgets/issues/042', '', o],
    ['https://github.com/octo-example/widgets/issues/0', '', o],
    ['https://github.com/octo-example/widgets/issues/1x', '', o],
    ['https://github.com/octo-example/widgets/issues/123456789012345678901', '', o],
    ['https://github.com:8443/octo-example/widgets/issues/42', '', o],
    ['https://user@github.com/octo-example/widgets/issues/42', '', o],
    ['http://github.com/octo-example/widgets/issues/42', '', o],
    ['http://127.0.0.1:8123/team/tool/issues/9', '', o],
    ['http://ghe.example.test/team/tool/issues/9', '', { hosts: ['ghe.example.test'], loopback: true }],
    ['ftp://github.com/octo-example/widgets/issues/42', '', o],
    ['https://github.com/octo_example/widgets/issues/42', '', o],
    ['https://github.com/octo-example/../issues/42', '', o],
    ['#12', '', o],
    ['12', 'octo-example/widgets', o],
    ['octo-example#12', '', o],
    ['', '', o],
    ['https://gİthub.com/octo-example/widgets/issues/42', '', o],
    ['https://g%C4%B0thub.com/octo-example/widgets/issues/42', '', o],
    ['https://ghe.example.test./team/tool/issues/9', '', o],
    ['http://localhost:1@evil.example/team/tool/issues/9', '', lo],
    ['http://127.0.0.2:8123/team/tool/issues/9', '', lo],
    ['#12', 'git@gİthub.com:octo-example/widgets.git', o],
    // A repository's issues list is the repository; no other path past its name is one.
    ['#12', 'https://github.com/octo-example/widgets/issues/12', o],
    ['#12', 'https://github.com/octo-example/widgets/pulls', o],
    ['#12', 'https://github.com/octo-example/widgets/wiki', o],
    ['#12', 'https://github.com/octo-example/widgets/issues?q=is%3Aopen', o],
    ['#12', 'https://github.com/octo-example/widgets/issues#top', o],
    ['#12', 'https://github.com/octo-example/widgets/issues/new', o],
    ['#12', 'git@github.com:octo-example/widgets/issues', o],
  ]
  it.each(refused)('refuses %j (in %j)', (raw, def, opts) => {
    expect(parseGitHubRef(raw, def, opts)).toBeNull()
  })

  it('says a reference as a person writes it', () => {
    expect(refWords(ref('github.com', 'octo-example/widgets', 'change', '43'))).toBe('octo-example/widgets#43')
  })

  it("judges a host as the server's CheckHost does, a loopback form only with the switch", () => {
    for (const h of ['github.com', 'ghe.example.test', 'a.b-c.d', 'xn--github-qyd.com', 'a1.example']) expect(checkHost(h)).toBe(true)
    for (const h of ['', 'GitHub.com', 'github.com.', '.github.com', 'git..hub.com', '-a.example', 'a-.example', 'a_b.example', 'gİthub.com', 'github.com:443', 'user@github.com', 'github.com/x', 'localhost:8123', '127.0.0.1:8123', 'ghe', 'd0e1f2a3b4c5d6e7f8091a2b3c4d5e6f7a8b9c0d'])
      expect(checkHost(h)).toBe(false)
    expect(checkHost('127.0.0.1:8123', true)).toBe(true)
    expect(checkHost('127.0.0.2:8123', true)).toBe(false)
  })
})

describe("the one rule of what of GitHub's text is a link", () => {
  it('is an https address on the item’s own host, as written', () => {
    expect(githubHref('https://github.com/octo-example/widgets/issues/42', 'github.com')).toBe('https://github.com/octo-example/widgets/issues/42')
    expect(githubHref('https://github.com/octo-example/widgets/actions/runs/1/job/2', 'github.com')).toBe('https://github.com/octo-example/widgets/actions/runs/1/job/2')
    expect(githubHref('https://ghe.example.test/team/tool/pull/9', 'ghe.example.test')).toBe('https://ghe.example.test/team/tool/pull/9')
  })

  it.each([
    ['http://github.com/octo-example/widgets/issues/42', 'github.com'],
    ['javascript:alert(1)', 'github.com'],
    ['JavaScript://github.com/%0aalert(1)', 'github.com'],
    ['data:text/html,<script>alert(1)</script>', 'github.com'],
    ['//github.com/octo-example/widgets/issues/42', 'github.com'],
    ['https://ci.example/builds/1', 'github.com'],
    ['https://github.com.evil.example/x', 'github.com'],
    ['https://evil.example/https://github.com/x', 'github.com'],
    ['https://user@github.com/x', 'github.com'],
    ['https://github.com:8443/x', 'github.com'],
    ['https://GitHub.com/x', 'github.com'],
    ['https://github.com/x y', 'github.com'],
    ['https://ghe.example.test/x', 'github.com'],
    // A loopback item's address (the tests' fake) is never a link: http, and no loopback host is a token's host here.
    ['http://127.0.0.1:8123/team/tool/issues/9', '127.0.0.1:8123'],
    ['https://127.0.0.1:8123/team/tool/issues/9', '127.0.0.1:8123'],
    ['https://github.com/x', ''],
    ['', 'github.com'],
  ])('is never %j on %j', (url, host) => {
    expect(githubHref(url, host)).toBeNull()
  })
})

describe("GitHub's words", () => {
  it("says GitHub's state of an item in its own words", () => {
    expect(githubStateWords({ state: 'open' })).toEqual({ key: 'open', label: 'Open' })
    expect(githubStateWords({ state: 'closed', stateReason: 'completed' })).toEqual({ key: 'closed', label: 'Closed as completed' })
    expect(githubStateWords({ state: 'closed', stateReason: 'not_planned' }).label).toBe('Closed as not planned')
    expect(githubStateWords({ state: 'closed' }).label).toBe('Closed')
    expect(githubStateWords({ state: 'closed', merged: true })).toEqual({ key: 'merged', label: 'Merged' })
    expect(githubStateWords({ state: 'merged' }).key).toBe('merged')
  })

  it("says the field owners", () => {
    expect(ownersWords({ title: 'github', description: 'github' })).toBe('Title: GitHub · Description: GitHub')
    expect(ownersWords({ title: 'dispatch', description: 'github' })).toBe('Title: Dispatch · Description: GitHub')
  })

  it("says a link's read state", () => {
    expect(linkStateWords({ state: 'open', merged: false }).label).toBe('Open')
    expect(linkStateWords({ state: 'closed', merged: true }).label).toBe('Merged')
    expect(linkStateWords({ state: 'closed', merged: false }).label).toBe('Closed')
    expect(linkStateWords({ merged: false }).key).toBe('unknown')
  })

  it("says a read's age, and reads again past ten minutes", () => {
    const now = Date.parse('2026-11-16T12:00:00Z')
    expect(readAge('2026-11-16T11:55:00Z', now)).toBe('read 5m ago')
    expect(readAge(undefined, now)).toBe('not read yet')
    expect(readIsStale(undefined, now)).toBe(true)
    expect(readIsStale('2026-11-16T11:55:00Z', now)).toBe(false)
    expect(readIsStale('2026-11-16T11:49:59Z', now)).toBe(true)
    expect(readIsStale('not a time', now)).toBe(true)
  })
})

describe("a link's checks", () => {
  const sum = (p: Partial<Parameters<typeof checksWords>[0]>) => ({ passed: 0, failed: 0, pending: 0, other: 0, incomplete: false, omitted: 0, ...p })
  it('are counted in words', () => {
    expect(checksWords(sum({ passed: 3, failed: 1, pending: 2 })).counts).toBe('3 passed · 1 failed · 2 pending')
    expect(checksWords(sum({})).counts).toBe('no checks')
    expect(checksWords(sum({ passed: 2 })).allPassed).toBe(true)
  })

  it('never say all passed when the set is cut, and say how many were not read', () => {
    const cut = checksWords(sum({ passed: 4, incomplete: true, omitted: 3 }))
    expect(cut.allPassed).toBe(false)
    expect(cut.incomplete).toBe('incomplete: 3 checks not read, see them on GitHub')
    expect(checksWords(sum({ passed: 4, incomplete: true, omitted: 1 })).incomplete).toBe('incomplete: 1 check not read, see them on GitHub')
    expect(checksWords(sum({ passed: 4, incomplete: true })).incomplete).toBe('incomplete: some checks not read, see them on GitHub')
    expect(checksWords(sum({ passed: 4 })).incomplete).toBe('')
  })

  it('kept from an earlier read say when they were read, never as the last read whole (#989)', () => {
    const now = Date.parse('2026-11-18T12:00:00Z')
    const kept = checksWords(sum({ passed: 2, incomplete: true, readAt: '2026-11-18T11:48:00Z' }), now)
    expect(kept.allPassed).toBe(false)
    expect(kept.incomplete).toBe('checks as read 12m ago: not read again with the last read')
    expect(checksWords(sum({ passed: 2, incomplete: true, omitted: 3, readAt: '2026-11-18T11:48:00Z' }), now).incomplete).toBe(
      'checks as read 12m ago: not read again with the last read; 3 checks not read, see them on GitHub',
    )
  })
})

describe("the tracker's refusals", () => {
  it.each(['no_token', 'token_refused', 'token_permission', 'external_not_found', 'moved', 'external_linked', 'rate_limited', 'tracker_unavailable', 'tracker_bound', 'tracker_busy'])('words %s', (code) => {
    const w = trackerRefusalWords(code, 'the server said')
    expect(w).not.toBe('the server said')
    expect(w.length).toBeGreaterThan(10)
  })
  it("says the token's refusal points at Settings, and keeps the server's words for any other", () => {
    expect(trackerRefusalWords('no_token', '')).toContain('Settings')
    expect(trackerRefusalWords('token_refused', '')).toContain('Settings')
    expect(trackerRefusalWords('something_new', 'the server said')).toBe('the server said')
  })
})

describe("GitHub's description differs (a page with no crypto.subtle, as one served over plain http)", () => {
  afterEach(() => vi.unstubAllGlobals())
  it("says so for a Dispatch-owned description whose SHA-256 is not the snapshot's, by the page's own digest", () => {
    vi.stubGlobal('crypto', {})
    const github = sha256Hex('GitHub wrote this.')
    expect(descriptionDiffersFrom('Dispatch wrote this.', github, 'dispatch', sha256Hex)).toBe(true)
    expect(descriptionDiffersFrom('GitHub wrote this.', github, 'dispatch', sha256Hex)).toBe(false)
    // GitHub's own, or no digest: nothing to say.
    expect(descriptionDiffersFrom('Dispatch wrote this.', github, 'github', sha256Hex)).toBe(false)
    expect(descriptionDiffersFrom('Dispatch wrote this.', undefined, 'dispatch', sha256Hex)).toBe(false)
  })
})

describe("Import's send", () => {
  const preview = { linked: undefined as string | undefined }
  const at = 'https://github.com/octo-example/widgets/issues/12'
  it('is offered only for the address the preview was read for, as the field holds it now', () => {
    expect(importReady({ preview, previewed: at, url: at, reading: false })).toBe(true)
    expect(importReady({ preview, previewed: at, url: ` ${at} `, reading: false })).toBe(true)
    // Another address typed after the preview: read it first.
    expect(importReady({ preview, previewed: at, url: 'https://github.com/octo-example/widgets/issues/13', reading: false })).toBe(false)
    // The dialog opened again (its field emptied) while an earlier read landed.
    expect(importReady({ preview, previewed: at, url: '', reading: false })).toBe(false)
    expect(importReady({ preview: null, previewed: '', url: at, reading: false })).toBe(false)
    expect(importReady({ preview, previewed: at, url: at, reading: true })).toBe(false)
    expect(importReady({ preview: { linked: 'CND-3' }, previewed: at, url: at, reading: false })).toBe(false)
  })
})

describe('a pasted address the palette searches by', () => {
  const o = { hosts: ['ghe.example.test'] }
  it('is a GitHub item the parse reads, within the server’s bound', () => {
    expect(MAX_TICKET_EXTERNAL_SEARCH).toBe(2048)
    expect(externalSearchable('https://github.com/octo-example/widgets/issues/12', o)).toBe(true)
    expect(externalSearchable('https://ghe.example.test/team/tool/pull/9', o)).toBe(true)
    expect(externalSearchable('https://ghe.example.test/team/tool/pull/9', {})).toBe(false)
    expect(externalSearchable('octo-example/widgets#12', o)).toBe(false)
    const long = `https://github.com/octo-example/${'w'.repeat(100)}/issues/${'9'.repeat(20)}`
    expect(externalSearchable(long, o)).toBe(true)
    expect(externalSearchable(`https://github.com/octo-example/widgets/issues/1${'0'.repeat(MAX_TICKET_EXTERNAL_SEARCH)}`, o)).toBe(false)
  })
})

describe('imageCaption', () => {
  // The ids GitHub serves its images under: a run of hexadecimal digits and an id of 36 characters.
  const HEX = '4f9a0c3e8b2d7a61c5e0f8b9a3d2c1e07b6a5f4e9d8c7b6a5f4e3d2c1b0a9f8e'
  const UUID = '0a1b2c3d-4e5f-4a7b-8c9d-0e1f2a3b4c5d'
  const attachments = [
    { id: 'att-1', name: 'github-1.png' },
    { id: 'att-2', name: 'github-2.jpg' },
  ]

  it("is the attachment's name once the import downloaded the image", () => {
    expect(imageCaption(0, 'att-1', attachments)).toBe('github-1.png')
    expect(imageCaption(1, 'att-2', attachments)).toBe('github-2.jpg')
  })

  it('is "image N" by its place where there is no attachment: the preview, a skipped image, one not downloaded yet, one not found', () => {
    expect([0, 1, 2].map((i) => imageCaption(i))).toEqual(['image 1', 'image 2', 'image 3'])
    expect(imageCaption(2, undefined, attachments)).toBe('image 3')
    expect(imageCaption(3, 'att-gone', attachments)).toBe('image 4')
    expect(imageCaption(0, 'att-3', [{ id: 'att-3', name: '  ' }])).toBe('image 1')
  })

  it('never shows the identifier GitHub serves an image under', () => {
    // The image's id is its address; nothing of its last part reaches the caption, whichever case.
    for (const id of [`https://github.com/user-attachments/assets/${UUID}`, `https://private-user-images.githubusercontent.com/1/${HEX}.png?jwt=x`]) {
      const last = id.slice(id.lastIndexOf('/') + 1)
      for (const caption of [imageCaption(0), imageCaption(0, 'att-1', attachments), imageCaption(5, 'none', attachments)]) {
        expect(caption).not.toContain(last.slice(0, 8))
        expect(caption).not.toMatch(/[0-9a-f]{8}/)
      }
    }
  })
})

// A project's sync (issue 1323): the line's words for each count and code, a press's failure, and the ticket page's open rule.
describe("a sync's words", () => {
  const base: SyncResult = { repository: 'octo/app', new: 0, refreshed: 0, unchanged: 0, held: 0, heldElsewhere: 0, left: 0, failed: 0, failures: [] }

  it('says what it did, each count only when there is one', () => {
    expect(syncWords({ ...base, new: 12, refreshed: 3 })).toEqual({ title: 'Synced octo/app: 12 new, 3 refreshed', description: '', warning: false, settings: false })
    expect(syncWords({ ...base, unchanged: 7, held: 7 }).title).toBe('Synced octo/app: nothing new')
    expect(syncWords({ ...base, new: 200, left: 40, heldElsewhere: 5 }).title).toBe('Synced octo/app: 200 new, 40 left for later: press Sync again, 5 held by another project')
    expect(syncWords({ ...base, new: 2 }).title).toBe('Synced octo/app: 2 new')
    expect(syncWords({ ...base, refreshed: 3, unchanged: 4, held: 7 }).title).toBe('Synced octo/app: 3 refreshed')
    expect(syncWords({ ...base, left: 5 }).title).toBe('Synced octo/app: 5 left for later: press Sync again')
    expect(syncWords({ ...base, failed: 1, failures: [{ ref: 'octo/app#1', code: 'bound' }] }).title).toBe('Synced octo/app: 1 failed')
    for (const n of [0, 1, 7]) expect(syncWords({ ...base, new: n, refreshed: n }).title).not.toMatch(/\b0 /)
  })

  it('holds a failure in amber, naming the first failed issue in fixed words', () => {
    const w = syncWords({ ...base, new: 1, failed: 2, failures: [{ ref: 'octo/app#12', key: 'CND-4', code: 'not_found' }, { ref: 'octo/app#13', code: 'bound' }] })
    expect(w.title).toBe('Synced octo/app: 1 new, 2 failed')
    expect(w.description).toBe('octo/app#12 (CND-4): GitHub has no such issue, or the token cannot see it.')
    expect(w.warning).toBe(true)
    for (const code of ['not_found', 'unavailable', 'bound', 'unreadable', 'invalid', 'something new']) {
      expect(syncWords({ ...base, failed: 1, failures: [{ ref: 'octo/app#1', code }] }).description).toMatch(/^octo\/app#1: .+\.$/)
    }
  })

  it("says the listing's cut and the reads' stop; the listing's own bound is no failure", () => {
    const pages = syncWords({ ...base, new: 1000, cut: 'pages' })
    expect(pages.description).toBe('More than 1,000 open issues and pull requests: the newest 1,000 read; import older ones by their address.')
    expect(pages.warning).toBe(false)
    for (const cut of ['bound', 'unavailable', 'rate_limited']) expect(syncWords({ ...base, cut }).warning).toBe(true)
    const refused = syncWords({ ...base, left: 3, stopped: 'token_refused' })
    expect(refused.warning && refused.settings).toBe(true)
    expect(refused.description).toContain('Settings, GitHub')
    expect(syncWords({ ...base, left: 3, stopped: 'rate_limited' }).settings).toBe(false)
    expect(syncWords({ ...base, left: 3, stopped: 'project_changed' }).description).toBe('The project’s key or tracker address changed during the sync: press Sync again.')
    // An archive is said as one, and a store that could not be read as the store's.
    expect(syncWords({ ...base, left: 2, stopped: 'archived' }).description).toBe('The project was archived during the sync: nothing more is synced.')
    expect(syncWords({ ...base, left: 2, stopped: 'store_failed' }).description).toBe('Dispatch’s store could not be read or written: the rest are left for later; see the server’s log.')
    // A quiet sync a press took over (its answer the page drops) is said as that.
    expect(syncWords({ ...base, left: 1, stopped: 'pressed' }).description).toBe('A press of Sync took over this sync: its line says what was done.')
  })

  it('says a press the page stopped waiting for goes on, never as a failure; a refusal in amber, Settings where the token is the cause', () => {
    expect(syncFailureWords(0, 'network', 'Cannot reach the server', 'octo/app')).toEqual({ words: SYNC_NO_REPLY, warning: false, settings: false })
    expect(SYNC_NO_REPLY).not.toMatch(/goes on/)
    expect(syncFailureWords(404, 'external_not_found', 'x', 'octo/app')).toEqual({ words: 'GitHub has no repository octo/app, or the token cannot see it.', warning: true, settings: false })
    for (const code of ['no_token', 'token_refused']) expect(syncFailureWords(code === 'no_token' ? 412 : 422, code, 'x', 'octo/app').settings).toBe(true)
    expect(syncFailureWords(429, 'rate_limited', 'x', 'octo/app').words).toBe(trackerRefusalWords('rate_limited', ''))
    expect(syncFailureWords(400, 'not_a_tracker_url', 'x', 'octo/app').words).toContain('project’s settings')
    expect(syncFailureWords(503, 'tracker_busy', 'x', 'octo/app').words).toContain('A sync of this project is under way')
  })
})

describe("a ticket page's read on opening", () => {
  const now = Date.parse('2026-12-20T12:00:00Z')
  const fresh = new Date(now - 60_000).toISOString()
  const sn = (images: { id: string; attachmentId?: string; skipped?: 'type' | 'size' }[]) => ({ images }) as unknown as ExternalSnapshot
  const memory = () => {
    const m = new Map<string, string>()
    return { getItem: (k: string) => m.get(k) ?? null, setItem: (k: string, v: string) => void m.set(k, v) }
  }

  it('reads while an image is pending that no refresh has tried, and not once one has', () => {
    const tried = new TriedImages(memory())
    const s = sn([{ id: 'a', attachmentId: 'att-1' }, { id: 'b' }, { id: 'c', skipped: 'type' }])
    expect(pendingImages(s)).toEqual(['b'])
    expect(readsOnOpen(fresh, now, s, tried.set)).toBe(true)
    tried.note(['b'])
    expect(readsOnOpen(fresh, now, s, tried.set)).toBe(false)
  })

  it('never reads for an image whose fetch failed: it stays pending, tried, for Refresh', () => {
    const storage = memory()
    new TriedImages(storage).note(['broken'])
    // Another open, another page: the note is the browser's.
    const s = sn([{ id: 'broken' }])
    for (let i = 0; i < 3; i++) expect(readsOnOpen(fresh, now, s, new TriedImages(storage).set)).toBe(false)
    // Its ten-minute rule still reads it.
    expect(readsOnOpen(new Date(now - 11 * 60_000).toISOString(), now, s, new TriedImages(storage).set)).toBe(true)
  })

  it('notes an image per ticket: one image two tickets hold is read for each on its first open, and a failed one is not read again', async () => {
    const storage = memory()
    const s = sn([{ id: 'shot' }])
    // Two tickets of two issues that show one screenshot: the first's read tries it for the first alone.
    await new TriedImages(storage, null).of('ticket-a').note(['shot'])
    expect(readsOnOpen(fresh, now, s, new TriedImages(storage, null).of('ticket-a').set())).toBe(false)
    expect(readsOnOpen(fresh, now, s, new TriedImages(storage, null).of('ticket-b').set())).toBe(true)
    // The second's read fails: noted for it too, so its next open reads nothing.
    await new TriedImages(storage, null).of('ticket-b').note(['shot'])
    for (const t of ['ticket-a', 'ticket-b']) expect(readsOnOpen(fresh, now, s, new TriedImages(storage, null).of(t).set())).toBe(false)
    // A ticket whose id holds the other's as its start is a ticket of its own.
    expect(readsOnOpen(fresh, now, s, new TriedImages(storage, null).of('ticket').set())).toBe(true)
  })

  it('reads nothing with no image pending and a read within ten minutes; reads a stale one', () => {
    const none = new TriedImages(memory()).set
    expect(readsOnOpen(fresh, now, sn([{ id: 'a', attachmentId: 'x' }]), none)).toBe(false)
    expect(readsOnOpen(fresh, now, null, none)).toBe(false)
    expect(readsOnOpen(undefined, now, null, none)).toBe(true)
  })

  it("keeps another tab's notes: two pages opened before either noted a failed image", () => {
    const storage = memory()
    const first = new TriedImages(storage)
    const second = new TriedImages(storage)
    first.note(['one'])
    second.note(['two'])
    const s = (id: string) => sn([{ id }])
    for (const t of [first, second, new TriedImages(storage)]) {
      expect(readsOnOpen(fresh, now, s('one'), t.set)).toBe(false)
      expect(readsOnOpen(fresh, now, s('two'), t.set)).toBe(false)
    }
  })

  it('keeps the last 500 notes, and a storage that refuses or holds nothing readable', () => {
    const storage = memory()
    const t = new TriedImages(storage)
    t.note(Array.from({ length: MAX_TRIED_IMAGES + 20 }, (_, i) => `id-${i}`))
    const again = new TriedImages(storage).set
    expect(again.size).toBe(MAX_TRIED_IMAGES)
    expect(again.has('id-0')).toBe(false)
    expect(again.has(`id-${MAX_TRIED_IMAGES + 19}`)).toBe(true)
    storage.setItem('conductor.dispatch.triedImages', '{not json')
    expect(new TriedImages(storage).set.size).toBe(0)
    const refusing = { getItem: () => null, setItem: () => { throw new Error('full') } }
    const r = new TriedImages(refusing)
    r.note(['x'])
    expect(r.set.has('x')).toBe(true)
    expect(new TriedImages(null).set.size).toBe(0)
  })

  // A lock manager as the Web Locks API's: one holder of a name at a time, the others queued in order.
  const lockManager = () => {
    let tail: Promise<unknown> = Promise.resolve()
    return {
      request(_name: string, callback: () => unknown): Promise<unknown> {
        const run = tail.then(() => callback())
        tail = run.catch(() => {})
        return run
      },
    }
  }

  it("keeps both tabs' notes when one writes between the other's read and its write, under the notes' lock", async () => {
    const m = new Map<string, string>()
    let between: (() => void) | null = null
    // The storage as two tabs share it: the first read of the note's write lets the other tab's note in before it answers.
    const storage = {
      getItem: (k: string) => {
        const v = m.get(k) ?? null
        const other = between
        between = null
        other?.()
        return v
      },
      setItem: (k: string, v: string) => void m.set(k, v),
    }
    const locks = lockManager()
    const first = new TriedImages(storage, locks)
    const second = new TriedImages(storage, locks)
    let theirs: Promise<void> = Promise.resolve()
    between = () => {
      theirs = second.note(['two'], 2)
    }
    await first.note(['one'], 1)
    await theirs
    const kept = new TriedImages(storage, null).set
    expect(kept.has('one')).toBe(true)
    expect(kept.has('two')).toBe(true)
  })

  it('never brings back a note let go: a tab that read the storage before 500 newer notes writes only its own', async () => {
    const storage = memory()
    const stale = new TriedImages(storage, null)
    await stale.note(['old'], 1)
    const other = new TriedImages(storage, null)
    await other.note(Array.from({ length: MAX_TRIED_IMAGES }, (_, i) => `id-${i}`), 2)
    expect(new TriedImages(storage, null).set.has('old')).toBe(false)
    await stale.note(['mine'], 3)
    const kept = new TriedImages(storage, null).set
    expect(kept.has('old')).toBe(false)
    expect(kept.has('mine')).toBe(true)
    expect(kept.size).toBe(MAX_TRIED_IMAGES)
  })

  it('reads a ticket in one tab of two that open it at once: the decision under the lock, the read under way noted until it ends', async () => {
    const storage = memory()
    const locks = lockManager()
    const s = sn([{ id: 'shot' }])
    const reads = (tried: ReadonlySet<string>) => readsOnOpen(fresh, now, s, tried)
    const first = new TriedImages(storage, locks).of('ticket')
    const second = new TriedImages(storage, locks).of('ticket')
    // Both decide at once: one reads.
    const both = await Promise.all([first.claim(reads, now), second.claim(reads, now)])
    expect(both).toEqual([true, false])
    // Another ticket is its own.
    expect(await new TriedImages(storage, locks).of('other').claim(reads, now)).toBe(true)
    // A third tab while the read is under way: none.
    expect(await new TriedImages(storage, locks).of('ticket').claim(reads, now + 1_000)).toBe(false)
    // The read ends, its image tried (it failed): no tab reads it again.
    await first.finish(['shot'], now + 2_000)
    expect(await new TriedImages(storage, locks).of('ticket').claim(reads, now + 3_000)).toBe(false)
    // An image not yet tried, after the read ended: read again.
    const more = (tried: ReadonlySet<string>) => readsOnOpen(fresh, now, sn([{ id: 'shot' }, { id: 'new' }]), tried)
    expect(await new TriedImages(storage, locks).of('ticket').claim(more, now + 4_000)).toBe(true)
  })

  it('judges the claims by the clock under the lock: a tab that asked first and is let in second sees the claim made before it', async () => {
    const storage = memory()
    // A lock manager that holds the requests and lets them in last first.
    const held: (() => void)[] = []
    const reversed = {
      request(_name: string, callback: () => unknown): Promise<unknown> {
        return new Promise((resolve, reject) => {
          held.push(() => {
            try {
              resolve(callback())
            } catch (e) {
              reject(e as Error)
            }
          })
        })
      },
    }
    const s = sn([{ id: 'shot' }])
    const reads = (tried: ReadonlySet<string>) => readsOnOpen(fresh, now, s, tried)
    const clock = vi.spyOn(Date, 'now')
    try {
      clock.mockReturnValue(now)
      const first = new TriedImages(storage, reversed).of('ticket').claim(reads)
      clock.mockReturnValue(now + 1)
      const second = new TriedImages(storage, reversed).of('ticket').claim(reads)
      for (const run of held.reverse()) run()
      expect(await Promise.all([first, second])).toEqual([false, true])
    } finally {
      clock.mockRestore()
    }
  })

  it("ends a page's own claim alone: a read that outlived its claim leaves the next tab's", async () => {
    const storage = memory()
    const s = sn([{ id: 'shot' }])
    const reads = (tried: ReadonlySet<string>) => readsOnOpen(fresh, now, s, tried)
    const slow = new TriedImages(storage, null).of('ticket')
    expect(await slow.claim(reads, now)).toBe(true)
    // Its claim lapses, and another tab claims the ticket.
    const next = new TriedImages(storage, null).of('ticket')
    expect(await next.claim(reads, now + READ_CLAIM_MS)).toBe(true)
    // The slow read ends (no image tried): the other tab's claim stays.
    await slow.finish([], now + READ_CLAIM_MS + 1)
    expect(await new TriedImages(storage, null).of('ticket').claim(reads, now + READ_CLAIM_MS + 2)).toBe(false)
    // A page that claimed nothing ends nothing.
    await new TriedImages(storage, null).of('ticket').finish([], now + READ_CLAIM_MS + 3)
    expect(await new TriedImages(storage, null).of('ticket').claim(reads, now + READ_CLAIM_MS + 4)).toBe(false)
    // The other tab's read ends: the ticket is free.
    await next.finish([], now + READ_CLAIM_MS + 5)
    expect(await new TriedImages(storage, null).of('ticket').claim(reads, now + READ_CLAIM_MS + 6)).toBe(true)
    // A claim kept as its time alone (an older build's) holds until then, of no owner.
    storage.setItem('conductor.dispatch.readingImages', JSON.stringify({ old: now + 1_000 }))
    expect(await new TriedImages(storage, null).of('old').claim(reads, now)).toBe(false)
  })

  it("lets a read under way go after READ_CLAIM_MS: a tab closed during its read stops no other's for longer", async () => {
    const storage = memory()
    const s = sn([{ id: 'shot' }])
    const reads = (tried: ReadonlySet<string>) => readsOnOpen(fresh, now, s, tried)
    expect(await new TriedImages(storage, null).of('ticket').claim(reads, now)).toBe(true)
    expect(await new TriedImages(storage, null).of('ticket').claim(reads, now + READ_CLAIM_MS - 1)).toBe(false)
    expect(await new TriedImages(storage, null).of('ticket').claim(reads, now + READ_CLAIM_MS)).toBe(true)
    // A claim whose time is past any this browser makes (a clock set back) holds nothing.
    storage.setItem('conductor.dispatch.readingImages', JSON.stringify({ ticket: now + 10 * READ_CLAIM_MS, bad: 'x' }))
    expect(await new TriedImages(storage, null).of('ticket').claim(reads, now)).toBe(true)
    storage.setItem('conductor.dispatch.readingImages', '{not json')
    expect(await new TriedImages(storage, null).of('ticket').claim(reads, now)).toBe(true)
    // A storage that refuses: the tab decides alone.
    const refusing = { getItem: () => null, setItem: () => { throw new Error('full') } }
    expect(await new TriedImages(refusing, null).of('ticket').claim(reads, now)).toBe(true)
  })

  it('keeps the newest note of an id, and reads notes kept as ids alone', async () => {
    const storage = memory()
    storage.setItem('conductor.dispatch.triedImages', JSON.stringify(['legacy', { id: 'x', at: 'no' }, 7]))
    const t = new TriedImages(storage, null)
    expect([...t.set]).toEqual(['legacy'])
    await t.note(['legacy'], 5)
    expect(JSON.parse(storage.getItem('conductor.dispatch.triedImages') ?? '[]')).toEqual([{ id: 'legacy', at: 5 }])
  })
})

describe('sendPress', () => {
  const lostReply = new Error('lost')
  const lost = (e: unknown) => e === lostReply
  it('sends a press once more with the same body when its reply was lost, under the credential it was sent with', async () => {
    const sent: number[] = []
    let n = 0
    const send = () => {
      sent.push(++n)
      return n === 1 ? Promise.reject(lostReply) : Promise.resolve('answered')
    }
    expect(await sendPress(send, { retry: true, generation: () => 3, lost })).toBe('answered')
    expect(sent).toEqual([1, 2])
  })

  it('sends no retry once the credential changed after the press was sent: the reply\'s loss is thrown', async () => {
    let generation = 3
    const sent: number[] = []
    const send = () => {
      sent.push(generation)
      // The token changed while the reply was on its way.
      generation++
      return Promise.reject(lostReply)
    }
    await expect(sendPress(send, { retry: true, generation: () => generation, lost })).rejects.toBe(lostReply)
    expect(sent).toEqual([3])
  })

  it('sends no retry for a quiet sync or a refusal', async () => {
    let calls = 0
    const refused = new Error('refused')
    await expect(sendPress(() => (calls++, Promise.reject(lostReply)), { retry: false, generation: () => 0, lost })).rejects.toBe(lostReply)
    await expect(sendPress(() => (calls++, Promise.reject(refused)), { retry: true, generation: () => 0, lost })).rejects.toBe(refused)
    expect(calls).toBe(2)
  })
})
