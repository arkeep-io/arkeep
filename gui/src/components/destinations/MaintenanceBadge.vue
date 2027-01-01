<script setup lang="ts">
// A destination's maintenance mode (ADR 0026), the same on every page: In
// maintenance once no job holds the destination any more, Entering
// maintenance until then; since when and by whom in its tooltip.
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { Badge } from '@/components/ui/badge'
import { formatDateTime } from '@/lib/format'
import type { DestinationMaintenance } from '@/types'

const props = defineProps<{ maintenance: DestinationMaintenance }>()

const { t } = useI18n()

const title = computed(() => {
    const since = formatDateTime(props.maintenance.since)
    return props.maintenance.by
        ? t('repair.maintenance.sinceWithBy', { since, by: props.maintenance.by })
        : t('repair.maintenance.since', { since })
})
</script>

<template>
    <Badge variant="warning" data-testid="maintenance-badge" :title="title">
        {{ maintenance.effective ? t('repair.badge.inMaintenance') : t('repair.badge.entering') }}
    </Badge>
</template>
