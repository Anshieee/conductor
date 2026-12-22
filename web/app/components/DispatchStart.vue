<script setup lang="ts">
import type { DispatchTicket, PlanSummary } from '~/composables/useDispatch'
import type { AgentInfo } from '~/composables/useSessions'
import type { TicketPlans } from '~/composables/useTicketPlans'
import { capacityKey } from '~/utils/capacity'
import { launchLines, sheetNotes, sheetRows } from '~/utils/crewLaunch'
import { launchBlockers, revisionTag, yoloWords } from '~/utils/dispatchPlans'
import { planWith, startChoices, startMembers, startPair, vendorWords, type StartPair, type TicketStart } from '~/utils/ticketStart'

/**
 * Start (#1333): the ticket page's main action. It says who builds and who checks, each changed here before the press, and one press
 * launches the approved plan. With another agent chosen, the press first proposes the same plan with that agent and approves it: the
 * person's press is the approval, of the plan they approved and the agent they just chose. A step that fails is said in place, and the next
 * press goes on from it, never making a second run. Without an approved plan it says that one comes first. A run at work is shown in
 * place of the press. A trial's plan asks first, in its launch dialog, which says how many candidates it starts.
 */
const props = defineProps<{
  ticket: DispatchTicket
  plans: TicketPlans
  project: string
  archived: boolean
  agents: readonly AgentInfo[]
  /** The ticket's run at work, when one is. */
  running: { id: string; label: string } | null
}>()
const emit = defineEmits<{ trial: [] }>()

const api = useDispatchApi()
const approved = computed(() => props.plans.approved.value)
const body = computed(() => (approved.value ? (props.plans.bodies.get(approved.value.id) ?? null) : null))
const trial = computed(() => !!body.value?.crew.compare)

/** The server's own pick, for a ticket with no plan, and whether one vendor is all there is. */
const picked = ref<TicketStart | null>(null)
watch(
  () => props.ticket.key,
  async (key) => {
    picked.value = null
    try {
      const s = await api.start(key)
      if (key === props.ticket.key) picked.value = s
    } catch {
      // Only words are lost: the plan's own members are shown, and the server picks again as a plan is made.
    }
  },
  { immediate: true },
)

/** Who builds and who checks as the plan has them, else as the server would; null for a plan of another shape. */
const given = computed<StartPair | null>(() => (body.value ? startPair(body.value.crew) : approved.value || !picked.value?.builder ? null : picked.value))
const chosen = reactive<{ builder?: string; checker?: string }>({})
watch(
  () => props.ticket.key,
  () => {
    delete chosen.builder
    delete chosen.checker
  },
)
const pair = computed<StartPair | null>(() => (given.value ? { builder: chosen.builder ?? given.value.builder, checker: chosen.checker ?? given.value.checker } : null))
const changed = computed(() => !!pair.value && !!given.value && (pair.value.builder !== given.value.builder || pair.value.checker !== given.value.checker))
const choices = computed(() => startChoices(props.agents, pair.value ? [pair.value.builder, pair.value.checker] : []))
const others = computed(() => {
  if (!body.value || given.value) return ''
  const { builders, checkers } = startMembers(body.value.crew)
  return `${builders.join(', ')} ${builders.length === 1 ? 'builds' : 'build'}; ${checkers.length ? `${checkers.join(', ')} ${checkers.length === 1 ? 'checks' : 'check'}` : 'nobody checks'}. Revise the plan to change who does what.`
})
const sameVendor = computed(() => (pair.value ? vendorWords(pair.value, props.agents, !!picked.value?.oneVendor) : ''))
const yolo = computed(() => (body.value ? yoloWords(body.value.crew.yolo) : null))

// What needs the person before the press, as the crew's launch sheet says it: an agent signed out, a limit reached.
const cap = useCapacity()
const accounts = useAccounts()
onMounted(() => void accounts.store.load())
const members = computed(() => {
  const p = pair.value
  if (!p || !body.value) return []
  const names = startMembers(body.value.crew)
  // An agent just chosen takes nothing of the one before: its model and its account go with it.
  const as = (name: string, agentId: string) => {
    const m = body.value!.crew.members!.find((x) => x.name === name)!
    return m.agentId === agentId ? m : { name, agentId }
  }
  return [as(names.builders[0]!, p.builder), as(names.checkers[0]!, p.checker)]
})
const viewOf = (q: Parameters<typeof cap.entry>[0]) => cap.entry(q).view
const lines = computed(() => launchLines(members.value, { agents: props.agents, doc: accounts.doc.value, managed: true, yolo: !!body.value?.crew.yolo, view: viewOf }))
const notes = computed(() => sheetNotes(sheetRows(lines.value, members.value, accounts.doc.value, viewOf), viewOf))
watch(
  () => lines.value.map((l) => capacityKey(l.query)).join(' '),
  (_key, _old, onCleanup) => {
    const shown = lines.value.map((l) => ({ ...l.query }))
    for (const q of shown) void cap.store.watch(q)
    onCleanup(() => shown.forEach((q) => cap.store.unwatch(q)))
  },
  { immediate: true },
)

const blockers = computed(() => launchBlockers(approved.value, { ticket: props.ticket, project: props.project, archived: props.archived, server: props.plans.server }))
const proposed = computed(() => props.plans.plans.value.find((p) => p.state === 'proposed') ?? null)
/** Why Start cannot be pressed: no plan, one not approved yet, or what stops a launch. */
const why = computed(() => {
  if (!props.plans.listed.value) return 'Reading the plan…'
  if (!approved.value) return proposed.value ? `Approve revision ${proposed.value.n} of the plan first.` : 'A plan comes first: propose one below and approve it.'
  if (blockers.value.length) return `${blockers.value[0]}.`
  if (!body.value) {
    const e = props.plans.bodyErrors.get(approved.value.id)
    return e ? `The plan could not be read: ${e}` : 'Reading the plan…'
  }
  return ''
})
const refusedByServer = computed(() => !!approved.value && !!(props.plans.server.managedOff || props.plans.server.noLedger))

const step = ref<'' | 'plan' | 'launch'>('')
const error = ref('')
const started = ref<{ id: string; label: string } | null>(null)
/** The launch sent and not settled: the next press sends the same one again, never another run. */
const op = ref<{ id: string; plan: PlanSummary } | null>(null)
/** A revision with the agents chosen that is proposed and not approved yet: the next press approves it, and proposes no other. */
let made: { from: string; pair: StartPair; plan: PlanSummary } | null = null
watch(
  () => props.ticket.key,
  () => {
    op.value = null
    made = null
    error.value = ''
    started.value = null
  },
)

async function withChosen(from: PlanSummary, p: StartPair): Promise<PlanSummary> {
  if (!made || made.from !== from.id || made.pair.builder !== p.builder || made.pair.checker !== p.checker) {
    const plan = await props.plans.propose(planWith(from, body.value!, p))
    if (!plan) throw new Error('the plan with these agents was not made')
    made = { from: from.id, pair: { ...p }, plan }
  }
  const plan = await props.plans.approve(made.plan, '')
  if (!plan) throw new Error('the plan with these agents was not approved')
  made = null
  return plan
}

async function start() {
  if (step.value || (!op.value && (why.value || !approved.value))) return
  if (!op.value && trial.value) {
    emit('trial')
    return
  }
  const key = props.ticket.key
  error.value = ''
  try {
    if (!op.value) {
      let plan = approved.value!
      if (changed.value) {
        step.value = 'plan'
        plan = await withChosen(plan, { ...pair.value! })
        if (key !== props.ticket.key) return
      }
      op.value = { id: props.plans.mintOpId(), plan }
    }
    step.value = 'launch'
    const out = await props.plans.launch(op.value.plan, '', op.value.id)
    if (key !== props.ticket.key) return
    if (out.state !== 'pending') op.value = null
    if (out.state === 'started') started.value = { id: out.launch.runId, label: out.launch.label }
    else error.value = out.state === 'failed' ? `The run could not start: ${out.words}` : out.words
  } catch (e) {
    if (key === props.ticket.key) error.value = op.value ? `${(e as Error).message}: press Start again; it is the same launch` : props.plans.failureWords(e)
  } finally {
    step.value = ''
  }
}
/** The run at work: the ticket's, or the one just started until the ticket's runs are read again. */
const run = computed(() => props.running ?? started.value)
watch(
  () => props.running?.id,
  (id) => id && (started.value = null),
)
</script>

<template>
  <section class="flex flex-col gap-2 rounded-lg p-4 ring ring-default" aria-label="Start" data-start :data-start-state="run ? 'running' : why ? 'blocked' : 'ready'">
    <div class="flex flex-wrap items-end gap-3">
      <template v-if="run">
        <p class="min-w-0 flex-1 self-center text-sm">A crew is at work: <span class="text-highlighted">{{ run.label || run.id }}</span></p>
        <UButton label="Open the run" icon="i-lucide-arrow-right" color="neutral" variant="outline" :to="`/runs/${encodeURIComponent(run.id)}`" :data-start-run="run.id" />
      </template>
      <template v-else>
        <template v-if="pair">
          <UFormField label="Builds" size="sm" class="w-full sm:w-60">
            <USelect :model-value="pair.builder" :items="choices" :disabled="!!step || !!op" aria-label="Who builds" class="w-full" :data-start-builder="pair.builder" @update:model-value="(v) => (chosen.builder = String(v))" />
          </UFormField>
          <UFormField label="Checks" size="sm" class="w-full sm:w-60">
            <USelect :model-value="pair.checker" :items="choices" :disabled="!!step || !!op" aria-label="Who checks" class="w-full" :data-start-checker="pair.checker" @update:model-value="(v) => (chosen.checker = String(v))" />
          </UFormField>
        </template>
        <p v-else-if="others" class="min-w-0 flex-1 self-center text-sm text-muted" data-start-members>{{ others }}</p>
        <UButton label="Start" icon="i-lucide-play" :loading="!!step" :disabled="!op && !!why" data-start-press @click="start" />
      </template>
    </div>
    <template v-if="!run">
      <p v-if="why && !op" class="flex flex-wrap items-center gap-2 text-sm text-muted" data-start-why>
        {{ why }}
        <UButton v-if="refusedByServer" label="Try again" icon="i-lucide-rotate-cw" size="xs" color="neutral" variant="outline" @click="plans.forgetRefusals()" />
      </p>
      <p v-else-if="approved && yolo" class="text-xs" :class="yolo.tone === 'warning' ? 'text-warning' : 'text-muted'" :data-start-yolo="body?.crew.yolo ? 'on' : 'off'">
        Starts {{ revisionTag(approved.n) }} of the plan{{ changed ? ', approved again with the agents chosen here' : '' }}. {{ yolo.label }}: {{ yolo.words }}
      </p>
      <p v-if="sameVendor" class="text-xs text-muted" data-start-vendor>{{ sameVendor }}</p>
      <p v-for="n in notes" :key="n.words" class="text-xs" :class="n.color === 'error' ? 'text-error' : 'text-warning'" data-start-note>{{ n.words }}</p>
      <p v-if="error" role="alert" class="text-sm text-error [overflow-wrap:anywhere]" data-start-error>{{ error }}</p>
    </template>
  </section>
</template>
