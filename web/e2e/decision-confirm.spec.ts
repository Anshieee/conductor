import type { Page } from '@playwright/test'
import { expect, test } from './fixtures'
import { inboxItem, stubInbox, wholeItem, type StubItem } from './inbox-stub'

// Needs you, the step before an action that takes something back or takes a result no check passed (#1405): Accept anyway, Withdraw and
// Cancel ask first, in their own words; Keep it (and Escape) sends nothing and leaves the item as it was; the yes sends that one
// action, once, by its operation's own route at the revision it was read at. The inbox is stubbed in the browser (inbox-stub.ts), and
// so is the owner's reply to the one command: the spec holds what this page asks and sends, never what the server does with it.

/** A command this page sent: its path and its body. */
interface Sent {
  path: string
  body: { commandId?: string; opId?: string; expectedRevision?: number; expectedRev?: number }
}

/** Every command on a task or a plan that leaves the page, kept and answered as its owner answers one it took. */
async function commands(page: Page): Promise<Sent[]> {
  const sent: Sent[] = []
  await page.route(
    (u) => /^\/api\/(runs\/[^/]+\/tasks\/[^/]+|dispatch\/plans\/[^/]+)\/[a-z]+$/.test(u.pathname),
    async (route) => {
      const req = route.request()
      if (req.method() !== 'POST') return route.fallback()
      const body = req.postDataJSON() as Sent['body']
      sent.push({ path: new URL(req.url()).pathname, body })
      await route.fulfill({ status: 200, json: { receipt: { commandId: body.commandId, opId: body.opId, status: 'done' } } })
    },
  )
  return sent
}

interface Case {
  /** The action's name and label, as the item gives them. */
  name: string
  label: string
  item: () => StubItem
  /** The question's title and what it says under it, for the item. */
  title: (task: string) => string
  detail: string | RegExp
}

const routeOf = (it: StubItem, name: string) => (wholeItem(it).actions as Array<{ name: string; route: string; expect: string }>).find((a) => a.name === name)!

/** A task that may be cancelled: the stub's failed task with the Cancel the server words (inbox.go, taskItem) beside its Retry. */
function cancellable(): StubItem {
  const it = inboxItem('task')
  const retry = routeOf(it, 'retry')
  const cancel = { name: 'cancel', label: 'Cancel', expect: retry.expect, confirm: true, scope: `Cancels ${it.task}: its attempt in flight is stopped and nothing else is blocked by it; at run revision ${retry.expect}`, route: retry.route.replace(/retry$/, 'cancel') }
  it.item = { actions: [retry, cancel] }
  return it
}

const CASES: Case[] = [
  { name: 'accept', label: 'Accept anyway', item: () => inboxItem('task'), title: (t) => `Accept ${t}'s last result anyway?`, detail: /^Its last submitted commit becomes the task's result although a check failed it, and the tasks that need \S+ start from it\.$/ },
  { name: 'cancel', label: 'Cancel', item: cancellable, title: (t) => `Cancel the task ${t}?`, detail: 'The tasks that need it never start. A retry can allow it one more attempt later.' },
  { name: 'withdraw', label: 'Withdraw', item: () => inboxItem('plan'), title: () => 'Withdraw?', detail: /^Withdraws revision 1 of STB-\d+ at its revision 1: it can no longer be approved or launched$/ },
]

for (const c of CASES) {
  test(`${c.label} asks first: Keep it and Escape send nothing, and the yes sends it once`, async ({ page }) => {
    const it = c.item()
    await stubInbox(page, [it])
    const sent = await commands(page)
    await page.goto(`/decisions?item=${encodeURIComponent(it.ref)}`)
    const card = page.locator(`[data-inbox-item="${it.ref}"]`)
    const button = card.locator(`[data-inbox-action="${c.name}"]`)
    const dialog = page.getByRole('dialog', { name: c.title(it.task ?? ''), exact: true })

    // Its button says a question follows; the question is its own, with the way back beside the yes.
    await expect(button).toHaveText(`${c.label}…`)
    await button.click()
    await expect(dialog).toBeVisible()
    await expect(dialog.getByText(c.detail)).toBeVisible()
    await expect(dialog.locator('[data-inbox-confirm]')).toHaveText(c.label)

    // Keep it: the question goes, the item is as it was, its button to press again and the focus back on it.
    await dialog.getByRole('button', { name: 'Keep it', exact: true }).click()
    await expect(dialog).toHaveCount(0)
    await expect(button).toBeEnabled()
    await expect(button).toBeFocused()
    expect(sent, 'nothing is sent by Keep it').toEqual([])

    // Escape is the same no.
    await button.click()
    await expect(dialog).toBeVisible()
    await page.keyboard.press('Escape')
    await expect(dialog).toHaveCount(0)
    await expect(button).toBeEnabled()
    expect(sent, 'nothing is sent by Escape').toEqual([])

    // The yes: that action by its own route, at the revision the item was read at, and nothing else before or after it.
    await button.click()
    await expect(dialog).toBeVisible()
    expect(sent, 'nothing is sent before the yes').toEqual([])
    await dialog.locator('[data-inbox-confirm]').click()
    await expect(dialog).toHaveCount(0)
    // The action's steps are drawn once its reply is in and its track is read: whatever it sends is sent by then.
    await expect(card.locator('[data-inbox-delivery]')).toBeVisible()
    await expect(button).toBeEnabled()
    const a = routeOf(it, c.name)
    expect(sent.map((s) => s.path)).toEqual([a.route.replace(/^POST /, '')])
    expect(sent[0]!.body.expectedRevision ?? sent[0]!.body.expectedRev).toBe(Number(a.expect))
    expect(sent[0]!.body.commandId ?? sent[0]!.body.opId).toBeTruthy()
  })
}
