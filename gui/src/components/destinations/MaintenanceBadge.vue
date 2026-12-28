<script setup lang="ts">
// A destination's maintenance mode (ADR 0026), the same on every page: In
// maintenance once no job holds the destination any more, Entering
// maintenance until then; since when and by whom in its tooltip.
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { Badge } from '@/components/ui/badge'
import { formatDate } from '@/lib/jobUtils'
import type { DestinationMaintenance } from '@/types'

const props = defineProps<{ maintenance: DestinationMaintenance }>()

const { t } = useI18n()

const title = computed(() => {
    const since = formatDate(props.maintenance.since)
    return props.maintenance.by
        ? t('repair.maintenance.sinceWithBy', { since, by: props.maintenance.by })
        : t('repair.maintenance.since', { since })
})
</script>

<template>
    <Badge variant="outline" data-testid="maintenance-badge" :title="title"
        class="bg-orange-500/10 text-orange-700 dark:text-orange-400 border-orange-500/20">
        {{ maintenance.effective ? t('repair.badge.inMaintenance') : t('repair.badge.entering') }}
    </Badge>
</template>
