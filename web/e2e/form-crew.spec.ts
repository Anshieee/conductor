import { expect, showView, standingRoute, test } from './fixtures'
import { onLine } from './line'

// A crew formed from a session (#1333): the agent says what the work is, the page offers its ticket, a person approves the plan and
// starts it as any other, and the session is told by one line each time, which its Activity shows as typed. What decides is the run as the
// server holds it.

const runs: string[] = []
const sessions: string[] = []

test.beforeEach(async ({ page }) => {
  await standingRoute(page.context())
})
test.afterEach(async ({ api }) => {
  for (const id of runs.splice(0)) await api.stopRun(id)
  for (const id of sessions.splice(0)) await api.stopSession(id)
})

/** Raises the test's timeout by a long wait's own cap, as the wait is about to be made (docs/flaky-tests.md). */
function budget(ms: number): number {
  const info = test.info()
  info.setTimeout(info.timeout + ms)
  return ms
}

test('an agent hands work to a crew: the offer opens its ticket, a person approves and starts it, and the session is told', async ({ page, api }) => {
  const s = await api.ok<{ id: string; name: string }>('POST', '/api/sessions', { agentId: 'claude', name: 'e2e forms a crew' })
  sessions.push(s.id)
  // The offer is an event, which a page hears once its stream is open.
  const streamed = page.waitForResponse((r) => new URL(r.url()).pathname === '/api/events')
  await page.goto(`/sessions/${s.id}`)
  await streamed

  const formed = await api.ok<{ ticket: string; project: string; builder: string }>('POST', `/api/sessions/${s.id}/crew`, {
    title: 'Ship /v1/users', wanted: 'The route and its tests.', doneLines: ['GET /v1/users answers'], builder: 'worker', checker: 'worker-cli',
  })
  const offer = onLine(page, `planned ${formed.ticket} for a crew`)
  await expect(offer).toContainText('Nothing starts before you approve its plan.')
  await page.locator('[data-line="page"]').getByRole('button', { name: 'Open', exact: true }).click()
  await expect(page).toHaveURL(new RegExp(`/dispatch/${formed.ticket.replace('-', '/')}$`))

  const start = page.locator('[data-start]')
  await expect(start.locator('[data-start-why]')).toContainText('Approve revision 1 of the plan first.', { timeout: 30_000 })
  await expect(start.locator('[data-start-run]')).toHaveCount(0)
  await page.locator('[data-plan-featured] [data-plan-approve]').click()
  await page.locator('[data-plan-approve-dialog] [data-plan-approve-submit]').click()
  await expect(start).toHaveAttribute('data-start-state', 'ready', { timeout: 30_000 })
  await start.locator('[data-start-press]').click()
  const open = start.locator('[data-start-run]')
  await expect(open).toBeVisible({ timeout: budget(130_000) })
  const run = (await open.getAttribute('data-start-run'))!
  runs.push(run)
  expect((await api.run(run)).members.map((m) => [m.name, m.agentId])).toEqual([['builder', 'worker'], ['checker', 'worker-cli']])

  await page.goto(`/sessions/${s.id}`)
  await showView(page, 'activity')
  const activity = page.locator('[data-inspector]')
  const told = `Conductor: ${formed.ticket} plan approved: read .conductor/${formed.ticket.toLowerCase()}/1.md`
  await expect(activity).toContainText(told, { timeout: budget(30_000) })
  await api.stopRun(run)
  await expect(activity).toContainText(new RegExp(`Conductor: ${formed.ticket} run \\w+: read \\.conductor/${formed.ticket.toLowerCase()}/2\\.md`), { timeout: budget(60_000) })
})
