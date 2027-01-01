<script setup lang="ts">
/**
 * TimeAgo shows a timestamp in a <time> element. By default it reads as a
 * relative time ("3h ago") with the absolute date and time as its tooltip, as
 * tables do; mode="absolute" swaps them, as detail pages do. Relative times
 * follow the page's one clock (useNow), so they stay current on a page left open.
 */
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { useNow } from '@/composables/useNow'
import { EMPTY_VALUE, formatDateTime, formatRelative } from '@/lib/format'

const props = withDefaults(defineProps<{
    value: string | number | Date | null | undefined
    mode?: 'relative' | 'absolute'
    /** Shown when value is empty, instead of the usual placeholder. */
    fallback?: string
}>(), {
    mode: 'relative',
    fallback: undefined,
})

// The locale is read so a language change re-renders the text.
const { locale } = useI18n()

const date = computed(() => {
    if (props.value === null || props.value === undefined || props.value === '') return null
    const d = props.value instanceof Date ? props.value : new Date(props.value)
    return Number.isNaN(d.getTime()) ? null : d
})
const now = useNow(computed(() => date.value !== null))
const absolute = computed(() => (locale.value, formatDateTime(date.value)))
const relative = computed(() => (locale.value, formatRelative(date.value, now.value)))
</script>

<template>
    <time v-if="date" :datetime="date.toISOString()" :title="mode === 'relative' ? absolute : relative"
        :class="{ 'whitespace-nowrap': mode === 'relative' }" data-testid="time-ago">{{ mode === 'relative' ? relative : absolute }}</time>
    <span v-else>{{ fallback ?? EMPTY_VALUE }}</span>
</template>
