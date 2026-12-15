<script setup lang="ts">
// The duration of a job, step or command: fixed once it ended, and counting
// up every second while it runs, from the browser's clock alone.
import { computed } from 'vue'
import { useNow } from '@/composables/useNow'
import { formatDuration } from '@/lib/jobUtils'

const props = withDefaults(defineProps<{
    startedAt: string | null | undefined
    endedAt: string | null | undefined
    // live: whether the job is still running. A step left without an end
    // time by a job that stopped abnormally must not count up forever.
    live?: boolean
}>(), { live: true })

const running = computed(() => props.live && !!props.startedAt && !props.endedAt)
const now = useNow(running)
const text = computed(() => formatDuration(props.startedAt, props.endedAt, running.value ? now.value : undefined))
</script>

<template>
    <span :data-running="running || undefined">{{ text }}</span>
</template>
