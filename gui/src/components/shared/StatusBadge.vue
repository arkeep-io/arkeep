<script setup lang="ts">
/**
 * StatusBadge shows a status as a word, an icon and a colour, never colour
 * alone. The status picks the colour (a Badge status variant) and the default
 * icon and label; a caller passes its own label ("Succeeded", "Offline") and,
 * when it says more, its own icon.
 */
import { computed, type Component, type HTMLAttributes } from 'vue'
import { Badge } from '@/components/ui/badge'
import { cn } from '@/lib/utils'
import { statusIcon, statusName, type Status } from '@/lib/status'

const props = withDefaults(defineProps<{
    status: Status
    /** Visible label; defaults to the generic name of the status. */
    label?: string
    /** Icon; defaults to the status icon. Pass null for a badge without one. */
    icon?: Component | null
    /** Spin the icon (a running job); motion-safe only. */
    spin?: boolean
    class?: HTMLAttributes['class']
}>(), {
    // undefined (not false) when absent, so a running badge can default to spinning
    spin: undefined,
    icon: undefined,
    label: undefined,
})

const iconComponent = computed(() => (props.icon === undefined ? statusIcon(props.status) : props.icon))
const text = computed(() => props.label ?? statusName(props.status))
// The default running icon is a spinner: let it spin unless told otherwise.
const spinning = computed(() => props.spin ?? (props.status === 'running' && props.icon === undefined))
</script>

<template>
    <Badge :variant="status" :class="cn('gap-1', props.class)" :data-status="status">
        <component :is="iconComponent" v-if="iconComponent" aria-hidden="true"
            :class="{ 'motion-safe:animate-spin': spinning }" />
        {{ text }}
    </Badge>
</template>
