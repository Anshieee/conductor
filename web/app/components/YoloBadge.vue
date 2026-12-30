<script setup lang="ts">
/**
 * "yolo": the session was launched with its agent's yolo recipe, so the agent skips its permission prompts. It says Conductor applied the
 * recipe, not that no dialog can appear. Neutral in both forms: a setting that is on is a standing fact, never amber (docs/design/
 * system.md, Amber when someone must act). `icon` shows the icon alone; `lit`, on a session's row in the list, a small switch that is
 * on with its word beside it: a mark, not a control.
 */
withDefaults(defineProps<{ icon?: boolean; lit?: boolean }>(), { icon: false, lit: false })
</script>

<template>
  <UTooltip text="Launched with its agent's yolo recipe: it skips its permission prompts">
    <UIcon v-if="icon" name="i-lucide-shield-off" class="size-3.5 flex-none text-muted" aria-label="yolo" data-yolo-badge />
    <span v-else-if="lit" class="inline-flex flex-none items-center gap-1 text-muted" data-yolo-badge>
      <span class="relative h-2.5 w-4 flex-none rounded-full bg-current" aria-hidden="true" data-yolo-mark><span class="absolute top-0.5 right-0.5 size-1.5 rounded-full bg-canvas" /></span>yolo
    </span>
    <UBadge v-else label="yolo" icon="i-lucide-shield-off" color="neutral" variant="subtle" size="sm" class="flex-none" data-yolo-badge />
  </UTooltip>
</template>
