<script setup lang="ts">
import { avatarTone } from '~/utils/avatar'
import { initials } from '~/utils/sessions'

/**
 * Somebody wrote in a session's chat, on its row in the list: the face of who wrote last and how many messages wait, until the
 * session is opened. A count kept with no name (by a version that did not keep one) is the pill alone.
 */
const props = defineProps<{ sessionId: string }>()
const unread = useChatUnread()
const waits = computed(() => unread.row(`session:${props.sessionId}`))
const words = computed(() => `${waits.value?.count} unread in chat, the last from ${waits.value?.by}`)
</script>

<template>
  <span v-if="waits?.by" class="inline-flex flex-none items-center gap-1 text-xs text-muted tabular-nums" role="img" :aria-label="words" :title="words" :data-chat-unread="waits.count">
    <span class="grid size-4 flex-none place-items-center rounded-full text-[9px] leading-none font-semibold select-none" :class="avatarTone(waits.by)" data-chat-unread-face>{{ initials(waits.by) }}</span>{{ waits.count }}
  </span>
  <ChatUnreadPill v-else-if="waits" :count="waits.count" class="flex-none" />
</template>
