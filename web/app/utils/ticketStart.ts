import type { NewPlan, PlanBody, PlanSummary } from '~/composables/useDispatch'
import type { AgentInfo } from '~/composables/useSessions'
import { planDecisionsOut } from './dispatchPlans'

/**
 * Start on a ticket (#1333): who builds and who checks, and the revision a changed choice needs. An approved plan's own members are shown;
 * with another agent chosen, the press proposes the same plan with that agent, approves it and launches it, since an approval covers the
 * agents it names. Without a plan the server says who would (GET …/{key}/start).
 */
export interface StartPair {
  builder: string
  checker: string
}

/** What the server picks when nobody chose (internal/api startReply): `oneVendor` when no agent of another vendor is there to check. */
export interface TicketStart extends StartPair {
  oneVendor: boolean
  /** The project has no rules file, and nobody has answered the offer to have one written. */
  offerRules?: boolean
}

type PlannedCrew = Pick<PlanBody['crew'], 'members' | 'tasks'>

/** The members of the plan's crew who do its work, and those who review it. */
export function startMembers(crew: PlannedCrew): { builders: string[]; checkers: string[] } {
  const of = (kind: 'work' | 'review') => [...new Set((crew.tasks ?? []).filter((t) => t.kind === kind).map((t) => t.member))]
  return { builders: of('work'), checkers: of('review') }
}

/**
 * The agents of a plan's one builder and its one checker (the server's pairOf); null for a crew of any other shape, whose agents are
 * changed by revising the plan.
 */
export function startPair(crew: PlannedCrew): StartPair | null {
  const { builders, checkers } = startMembers(crew)
  const members = crew.members ?? []
  if (members.length !== 2 || builders.length !== 1 || checkers.length !== 1 || builders[0] === checkers[0]) return null
  const agent = (name: string) => members.find((m) => m.name === name)?.agentId ?? ''
  return { builder: agent(builders[0]!), checker: agent(checkers[0]!) }
}

/** The approved plan proposed again with the agents chosen: all it hands over and asks for as it is, from the same commit. */
export function planWith(p: Pick<PlanSummary, 'id' | 'base'>, body: PlanBody, pair: StartPair): NewPlan {
  const out: NewPlan = { ready: { ...pair }, base: p.base, basedOn: p.id }
  if (body.references?.length) {
    out.references = body.references.map((r) => ({ path: r.path, ...(r.start ? { start: r.start } : {}), ...(r.end ? { end: r.end } : {}), ...(r.note ? { note: r.note } : {}) }))
  }
  if (body.attachments?.length) out.attachments = [...body.attachments]
  if (body.comments?.length) out.comments = body.comments.map((c) => c.id)
  if (body.constraints) out.constraints = body.constraints
  if (body.decisions?.length) out.decisions = planDecisionsOut(body.decisions)
  if (body.note) out.note = body.note
  if (body.source) out.source = body.source
  return out
}

type VendorAgent = Pick<AgentInfo, 'id' | 'name'> & Partial<Pick<AgentInfo, 'vendor' | 'available'>>

/** The agents a member may be given, each with its vendor; one that is not installed is shown and cannot be picked. Never the shell. */
export function startChoices(agents: readonly VendorAgent[], chosen: readonly string[] = []): Array<{ label: string; value: string; disabled: boolean }> {
  const out = agents
    .filter((a) => a.id !== 'shell')
    .map((a) => {
      const gone = a.available === false
      return { label: [a.name, gone ? 'not installed' : a.vendor].filter(Boolean).join(' · '), value: a.id, disabled: gone }
    })
    .sort((a, b) => Number(a.disabled) - Number(b.disabled))
  for (const id of new Set(chosen)) if (id && !out.some((o) => o.value === id)) out.push({ label: `${id} · not in the catalog`, value: id, disabled: true })
  return out
}

/** What is said when the checker is not another vendor's: '' when it is, or when a vendor is not known. */
export function vendorWords(pair: StartPair, agents: readonly VendorAgent[], oneVendor: boolean): string {
  const builder = agents.find((a) => a.id === pair.builder)
  const checker = agents.find((a) => a.id === pair.checker)
  if (!builder || !checker) return ''
  const same = pair.builder === pair.checker
  if (!same && (!builder.vendor || builder.vendor !== checker.vendor)) return ''
  const how = same ? `A fresh session of ${builder.name} checks the work` : `${builder.name} and ${checker.name} are both ${builder.vendor}'s`
  return oneVendor ? `${how}: no agent of another vendor is installed and signed in on this server.` : `${how}.`
}
