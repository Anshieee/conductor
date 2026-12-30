import { readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'

// Approve and start (#1358), where the screens draw it. The app's vitest mounts no component: each source is checked for the bindings
// that draw the rule; what a browser shows is start.spec.ts's and needs-start.spec.ts's.

const src = (name: string) => readFileSync(new URL(`./${name}.vue`, import.meta.url), 'utf8')

describe("a plan's card in Needs you", () => {
  const item = src('InboxItem')
  it("shows what counts as done and who builds and checks whoever wrote the brief: Brakeman's brief never takes their place", () => {
    expect(item).toMatch(/<section v-if="card"[^>]*data-inbox-plan>/)
    expect(item).toMatch(/<section v-if="brakeman"[^>]*data-inbox-brief="brakeman">/)
    expect(item).not.toMatch(/v-else-if="card"/)
    expect(item.indexOf('data-inbox-plan>')).toBeLessThan(item.indexOf('data-inbox-brief="brakeman"'))
    // The Yolo warning is drawn with the answers (BoardAnswers), which come after the brief.
    expect(item.indexOf('data-inbox-brief="brakeman"')).toBeLessThan(item.indexOf('<BoardAnswers'))
    expect(src('BoardAnswers')).toContain('data-inbox-plan-yolo')
  })
})

describe("the ticket's Start", () => {
  const start = src('DispatchStart')
  const plan = src('DispatchPlan')
  it('keeps the Yolo warning above its button', () => {
    expect(start.indexOf('data-start-yolo="on"')).toBeGreaterThan(0)
    expect(start.indexOf('data-start-yolo="on"')).toBeLessThan(start.indexOf('data-start-press'))
  })
  it('approves whatever an approval cures: proposed, superseded, or approved before an edit of the ticket', () => {
    expect(start).toContain("c.state === 'proposed' || c.state === 'superseded' || (c.stale?.remedy === 'approve' && planRemedy(c) === 'approve')")
    expect(start).toContain('const approves = computed(() => waits.value && !!given.value && !trial.value)')
  })
  it('is the one control: the Plan section approves no plan of one builder and one checker, and hands a chosen one to Start', () => {
    expect(plan).toMatch(/v-if="planRemedy\(featured\) === 'approve' && twoSteps" label="Approve again"/)
    expect(plan).toMatch(/v-if="approvable\(p\) && startsIt\(p\)" label="Choose for Start"/)
    expect(plan).toMatch(/v-else-if="approvable\(p\) && twoStepsOf\(p\)" label="Approve"/)
    expect(plan).toMatch(/if \(startsIt\(p\)\) \{\s*emit\('start', p\)/)
  })
})
