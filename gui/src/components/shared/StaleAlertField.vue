<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import { Input } from '@/components/ui/input'
import { Field, FieldError, FieldLabel } from '@/components/ui/field'
import {
    Select,
    SelectContent,
    SelectItem,
    SelectTrigger,
    SelectValue,
} from '@/components/ui/select'
import { STALE_MAX_HOURS, type StaleMode } from '@/lib/staleness'

// The staleness alert of a policy or of a destination's retention or check:
// automatic (from the schedule), a number of hours, or off. The parent form
// owns both values and validates the hours (staleHoursRule) for 'custom'.
const { t } = useI18n()

const props = defineProps<{
    id: string
    label: string
    help: string
    // limitHours is the automatic limit in effect for the saved settings, as
    // the server computed it; shown while the mode is 'auto'.
    limitHours?: number
    error?: string
}>()

const mode = defineModel<StaleMode>('mode', { required: true })
const hours = defineModel<number | string>('hours', { required: true })
</script>

<template>
    <Field>
        <FieldLabel :for="props.id">{{ props.label }}</FieldLabel>
        <div class="flex flex-wrap items-center gap-2">
            <Select :model-value="mode" @update:model-value="mode = $event as StaleMode">
                <SelectTrigger :id="props.id" class="w-48">
                    <SelectValue />
                </SelectTrigger>
                <SelectContent>
                    <SelectItem value="auto">{{ t('staleAlert.auto') }}</SelectItem>
                    <SelectItem value="custom">{{ t('staleAlert.custom') }}</SelectItem>
                    <SelectItem value="off">{{ t('staleAlert.off') }}</SelectItem>
                </SelectContent>
            </Select>
            <template v-if="mode === 'custom'">
                <Input :id="`${props.id}-hours`" v-model="hours" type="number" min="1" :max="STALE_MAX_HOURS"
                    class="w-28" :aria-label="t('staleAlert.hoursLabel')"
                    :class="props.error ? 'border-destructive focus-visible:ring-destructive/30' : ''" />
                <span class="text-muted-foreground text-sm">{{ t('staleAlert.hours') }}</span>
            </template>
        </div>
        <FieldError v-if="props.error">{{ props.error }}</FieldError>
        <p class="text-muted-foreground text-xs">{{ props.help }}</p>
        <p v-if="mode === 'auto' && props.limitHours" class="text-muted-foreground text-xs">
            {{ t('staleAlert.currentLimit', { hours: props.limitHours }) }}
        </p>
    </Field>
</template>
