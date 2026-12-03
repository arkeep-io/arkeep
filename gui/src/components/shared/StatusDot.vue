<script setup lang="ts">
/**
 * StatusDot is a small solid dot in a status colour, for dense places (a run
 * history, a list row) where a badge would not fit. The label is always read
 * out by screen readers and shown as a native tooltip, so the colour is never
 * the only carrier. Running dots pulse unless reduced motion is asked for.
 */
import { computed, type HTMLAttributes } from 'vue'
import { cn } from '@/lib/utils'
import { statusName, type Status } from '@/lib/status'

const props = withDefaults(defineProps<{
    status: Status
    /** Accessible label and tooltip; defaults to the generic status name. */
    label?: string
    /** Pulse the dot; defaults to true for running. */
    pulse?: boolean
    /** Leave the label to the surrounding text (it already names the status). */
    decorative?: boolean
    class?: HTMLAttributes['class']
}>(), {
    // undefined (not false) when absent, so a running dot can default to pulsing
    pulse: undefined,
    label: undefined,
})

// Literal class names so Tailwind generates them.
const SOLID: Record<Status, string> = {
    healthy: 'bg-status-healthy-solid',
    warning: 'bg-status-warning-solid',
    failing: 'bg-status-failing-solid',
    stale: 'bg-status-stale-solid',
    running: 'bg-status-running-solid',
    idle: 'bg-status-idle-solid',
}

const text = computed(() => props.label ?? statusName(props.status))
const pulsing = computed(() => props.pulse ?? props.status === 'running')
</script>

<template>
    <span :class="cn('relative inline-flex size-2 shrink-0', props.class)" :data-status="status"
        :title="decorative ? undefined : text" :aria-hidden="decorative ? 'true' : undefined">
        <span v-if="pulsing" class="absolute inline-flex size-full rounded-full opacity-75 motion-safe:animate-ping"
            :class="SOLID[status]" />
        <span class="relative inline-flex size-full rounded-full" :class="SOLID[status]" />
        <span v-if="!decorative" class="sr-only">{{ text }}</span>
    </span>
</template>
