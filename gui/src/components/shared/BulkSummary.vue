<script setup lang="ts">
// What a bulk action did: how many rows it succeeded on, and each failure
// with its reason. The rows it failed on stay checked, to retry.
import { useI18n } from 'vue-i18n'
import { X } from '@lucide/vue'
import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import type { BulkSummaryData } from '@/lib/bulk'

defineProps<{ summary: BulkSummaryData }>()
defineEmits<{ dismiss: [] }>()

const { t } = useI18n()
</script>

<template>
    <Alert :variant="summary.failures.length ? 'destructive' : 'default'" data-testid="bulk-summary" class="relative pr-10">
        <AlertTitle>{{ summary.action }}</AlertTitle>
        <AlertDescription>
            <p>
                {{ t('bulk.succeeded', { n: summary.succeeded }) }}<template v-if="summary.failures.length">,
                    {{ t('bulk.failed', { n: summary.failures.length }) }}</template>.
            </p>
            <ul v-if="summary.failures.length" class="mt-1 list-disc pl-5">
                <li v-for="(f, i) in summary.failures" :key="i">{{ t('bulk.failure', { name: f.name, error: f.error }) }}</li>
            </ul>
        </AlertDescription>
        <Button variant="ghost" size="icon" class="absolute right-2 top-2 h-6 w-6" :aria-label="t('bulk.dismiss')"
            @click="$emit('dismiss')">
            <X class="w-4 h-4" />
        </Button>
    </Alert>
</template>
