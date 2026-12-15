<script setup lang="ts">
// The bar of a list's bulk actions, shown while rows are checked: how many,
// the actions (default slot) and a way to clear the selection.
import { useI18n } from 'vue-i18n'
import { Loader2, X } from '@lucide/vue'
import { Button } from '@/components/ui/button'

defineProps<{ count: number; busy?: boolean }>()
defineEmits<{ clear: [] }>()

const { t } = useI18n()
</script>

<template>
    <div v-if="count > 0" data-testid="bulk-bar" role="toolbar" :aria-label="t('bulk.actions')"
        class="flex flex-wrap items-center gap-2 rounded-md border bg-muted/50 px-3 py-2">
        <span class="text-sm font-medium tabular-nums">{{ t('bulk.selected', { n: count }) }}</span>
        <Loader2 v-if="busy" class="w-4 h-4 animate-spin text-muted-foreground" />
        <div class="flex flex-wrap items-center gap-2">
            <slot />
        </div>
        <Button variant="ghost" size="sm" class="ml-auto" :disabled="busy" data-testid="bulk-clear" @click="$emit('clear')">
            <X class="w-4 h-4" />
            {{ t('bulk.clear') }}
        </Button>
    </div>
</template>
