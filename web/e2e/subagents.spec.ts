import { existsSync, readFileSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import type { Page } from '@playwright/test'
import { budget, expect, test } from './fixtures'

// A Claude Code turn that ends while its subagents run (docs/protocol.md, `background_tasks`): the session reads working in the
// sidebar, in its header and, as a crew's member, on the run's page, until the turn after the last subagent's end. The stub's line
// `stub subagents` (web/e2e/stub-agent.sh) ends its turn with two running and waits at its hold file for each one's end.

test("a session reads working until its last subagent has ended, on its row, its header and its run's page; the member after it starts then", async ({ page, api, state }) => {
  budget(4 * 30_000)
  const crew = (
    await api.ok<{ crew: { id: string } }>('POST', '/api/crews', {
      name: 'e2e subagents crew',
      goal: 'subagents',
      cwd: '',
      where: 'server',
      isolation: 'none',
      openAfterLaunch: false,
      members: [
        { name: 'one', agentId: 'claude', prompt: 'stub subagents', start: { when: 'immediately' } },
        { name: 'two', agentId: 'claude', prompt: 'rest', start: { when: 'after', member: 'one' } },
      ],
    })
  ).crew.id
  let run = ''
  try {
    run = (await api.launchCrew(crew)).id
    const member = async (name: string) => (await api.run(run)).members.find((m) => m.name === name)
    await expect.poll(async () => (await member('one'))?.sessionId ?? '', { timeout: 30_000 }).not.toBe('')
    const id = (await member('one'))!.sessionId!
    await expect.poll(async () => (await api.session(id)).agentSession?.id ?? '', { timeout: 30_000 }).not.toBe('')
    const conv = (await api.session(id)).agentSession!.id
    const file = (ext: string) => join(state.home, '.stub-sessions', `${conv}.${ext}`)
    // The stub writes its line once the hook's report has been taken: the turn's end is behind the page, not ahead of it.
    const ended = (left: string) =>
      expect.poll(() => (existsSync(file('txt')) ? readFileSync(file('txt'), 'utf8') : ''), { timeout: 30_000 }).toContain(`subagents: turn ended, ${left} running`)

    /** The session's word at the three places it is read. */
    const reads = async (p: Page, key: 'working' | 'finished') => {
      await p.goto(`/sessions/${id}`)
      await expect(p.locator(`[data-session-list="sidebar"] [data-sidebar-row="s:${id}"]`).first()).toHaveAttribute('data-row-state', key)
      const header = p.locator(`[data-session-status="${id}"]`)
      await expect(header).toHaveAttribute('data-status-mark', key)
      await expect(header.locator('[data-status-word]')).toHaveText(key === 'working' ? /^working$/ : /^finished (just now|\d+m ago)$/)
      await p.goto(`/runs/${encodeURIComponent(run)}?view=graph`)
      await expect(p.locator('[data-graph-node="one"] [data-status-mark]').first()).toHaveAttribute('data-status-mark', key)
    }

    await ended('two')
    await reads(page, 'working')
    expect((await member('two'))?.status).toBe('pending')

    writeFileSync(file('hold'), 'one\n')
    await ended('one')
    await reads(page, 'working')
    expect((await member('two'))?.status).toBe('pending')

    writeFileSync(file('hold'), 'stop\n')
    await expect.poll(async () => (await api.session(id)).attention?.message ?? '', { timeout: 30_000 }).toBe('both subagents finished')
    await reads(page, 'finished')
    await expect.poll(async () => (await member('two'))?.status ?? '', { timeout: 30_000 }).toBe('running')
  } finally {
    if (run) await api.stopRun(run)
    await api.call('DELETE', `/api/crews/${encodeURIComponent(crew)}`)
  }
})
