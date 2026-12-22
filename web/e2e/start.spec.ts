import { existsSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { brakemanServer } from './brakeman-server'
import { expect, standingRoute, test, type Api } from './fixtures'
import { freeProjectKey, makeProject, makeTicket, opOf } from './dispatch-helpers'

// Start on a ticket (#1333): a ticket whose plan is approved, one press, and the builder and the checker both begin, with no saved crew;
// either is changed before the press; and a ticket with no plan has one written, to change and approve. What decides is the run as the server holds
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

test("the plan's own dialog still makes a plan of the ready-made crew; proposed, Start waits for its approval", async ({ page, api }) => {
  const key = await freeProjectKey(api, 'STC')
  await makeProject(api, key)
  await makeTicket(api, key, '1', { title: 'No plan yet' })
  await page.goto(`/dispatch/${key}/1`)
  const start = page.locator('[data-start]')
  await expect(start.locator('[data-start-plans]')).toContainText('No plan yet', { timeout: 30_000 })
  await expect(start.locator('[data-start-press]')).toBeEnabled()

  await page.locator('[data-plan-section] [data-plan-propose]').first().click()
  const propose = page.locator('[data-plan-propose-dialog]')
  await propose.locator('[data-plan-propose-crew]').click()
  await page.getByRole('option', { name: /A builder and a checker/ }).click()
  await propose.locator('[data-plan-propose-submit]').click()
  await expect(propose).toBeHidden({ timeout: 30_000 })
  await expect(start.locator('[data-start-why]')).toContainText('Approve revision 1 of the plan first.')
  await expect(start.locator('[data-start-press]')).toBeDisabled()
  await page.locator('[data-plan-featured] [data-plan-approve]').click()
  await page.locator('[data-plan-approve-dialog] [data-plan-approve-submit]').click()
  await expect(start.locator('[data-start-why]')).toHaveCount(0, { timeout: 30_000 })
  await expect(start.locator('[data-start-press]')).toBeEnabled()
})

// The plan step and the project's rules (done lines 2 and 3), each test on a server of its own (brakeman-server.ts): the stub writes the
// plan the test gives it, once its gate is open.

/** The brief of a plan request: the draft of `ticket`'s plan, its one check leaving `mark` behind when it is run. */
const planBrief = (ticket: string, mark: string) => ({
  schema: 'brakeman.brief/1',
  title: `A plan for ${ticket}`,
  summary: 'Read from the project.',
  items: [
    {
      kind: 'draft_plan/1',
      ticket: `ticket:${ticket}`,
      acceptance: '- The drafted line holds.',
      leftOut: 'Everything else.',
      approach: 'One small file.',
      questions: ['Not needed?', 'Which colour?'],
      setup: [{ id: 'ready', argv: ['true'] }],
      checks: [{ id: 'mark', argv: ['touch', mark] }],
    },
  ],
})
type Ticket = { ticket: { acceptance: string; title: string } }
type PlanBody = { plan: { body: { constraints: string; crew: { tasks: Array<{ checks?: Array<{ id: string; argv: string[] }>; setup?: Array<{ id: string; argv: string[] }> }> } } } }

/** A ticket's plan requests, newest first, as the server holds them. */
const plansAsked = (api: Api, ticket: string) =>
  api.ok<{ requests: Array<{ id: string; state: string; planner?: string }> }>('GET', `/api/brakeman/requests?kind=plan&about=ticket:${ticket}`).then((r) => r.requests)

test('with no plan, Start has Brakeman write one: changed and approved, it is the ticket and its run, and nothing ran before', async ({ page }) => {
  budget(240_000)
  const srv = await brakemanServer({ name: 'start-plan' })
  try {
    writeFileSync(join(srv.repo, 'AGENTS.md'), 'Be brief.\n')
    await makeProject(srv.api, 'PLN')
    const own = '* A person wrote **this**.\n\n  And this.'
    const ticket = await makeTicket(srv.api, 'PLN', '1', { title: 'Plan me', acceptance: own })
    const mark = join(srv.root, 'check-ran')
    srv.setBrief(planBrief(ticket, mark))
    await srv.open(page, '/dispatch/PLN/1')
    const start = page.locator('[data-start]')
    await start.locator('[data-start-press]').click()

    // It is being planned, and still is after a reload; the project has its rules, so nothing was offered.
    await expect(start.locator('[data-start-planning]')).toContainText('Brakeman', { timeout: 30_000 })
    await page.reload()
    await expect(start.locator('[data-start-planning]')).toContainText('Brakeman', { timeout: 30_000 })
    expect(await plansAsked(srv.api, ticket)).toHaveLength(1)
    srv.openGate()

    // The plan, every part of it to change; the person's lines are first, as they wrote them.
    const draft = start.locator('[data-start-draft]')
    await expect(draft).toBeVisible({ timeout: 90_000 })
    const done = draft.locator('[data-start-draft-acceptance] textarea, textarea[data-start-draft-acceptance]')
    await expect(done).toHaveValue(`${own}\n- The drafted line holds.`)
    await done.fill(`${own}\n- The changed line holds.`)
    await draft.getByRole('textbox', { name: 'Approach' }).fill('Two small files.')
    await draft.getByRole('textbox', { name: 'Left out' }).fill('The rest.')
    await draft.getByRole('button', { name: 'Remove the question' }).first().click()
    await draft.getByRole('textbox', { name: 'Which colour?' }).fill('Green.')
    await draft.getByRole('textbox', { name: 'Setup' }).fill('true "one word"')
    await draft.getByRole('textbox', { name: 'Checks' }).fill(`touch ${mark}\ntrue && false`)

    // Nothing is written, built or run before the approval.
    expect((await srv.api.ok<Ticket>('GET', `/api/dispatch/tickets/${ticket}`)).ticket.acceptance).toBe(own)
    expect((await srv.api.ok<Plans>('GET', `/api/dispatch/tickets/${ticket}/plans`)).plans).toEqual([])
    expect(existsSync(mark)).toBe(false)

    await start.getByRole('combobox', { name: 'Who builds' }).click()
    await page.getByRole('option', { name: 'Worker (e2e stub)' }).click()
    await start.getByRole('combobox', { name: 'Who checks' }).click()
    await page.getByRole('option', { name: /^Worker, CLI/ }).click()
    await draft.locator('[data-start-approve]').click()
    const open = start.locator('[data-start-run]')
    await expect(open).toBeVisible({ timeout: 130_000 })
    const run = (await open.getAttribute('data-start-run'))!
    try {
      expect((await srv.api.run(run)).members.map((m) => [m.name, m.agentId])).toEqual([['builder', 'worker'], ['checker', 'worker-cli']])
      expect((await srv.api.ok<Ticket>('GET', `/api/dispatch/tickets/${ticket}`)).ticket.acceptance).toBe(`${own}\n- The changed line holds.`)
      const { plans } = await srv.api.ok<Plans>('GET', `/api/dispatch/tickets/${ticket}/plans`)
      expect(plans.map((p) => [p.n, p.state])).toEqual([[1, 'approved']])
      const { body } = (await srv.api.ok<PlanBody>('GET', `/api/dispatch/plans/${plans[0]!.id}`)).plan
      expect(body.constraints).toBe('### Left out\n\nThe rest.\n\n### Approach\n\nTwo small files.\n\n### Questions\n\n- Which colour?\n  Answer: Green.')
      expect(JSON.stringify(body.crew)).toContain('["true","one word"]')
      expect(JSON.stringify(body.crew), 'a command is its words, never a shell line').toContain('["true","&&","false"]')
    } finally {
      await srv.api.stopRun(run)
    }
  } finally {
    await srv.stop()
  }
})

test("where Brakeman is off the builder's agent writes the plan; cancelled, Start is as it was", async ({ page }) => {
  budget(180_000)
  const srv = await brakemanServer({ name: 'start-stand-in', enabled: false })
  try {
    writeFileSync(join(srv.repo, 'AGENTS.md'), 'Be brief.\n')
    await makeProject(srv.api, 'STN')
    const ticket = await makeTicket(srv.api, 'STN', '1', { title: 'Plan me' })
    srv.setBrief(planBrief(ticket, join(srv.root, 'check-ran')))
    await srv.open(page, '/dispatch/STN/1')
    const start = page.locator('[data-start]')
    const press = async () => {
      await start.getByRole('combobox', { name: 'Who builds' }).click()
      await page.getByRole('option', { name: /Brakeman/ }).click()
      await expect(start.locator('[data-start-builder]')).toHaveAttribute('data-start-builder', 'brakeman-stub')
      await start.locator('[data-start-press]').click()
    }
    await press()
    await expect(start.locator('[data-start-planning]')).toBeVisible({ timeout: 30_000 })
    expect((await plansAsked(srv.api, ticket)).map((r) => r.planner)).toEqual(['brakeman-stub'])
    await start.locator('[data-start-cancel]').click()
    await expect(start.locator('[data-start-press]')).toBeEnabled({ timeout: 30_000 })
    await expect(start.locator('[data-start-planning]')).toHaveCount(0)

    srv.openGate()
    await press()
    await expect(start.locator('[data-start-draft]')).toBeVisible({ timeout: 90_000 })
    await expect(start.getByRole('textbox', { name: 'Done lines' })).toHaveValue('- The drafted line holds.')
    // Planned again, the done lines the person changed stay.
    await start.getByRole('textbox', { name: 'Done lines' }).fill('- Mine.')
    await start.locator('[data-start-again]').click()
    await expect(start.getByRole('textbox', { name: 'Done lines' })).toHaveValue('- Mine.\n- The drafted line holds.', { timeout: 90_000 })
    await start.getByRole('textbox', { name: 'Done lines' }).fill('')
    await expect(start.locator('[data-start-draft-problem]')).toContainText('done lines')
    await expect(start.locator('[data-start-approve]')).toBeDisabled()
  } finally {
    await srv.stop()
  }
})

test("a project with no rules: the first Start offers a ticket that writes them, started as any other; skipped, it is not offered again", async ({ page }) => {
  budget(180_000)
  const srv = await brakemanServer({ name: 'start-rules' })
  try {
    for (const key of ['RLA', 'RLB']) {
      await makeProject(srv.api, key)
      await makeTicket(srv.api, key, '1', { title: 'First' })
      await makeTicket(srv.api, key, '2', { title: 'Second' })
    }
    const start = page.locator('[data-start]')

    // Skip: the ticket's own plan is asked for, and the next ticket's Start says nothing of rules.
    await srv.open(page, '/dispatch/RLA/1')
    await start.locator('[data-start-press]').click()
    await expect(start.locator('[data-start-rules]')).toContainText('AGENTS.md')
    expect(await plansAsked(srv.api, 'RLA-1'), 'nothing is asked before the answer').toEqual([])
    await start.locator('[data-start-rules-skip]').click()
    await expect(start.locator('[data-start-planning]')).toBeVisible({ timeout: 30_000 })
    await page.goto(`${srv.started.baseURL}/dispatch/RLA/2`)
    await start.locator('[data-start-press]').click()
    await expect(start.locator('[data-start-planning]')).toBeVisible({ timeout: 30_000 })
    await expect(start.locator('[data-start-rules]')).toHaveCount(0)

    // Yes: a ticket with its done lines ready, its Start pressed.
    await page.goto(`${srv.started.baseURL}/dispatch/RLB/1`)
    await start.locator('[data-start-press]').click()
    await start.locator('[data-start-rules-yes]').click()
    await expect(page).toHaveURL(/\/dispatch\/RLB\/3$/)
    await expect(start.locator('[data-start-planning]')).toBeVisible({ timeout: 30_000 })
    const { ticket } = await srv.api.ok<Ticket>('GET', '/api/dispatch/tickets/RLB-3')
    expect(ticket.title).toBe("Write the project's rules")
    expect(ticket.acceptance).toContain('AGENTS.md')
    expect(await plansAsked(srv.api, 'RLB-3')).toHaveLength(1)
    expect(await plansAsked(srv.api, 'RLB-1')).toEqual([])
    const { start: b } = await srv.api.ok<{ start: { offerRules: boolean } }>('GET', '/api/dispatch/tickets/RLB-2/start')
    expect(b.offerRules).toBe(false)
  } finally {
    await srv.stop()
  }
})
