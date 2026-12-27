import { expect, standingRoute, test, type Api } from './fixtures'
import { freeProjectKey, makeProject, makeTicket, opOf } from './dispatch-helpers'

// Approve and start from Needs you (#1358): the card of a plan of one builder and one checker is its ticket, what counts as done, who
// builds and who checks and one button, which approves the plan and starts its run in one act; the audit trail is under Details. A plan
// approved with no run stays in Needs you with a Start, and a start the server refuses says why and leaves it there. What decides is
// what the server holds: the plan's state and the ticket's runs.

const runs: string[] = []

test.beforeEach(async ({ page }) => {
  await standingRoute(page.context())
})
// A plan left proposed or approved with no run is listed in Needs you (what this spec proves), and the specs after this one count
// what needs a person: each test withdraws what its tickets still hold, so nothing of it is left for them.
const tickets: string[] = []
test.afterEach(async ({ api }) => {
  for (const id of runs.splice(0)) await api.stopRun(id)
  for (const ticket of tickets.splice(0)) {
    const { plans } = await api.ok<Plans>('GET', `/api/dispatch/tickets/${ticket}/plans`)
    for (const p of plans) {
      if (p.state !== 'proposed' && p.state !== 'approved') continue
      await api.ok('POST', `/api/dispatch/plans/${p.id}/withdraw`, { opId: `e2e-needs-start-${p.id}` })
    }
  }
})

type Plans = { plans: Array<{ id: string; n: number; state: string }> }

/** A plan of the ready-made crew, proposed. */
async function proposed(api: Api, key: string, ticket: string): Promise<{ id: string; rev: number }> {
  const { plan } = await api.ok<{ plan: { id: string; rev: number } }>('POST', `/api/dispatch/tickets/${ticket}/plans`, { opId: opOf(key, 'r1'), ready: { builder: 'worker', checker: 'worker-cli' } })
  return plan
}

/** The runs launched from a ticket, as the server holds them. */
async function runsOf(api: Api, ticket: string): Promise<string[]> {
  const all = await api.ok<{ runs: Array<{ id: string; ticket?: { key: string } }> }>('GET', '/api/runs')
  return all.runs.filter((r) => r.ticket?.key === ticket).map((r) => r.id)
}

test('one press of Approve and start on the card approves the plan and starts its run', async ({ page, api }) => {
  const key = await freeProjectKey(api, 'NSA')
  await makeProject(api, key)
  const ticket = await makeTicket(api, key, '1', { title: 'Start me from Needs you', acceptance: '- It starts.\n- It ends.' })
  tickets.push(ticket)
  const plan = await proposed(api, key, ticket)
  const { plan: read } = await api.ok<{ plan: { body: { crew: { yolo?: boolean } } } }>('GET', `/api/dispatch/plans/${plan.id}`)

  const ref = `plan:${ticket}/1`
  await page.goto(`/decisions?item=${encodeURIComponent(ref)}`)
  const item = page.locator(`[data-inbox-item="${ref}"]`)
  await expect(item.locator('[data-inbox-title]')).toHaveText('Start me from Needs you', { timeout: 30_000 })
  await expect(item.locator('a[data-inbox-plan-ticket]')).toHaveAttribute('href', `/dispatch/${key}/1`)
  await expect(item.locator('[data-inbox-plan-done]')).toHaveText('- It starts.\n- It ends.')
  await expect(item.locator('[data-inbox-plan-builder]')).toContainText('Worker')
  await expect(item.locator('[data-inbox-plan-checker]')).not.toBeEmpty()
  await expect(item.locator('[data-inbox-plan-yolo]')).toHaveCount(read.body.crew.yolo ? 1 : 0)
  const start = item.locator('[data-inbox-action="start"]')
  await expect(start).toHaveText('Approve and start')

  // The audit trail is under Details: who answers, and what the press authorizes.
  await expect(item.locator('[data-inbox-audit]')).toHaveCount(0)
  await expect(item.locator('[data-action-scope]')).toHaveCount(0)
  await item.locator('[data-inbox-details-toggle]').click()
  await expect(item.locator('[data-inbox-audit]')).toBeVisible()
  await expect(item.locator('[data-inbox-action="start"] ~ [data-action-scope]')).toContainText('and starts its run')
  await item.locator('[data-inbox-details-toggle]').click()

  await start.click()
  test.info().setTimeout(test.info().timeout + 130_000)
  await expect.poll(() => runsOf(api, ticket), { timeout: 130_000 }).toHaveLength(1)
  runs.push(...(await runsOf(api, ticket)))
  const { plans } = await api.ok<Plans>('GET', `/api/dispatch/tickets/${ticket}/plans`)
  expect(plans.map((p) => [p.n, p.state])).toEqual([[1, 'approved']])
  // It left Needs you with its run: the list no longer holds it.
  await expect
    .poll(async () => (await api.ok<{ items: Array<{ ref: string }> }>('GET', '/api/inbox')).items.some((i) => i.ref === ref), { timeout: 30_000 })
    .toBe(false)
})

test('a plan approved with no run stays in Needs you with Start, and a start refused says why and leaves it there', async ({ page, api }) => {
  const key = await freeProjectKey(api, 'NSB')
  await makeProject(api, key)
  const ticket = await makeTicket(api, key, '1', { title: 'Approved and not started', acceptance: '- It starts.' })
  tickets.push(ticket)
  const plan = await proposed(api, key, ticket)
  await api.ok('POST', `/api/dispatch/plans/${plan.id}/approve`, { opId: opOf(key, 'a1'), expectedRev: plan.rev })

  // The server cannot start it, once: the page is told as the server tells it.
  let refuse = true
  await page.route('**/api/dispatch/plans/*/start', (route) =>
    refuse ? route.fulfill({ status: 409, json: { error: { code: 'launch_failed', message: 'the agent worker is not installed' } } }) : route.fallback(),
  )
  await page.goto('/decisions')
  await expect(page.locator('[data-decisions-empty]')).toHaveCount(0)
  const ref = `plan:${ticket}/1`
  await page.goto(`/decisions?item=${encodeURIComponent(ref)}`)
  const item = page.locator(`[data-inbox-item="${ref}"]`)
  const start = item.locator('[data-inbox-action="start"]')
  await expect(start).toHaveText('Start', { timeout: 30_000 })
  await start.click()
  await expect(item.locator('[data-inbox-refusal]')).toContainText('The run could not start: the agent worker is not installed', { timeout: 30_000 })
  await expect(start).toHaveText('Start')
  expect(await runsOf(api, ticket)).toEqual([])

  // Start tries again, and the run begins.
  refuse = false
  await start.click()
  test.info().setTimeout(test.info().timeout + 130_000)
  await expect.poll(() => runsOf(api, ticket), { timeout: 130_000 }).toHaveLength(1)
  runs.push(...(await runsOf(api, ticket)))
})

test('a server that cannot launch now says why on the card, and a cancelled ticket offers no start', async ({ page, api }) => {
  const key = await freeProjectKey(api, 'NSC')
  await makeProject(api, key)
  const ticket = await makeTicket(api, key, '1', { title: 'No ledger, then cancelled', acceptance: '- It starts.' })
  tickets.push(ticket)
  await proposed(api, key, ticket)

  // The server launches nothing now and says so before it approves anything: the card says its reason, never "Not confirmed".
  await page.route('**/api/dispatch/plans/*/start', (route) => route.fulfill({ status: 503, json: { error: { code: 'ledger_unavailable', message: 'the server is taking over the ledger' } } }))
  const ref = `plan:${ticket}/1`
  await page.goto(`/decisions?item=${encodeURIComponent(ref)}`)
  const item = page.locator(`[data-inbox-item="${ref}"]`)
  const start = item.locator('[data-inbox-action="start"]')
  await expect(start).toHaveText('Approve and start', { timeout: 30_000 })
  await start.click()
  await expect(item.locator('[data-inbox-refusal]')).toContainText('The run cannot start now: the server is taking over the ledger', { timeout: 30_000 })
  await expect(item.locator('[data-inbox-unknown]')).toHaveCount(0)
  await expect(start).toHaveText('Approve and start')

  // Cancelled: nothing can start, so no start is offered, and the card says what to do.
  const { ticket: tk } = await api.ok<{ ticket: { rev: number } }>('GET', `/api/dispatch/tickets/${ticket}`)
  await api.ok('POST', `/api/dispatch/tickets/${ticket}/edit`, { opId: opOf(key, 'c1'), expectedRev: tk.rev, set: { status: 'cancelled' } })
  await page.reload()
  await expect(item.locator('[data-inbox-now]')).toContainText(`${ticket} is cancelled: reopen it to start this plan`, { timeout: 30_000 })
  await expect(start).toHaveCount(0)
  await expect(item.locator('[data-inbox-action="withdraw"]')).toBeVisible()
  const { plans } = await api.ok<Plans>('GET', `/api/dispatch/tickets/${ticket}/plans`)
  expect(plans.map((p) => [p.n, p.state])).toEqual([[1, 'proposed']])
})
