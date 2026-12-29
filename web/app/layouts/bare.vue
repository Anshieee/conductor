<script setup lang="ts">
// The join page's layout (and /decide's, /paste's): fullscreen as under the default layout, the F key and the change listener once.
const fs = useFullscreenToggle()
fs.listen()
fs.shortcuts()
</script>

<template>
  <div class="h-full flex flex-col bg-default">
    <!-- The page, and the line at its foot (#1270), the layout's last row. This layout mounts no palette and no list of shortcuts, so
         its bar offers neither. -->
    <div class="flex min-h-0 flex-1 flex-col">
      <slot />
    </div>
    <MessageLine />
  </div>
</template>
