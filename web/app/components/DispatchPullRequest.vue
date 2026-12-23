<script setup lang="ts">
import type { DispatchTicket, PullOffer, PullOpened } from '~/composables/useDispatch'
import { displayBy } from '~/utils/brakeman'
import { linkLabel } from '~/utils/dispatch'

/**
 * The ticket's pull request (#1333): once its crew finished with an approved change, the title and the text made of the done lines and the
 * checks, both to change here, and one press that pushes the change to a branch of its own and opens the pull request with the person's own
 * git and gh. With no gh signed in the press opens GitHub's own form, filled in. Once the change has its pull request, the way to it stands
 * here instead. Why nothing was opened is said in place, and the next press goes on from there, never making a second one.
 */
const props = defineProps<{
  ticket: DispatchTicket
  /** The ticket's newest run once it ended, '' for none: another one is another change. */
  run: string
}>()
const emit = defineEmits<{ ticket: [ticket: DispatchTicket] }>()

const api = useDispatchApi()
const identity = useIdentity()
const copy = useCopy()

const offer = ref<PullOffer | null>(null)
const title = ref('')
const text = ref('')
const busy = ref(false)
const error = ref('')
const opened = ref<PullOpened | null>(null)

const key = computed(() => props.ticket.key)
/** What the offer hangs on: the ticket, its newest run, and its delivery links (one may be this change's pull request). */
const about = computed(() => [key.value, props.run, ...(props.ticket.links ?? []).filter((l) => l.kind === 'delivery').map((l) => l.id)].join(' '))
let asked = 0
async function read() {
  const mine = ++asked
  const of = key.value
  if (!props.run) {
    offer.value = null
    return
  }
  try {
    const o = await api.pullOffer(of)
    if (mine !== asked) return
    // The same change for the same repository, read again, keeps what the person wrote.
    if (o?.candidate !== offer.value?.candidate || o?.repository !== offer.value?.repository || !title.value) {
      const left = o?.candidate ? takeLeft(o) : null
      title.value = left?.title ?? o?.title ?? ''
      text.value = left?.text ?? o?.text ?? ''
      opened.value = left?.opened ?? null
      error.value = ''
    }
    offer.value = o
  } catch (e) {
    if (mine === asked) error.value = `The pull request could not be read: ${(e as Error).message}`
  }
}
watch(key, () => {
  offer.value = null
  opened.value = null
  title.value = ''
  text.value = ''
  error.value = ''
})
watch(about, read, { immediate: true })

const url = computed(() => offer.value?.url || (opened.value?.state === 'opened' ? opened.value.url : ''))
const form = computed(() => (!url.value && opened.value?.state === 'form' ? opened.value : null))

/** What the page showed when it went to the form itself, kept in its history entry for Back: the person's words, and the form with what is left to them. */
interface Left { candidate: string; repository: string; title: string; text: string; opened: PullOpened }
function takeLeft(o: PullOffer): Left | null {
  const { pullLeft, ...state } = (window.history.state ?? {}) as { pullLeft?: Left }
  if (!pullLeft || pullLeft.candidate !== o.candidate || pullLeft.repository !== o.repository) return null
  window.history.replaceState(state, '')
  return pullLeft
}

/** Opens the form in a tab of its own. A push can outlast what the browser counts the press for, and it then blocks the tab: this one goes there. */
function openForm(o: PullOffer, form: PullOpened) {
  const tab = window.open('about:blank', '_blank')
  if (tab) {
    tab.opener = null
    tab.location.replace(form.url)
    return
  }
  const pullLeft: Left = { candidate: o.candidate ?? '', repository: o.repository ?? '', title: title.value, text: text.value, opened: { ...form } }
  window.history.replaceState({ ...window.history.state, pullLeft }, '')
  window.location.assign(form.url)
}

let gone = false
onBeforeUnmount(() => {
  gone = true
})

async function press() {
  const o = offer.value
  if (busy.value || !o?.candidate || o.refused || !title.value.trim()) return
  const [of, run] = [key.value, props.run]
  busy.value = true
  error.value = ''
  try {
    const by = displayBy(identity.name.value)
    const r = await api.openPull(of, { candidate: o.candidate, repository: o.repository ?? '', title: title.value.trim(), text: text.value, ...(by ? { byName: by } : {}) })
    // The person has gone on, or the ticket has another run by now: an answer that comes late takes them nowhere.
    if (gone || of !== key.value || run !== props.run) return
    opened.value = r.pullRequest
    if (r.pullRequest.state === 'form') openForm(o, r.pullRequest)
    if (r.ticket) emit('ticket', r.ticket)
  } catch (e) {
    if (of === key.value) error.value = (e as Error).message
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <section v-if="offer || error" class="flex flex-col gap-3 rounded-lg p-4 ring ring-default" aria-label="Pull request" data-pull :data-pull-state="url ? 'opened' : form ? 'form' : offer?.refused ? 'refused' : 'ready'">
    <div v-if="url" class="flex flex-wrap items-center gap-3">
      <p class="min-w-0 flex-1 text-sm [overflow-wrap:anywhere]">
        This change's pull request: <span class="text-highlighted">{{ linkLabel(url) }}</span>
      </p>
      <UButton label="Open it on GitHub" icon="i-lucide-external-link" color="neutral" variant="outline" :to="url" target="_blank" rel="noopener noreferrer" data-pull-open />
    </div>
    <template v-else-if="offer">
      <h2 class="text-sm font-medium text-highlighted">Pull request</h2>
      <template v-if="offer.candidate">
        <UFormField label="Title">
          <UInput v-model="title" maxlength="256" class="w-full" :disabled="busy" data-pull-title />
        </UFormField>
        <UFormField label="Text">
          <UTextarea v-model="text" :rows="6" autoresize :maxrows="16" class="w-full" :disabled="busy" data-pull-text />
        </UFormField>
      </template>
      <p v-if="offer.unpublished" class="text-sm text-warning" data-pull-unpublished>This also publishes {{ offer.unpublished === 1 ? '1 commit' : `${offer.unpublished} commits` }} from before the crew began that {{ offer.repository }} does not have yet.</p>
      <p v-if="offer.refused" class="text-sm text-warning [overflow-wrap:anywhere]" data-pull-refused>{{ offer.refused }}</p>
      <div v-else class="flex flex-wrap items-center gap-3">
        <UButton :label="form ? 'Try again' : 'Open the pull request'" icon="i-lucide-git-pull-request" :color="form ? 'neutral' : 'primary'" :variant="form ? 'outline' : 'solid'" :loading="busy" :disabled="!title.trim()" data-pull-press @click="press" />
        <p v-if="!form" class="min-w-0 basis-60 grow text-xs text-muted">Pushes the change to a new branch of {{ offer.repository }} with your own git, and moves the ticket to In review.</p>
      </div>
      <div v-if="form" class="flex flex-col gap-2 border-t border-default pt-3 text-sm" role="status" data-pull-form>
        <p class="[overflow-wrap:anywhere]">The change is pushed to <span class="font-mono" data-mono="id">{{ form.branch }}</span>. {{ form.why }} Finish on GitHub's own form, then add the pull request under Links.</p>
        <p v-if="form.cut" class="text-warning">The text is too long for the form and was cut there. Copy it and paste it in.</p>
        <div class="flex flex-wrap items-center gap-2">
          <UButton label="Open GitHub's form" icon="i-lucide-external-link" :to="form.url" target="_blank" rel="noopener noreferrer" data-pull-form-open />
          <UButton v-if="form.cut" label="Copy the text" icon="i-lucide-copy" color="neutral" variant="outline" @click="copy(text, 'Text copied')" />
        </div>
      </div>
    </template>
    <p v-if="opened?.notice" class="text-sm text-warning [overflow-wrap:anywhere]" data-pull-notice>{{ opened.notice }}</p>
    <p v-if="error" role="alert" class="text-sm text-error [overflow-wrap:anywhere]" data-pull-error>{{ error }}</p>
  </section>
</template>
