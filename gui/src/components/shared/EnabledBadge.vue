<script setup lang="ts">
// Enabled or Disabled, the same everywhere: green like the other healthy
// states (an online agent, a succeeded job), muted when disabled. The primary
// orange is kept for actions, and for no state that needs attention.
import { useI18n } from 'vue-i18n'
import { Badge } from '@/components/ui/badge'

defineProps<{ enabled: boolean }>()

const { t } = useI18n()
</script>

<template>
    <Badge v-if="enabled" variant="outline" data-testid="enabled-badge"
        class="bg-green-500/10 text-green-700 dark:text-green-400 border-green-500/20">
        {{ t('common.enabled') }}
    </Badge>
    <Badge v-else variant="secondary" data-testid="disabled-badge">
        {{ t('common.disabled') }}
    </Badge>
</template>
