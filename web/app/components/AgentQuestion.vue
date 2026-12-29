<script setup lang="ts">
import { markHidden } from '~/utils/hiddenMarks'
import { messageBytes, PERMISSION_FAILED } from '~/utils/permissionInput'
import { MAX_PERMISSION_MESSAGE, MAX_PERMISSION_TEXT, type PermissionAnswer, type TranscriptEntry } from '~/utils/protocol'
import { ReplyError } from '~/utils/reply'
import { permissionEnd } from '~/utils/transcript'

/**
 * A question a chat's agent asks with its own question tool (the entry's `ask`; docs/protocol.md, Permission requests): its words, each
 * choice a button that answers with one press, a field for words of one's own, and Deny with its reason. It draws what the session
 * read of the call and never the call's input; the answer names a choice by its place, or carries the person's words, and the session
 * makes what the agent is given. Who may answer is who may answer any permission request; anyone else sees the choices as text. Once
 * it is over, its words and how it ended.
 */
const props = withDefaults(
  defineProps<{
    entry: TranscriptEntry & Required<Pick<TranscriptEntry, 'ask'>>
    canAnswer: boolean
    answer: (a: Omit<PermissionAnswer, 't' | 'reqId'>) => Promise<boolean>
    /** A tile of the operator's own page: the question is answered where the tile opens. */
    answersElsewhere?: boolean
  }>(),
  { answersElsewhere: false },
)

const open = computed(() => props.entry.state === 'open')
const end = computed(() => permissionEnd(props.entry))
const words = ref('')
const reason = ref('')
const sending = ref(false)
const said = ref('')
const wordsLong = computed(() => messageBytes(words.value.trim()) > MAX_PERMISSION_TEXT)
const reasonLong = computed(() => messageBytes(reason.value.trim()) > MAX_PERMISSION_MESSAGE)

async function send(a: Pick<PermissionAnswer, 'choice' | 'pick' | 'text' | 'message'>) {
  if (!open.value || !props.canAnswer || sending.value) return
  sending.value = true
  said.value = ''
  try {
    await props.answer({ question: props.entry.question ?? '', call: props.entry.call ?? '', sha256: props.entry.inputSha256 ?? '', ...a })
  } catch (e) {
    said.value = (e instanceof ReplyError && PERMISSION_FAILED[e.code]) || 'The answer was not sent.'
  } finally {
    sending.value = false
  }
}
function sendWords() {
  const text = words.value.trim()
  if (text && !wordsLong.value) void send({ choice: 'answer', text })
}
function deny() {
  const message = reason.value.trim()
  if (!reasonLong.value) void send({ choice: 'deny', ...(message ? { message } : {}) })
}
/** An Enter held down since before the focus came here (Show it) answers nothing: only a press of its own does. */
function dropRepeat(e: KeyboardEvent) {
  if (e.repeat && e.key === 'Enter') e.preventDefault()
}
</script>

<template>
  <section
    class="flex flex-col gap-2.5 rounded-lg border px-3.5 py-3"
    :class="open ? 'border-warning bg-warning/10' : 'border-default bg-elevated/40'"
    data-permission-question
    data-agent-question
    :data-permission-state="entry.state"
    :data-question="entry.question"
    @keydown.capture="dropRepeat"
  >
    <div class="flex min-w-0 items-start gap-2">
      <span v-if="open" class="mt-1.5 size-2 flex-none rounded-full bg-warning" aria-hidden="true" />
      <h3 class="min-w-0 text-sm font-semibold break-words text-highlighted" data-agent-question-words><MarkedText :pieces="markHidden(entry.ask.words).pieces" /></h3>
    </div>

    <template v-if="open">
      <ul class="flex flex-col gap-1.5" data-agent-question-choices>
        <li v-for="(c, i) in entry.ask.choices" :key="i">
          <component
            :is="canAnswer ? 'button' : 'div'"
            :type="canAnswer ? 'button' : undefined"
            class="flex w-full min-w-0 flex-col rounded-md bg-default px-3 py-2 text-left text-sm ring-1 ring-default"
            :class="canAnswer && 'hover:bg-elevated focus-visible:outline-2 focus-visible:outline-primary disabled:opacity-75'"
            :disabled="canAnswer ? sending : undefined"
            data-agent-question-choice
            @click="canAnswer && send({ choice: 'answer', pick: i + 1 })"
          >
            <span class="font-medium break-words text-highlighted" data-agent-question-label><MarkedText :pieces="markHidden(c.label).pieces" /></span>
            <span v-if="c.description" class="text-xs break-words text-muted" data-agent-question-description><MarkedText :pieces="markHidden(c.description).pieces" /></span>
          </component>
        </li>
      </ul>
      <template v-if="canAnswer">
        <form class="flex items-center gap-2" data-agent-question-own @submit.prevent="sendWords">
          <UInput v-model="words" size="sm" placeholder="Or answer in your own words" aria-label="Answer in your own words" class="min-w-0 flex-1" data-agent-question-text />
          <UButton type="submit" label="Send" size="sm" color="neutral" variant="outline" class="flex-none" :disabled="sending || !words.trim() || wordsLong" data-agent-question-send />
        </form>
        <p v-if="wordsLong" class="text-xs text-muted" data-agent-question-long>The answer is too long: it takes at most 1000 bytes.</p>
        <form class="flex items-center gap-2" @submit.prevent="deny">
          <UInput v-model="reason" size="sm" placeholder="Why you deny, for the agent (optional)" aria-label="What the agent is told with a deny" class="min-w-0 flex-1" data-permission-message />
          <UButton type="submit" label="Deny" size="sm" color="neutral" variant="outline" class="flex-none" :disabled="sending || reasonLong" data-permission-deny />
        </form>
        <p v-if="reasonLong" class="text-xs text-muted" data-permission-message-long>The message to the agent is too long: it takes at most 500 bytes.</p>
      </template>
      <p v-else-if="!answersElsewhere" class="text-xs text-muted" data-permission-operator-only>Only the person who runs this server can answer.</p>
    </template>
    <p v-else class="text-xs break-words text-muted" data-permission-end><MarkedText :pieces="markHidden(end).pieces" /></p>
    <p v-if="said" class="text-xs text-error" role="status" data-permission-said>{{ said }}</p>
  </section>
</template>
