import { expect, standingRoute, test, type Api } from './fixtures'
import { freeProjectKey, makeProject, makeTicket, opOf } from './dispatch-helpers'

// Start on a ticket (#1333): a ticket whose plan is approved, one press, and the builder and the checker both begin, with no saved crew;
// either is changed before the press; and a ticket with no plan says that one comes first. What decides is the run as the server holds
// it: its members' agents and its tasks' attempts. Every wait is on a state that holds once it is reached.

const runs: string[] = []

test.beforeEach(async ({ page }) => {
  await standingRoute(page.context())
})
test.afterEach(async ({ api }) => {
  for (const id of runs.splice(0)) await api.stopRun(id)
})

/** Raises the test's timeout by a long wait's own cap, as the wait is about to be made (docs/flaky-tests.md). */
function budget(ms: number): number {
  const info = test.info()
  info.setTimeout(info.timeout + ms)
  return ms
}

/** A plan of the ready-made crew, approved: no saved crew is made. */
async function approvedPlan(api: Api, key: string, ticket: string, ready: { builder: string; checker: string }): Promise<string> {
  const { plan } = await api.ok<{ plan: { id: string; rev: number } }>('POST', `/api/dispatch/tickets/${ticket}/plans`, { opId: opOf(key, 'r1'), ready, constraints: 'No new dependency.' })
  await api.ok('POST', `/api/dispatch/plans/${plan.id}/approve`, { opId: opOf(key, 'a1'), expectedRev: plan.rev })
  return plan.id
}

type Plans = { plans: Array<{ id: string; n: number; basedOn?: string; state: string }> }

test('a ticket with an approved plan: one press, and the builder and the checker both begin', async ({ page, api }) => {
  const key = await freeProjectKey(api, 'STA')
  await makeProject(api, key)
  const ticket = await makeTicket(api, key, '1', { title: 'Start me' })
  await approvedPlan(api, key, ticket, { builder: 'worker', checker: 'worker-cli' })

  await page.goto(`/dispatch/${key}/1`)
  const start = page.locator('[data-start]')
  await expect(start).toHaveAttribute('data-start-state', 'ready', { timeout: 30_000 })
  await expect(start.getByRole('combobox', { name: 'Who builds' })).toContainText('Worker')
  await expect(start.getByRole('combobox', { name: 'Who checks' })).toContainText('OpenAI')
  await start.locator('[data-start-press]').click()

  // No dialog stands between the press and the run.
  const open = start.locator('[data-start-run]')
  await expect(open).toBeVisible({ timeout: budget(130_000) })
  const run = (await open.getAttribute('data-start-run'))!
  runs.push(run)
  expect((await api.run(run)).members.map((m) => [m.name, m.agentId])).toEqual([['builder', 'worker'], ['checker', 'worker-cli']])

  // Both begin: an attempt of each task, the check's only once the work is submitted.
  await expect
    .poll(async () => (await api.run(run)).tasks?.filter((t) => t.attempts > 0).map((t) => t.id), { timeout: budget(120_000) })
    .toEqual(['build', 'check'])
  const { plans } = await api.ok<Plans>('GET', `/api/dispatch/tickets/${ticket}/plans`)
  expect(plans, 'the plan launched as it was approved').toHaveLength(1)
})

test('the checker changed before the press: the same plan with that agent, approved and started by the one press', async ({ page, api }) => {
  const key = await freeProjectKey(api, 'STB')
  await makeProject(api, key)
  const ticket = await makeTicket(api, key, '1', { title: 'Start me with another' })
  const first = await approvedPlan(api, key, ticket, { builder: 'worker', checker: 'worker' })

  await page.goto(`/dispatch/${key}/1`)
  const start = page.locator('[data-start]')
  await expect(start).toHaveAttribute('data-start-state', 'ready', { timeout: 30_000 })
  await expect(start.locator('[data-start-vendor]')).toContainText('A fresh session of')
  await start.getByRole('combobox', { name: 'Who checks' }).click()
  await page.getByRole('option', { name: /^Worker, CLI/ }).click()
  await expect(start.locator('[data-start-checker]')).toHaveAttribute('data-start-checker', 'worker-cli')
  await start.locator('[data-start-press]').click()

  const open = start.locator('[data-start-run]')
  await expect(open).toBeVisible({ timeout: budget(130_000) })
  const run = (await open.getAttribute('data-start-run'))!
  runs.push(run)
  expect((await api.run(run)).members.map((m) => [m.name, m.agentId])).toEqual([['builder', 'worker'], ['checker', 'worker-cli']])
  const { plans } = await api.ok<Plans>('GET', `/api/dispatch/tickets/${ticket}/plans`)
  expect(plans.map((p) => [p.n, p.state, p.basedOn ?? ''])).toEqual([[2, 'approved', first], [1, 'superseded', '']])
  const { plan } = await api.ok<{ plan: { body: { constraints: string } } }>('GET', `/api/dispatch/plans/${plans[0]!.id}`)
  expect(plan.body.constraints).toBe('No new dependency.')
})

test('a ticket with no plan says that one comes first; the plan dialog makes one of the ready-made crew, and approved, Start is ready', async ({ page, api }) => {
  const key = await freeProjectKey(api, 'STC')
  await makeProject(api, key)
  await makeTicket(api, key, '1', { title: 'No plan yet' })
  await page.goto(`/dispatch/${key}/1`)
  const start = page.locator('[data-start]')
  await expect(start.locator('[data-start-why]')).toContainText('A plan comes first', { timeout: 30_000 })
  await expect(start.locator('[data-start-press]')).toBeDisabled()
  await expect(start.locator('[data-start-builder]')).not.toHaveAttribute('data-start-builder', '')

  // The plan's own dialog offers the ready-made crew too; proposed, it is said to wait for its approval, and approved, Start is ready.
  await page.locator('[data-plan-section] [data-plan-propose]').first().click()
  const propose = page.locator('[data-plan-propose-dialog]')
  await propose.locator('[data-plan-propose-crew]').click()
  await page.getByRole('option', { name: /A builder and a checker/ }).click()
  await propose.locator('[data-plan-propose-submit]').click()
  await expect(propose).toBeHidden({ timeout: 30_000 })
  await expect(start.locator('[data-start-why]')).toContainText('Approve revision 1 of the plan first.')
  await page.locator('[data-plan-featured] [data-plan-approve]').click()
  await page.locator('[data-plan-approve-dialog] [data-plan-approve-submit]').click()
  await expect(start).toHaveAttribute('data-start-state', 'ready', { timeout: 30_000 })
})
