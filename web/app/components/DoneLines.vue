<script setup lang="ts">
import type { LineAnswer } from '~/composables/useSessions'

/**
 * A checker's answer for each of the ticket's done lines (#1333): the line's words as the server kept them with the answer, met or not,
 * and how it was tried. On the run's page (RunTasks) and under Runs on the ticket's (DispatchCandidates). The words are plain text.
 */
defineProps<{ lines: readonly LineAnswer[] }>()
</script>

<template>
  <ol class="flex flex-col gap-1.5" aria-label="Done lines" data-done-lines>
    <li v-for="l in lines" :key="l.n" class="flex items-start gap-2" :data-done-line="l.n" :data-done-line-met="l.met">
      <UBadge :label="l.met ? 'met' : 'not met'" :color="l.met ? 'success' : 'warning'" variant="subtle" size="sm" class="w-16 flex-none justify-center" />
      <span class="min-w-0 break-words">
        <span class="text-default">{{ l.n }}. {{ l.text }}</span>
        <span class="block text-muted" data-done-line-how>{{ l.how }}</span>
      </span>
    </li>
  </ol>
</template>
