<script setup lang="ts">
// DestinationDeleteDialog.vue: confirms the deletion of a destination.
//
// Deleting a destination that policies back up to detaches it from them, and
// they keep running with fewer copies (or none) without any error. So the
// dialog loads the policies that use the destination when it opens, lists
// them with links, and keeps Delete disabled until the admin confirms that
// those policies lose it. The server refuses such a delete (409) unless the
// request says force, which the dialog only sends after that confirmation.
import { computed, ref, watch } from 'vue'
import { RouterLink } from 'vue-router'
import { useI18n } from 'vue-i18n'
import {
    AlertDialog, AlertDialogCancel, AlertDialogContent, AlertDialogDescription,
    AlertDialogFooter, AlertDialogHeader, AlertDialogTitle,
} from '@/components/ui/alert-dialog'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Loader2 } from '@lucide/vue'
import { api, apiErrorMessage } from '@/services/api'
import type { ApiResponse } from '@/types'

interface UsageRef { id: string; name: string }
interface DestinationUsage { policies: UsageRef[] }

const props = defineProps<{
    open: boolean
    destination: { id: string; name: string } | null
}>()

const emit = defineEmits<{
    'update:open': [value: boolean]
    deleted: []
}>()

const { t } = useI18n()

const usage = ref<DestinationUsage | null>(null)
const loading = ref(false)
const deleting = ref(false)
const confirmed = ref(false)
const error = ref<string | null>(null)

const inUse = computed(() => !!usage.value && usage.value.policies.length > 0)

async function loadUsage(id: string): Promise<void> {
    usage.value = null
    error.value = null
    loading.value = true
    try {
        const res = await api<ApiResponse<DestinationUsage>>(`/api/v1/destinations/${id}/usage`)
        usage.value = res.data
    } catch (e) {
        error.value = apiErrorMessage(e, t('destinationDelete.checkFailed'))
    } finally {
        loading.value = false
    }
}

watch(() => props.open, (open) => {
    if (open && props.destination) {
        confirmed.value = false
        loadUsage(props.destination.id)
    }
}, { immediate: true })

async function confirmDelete(): Promise<void> {
    if (!props.destination) return
    deleting.value = true
    error.value = null
    // force only when the admin saw the policies and confirmed: a policy
    // that started using the destination meanwhile is refused (409).
    const force = inUse.value && confirmed.value
    try {
        await api(`/api/v1/destinations/${props.destination.id}${force ? '?force=true' : ''}`, { method: 'DELETE' })
        emit('update:open', false)
        emit('deleted')
    } catch (e) {
        const message = apiErrorMessage(e, t('destinations.deleteFailed'))
        await loadUsage(props.destination.id)
        confirmed.value = false
        error.value = message
    } finally {
        deleting.value = false
    }
}
</script>

<template>
    <AlertDialog :open="props.open" @update:open="emit('update:open', $event)">
        <AlertDialogContent>
            <AlertDialogHeader>
                <AlertDialogTitle>{{ t('destinations.deleteTitle') }}</AlertDialogTitle>
                <AlertDialogDescription>
                    <span v-if="props.destination">
                        {{ t('destinations.deleteBody', { name: props.destination.name }) }}
                    </span>
                </AlertDialogDescription>
            </AlertDialogHeader>

            <Alert v-if="error" variant="destructive">
                <AlertDescription>{{ error }}</AlertDescription>
            </Alert>

            <div v-if="loading" class="flex items-center gap-2 text-sm text-muted-foreground">
                <Loader2 class="size-4 animate-spin" />
                {{ t('destinationDelete.checking') }}
            </div>

            <div v-else-if="usage && inUse" class="flex flex-col gap-3 text-sm" data-testid="destination-usage">
                <div>
                    <p class="font-medium">{{ t('destinationDelete.policiesUsing', usage.policies.length) }}</p>
                    <ul class="mt-1 list-disc pl-5">
                        <li v-for="p in usage.policies" :key="p.id">
                            <RouterLink :to="`/policies/${p.id}`" class="hover:underline">{{ p.name }}</RouterLink>
                        </li>
                    </ul>
                </div>
                <label class="flex items-start gap-2">
                    <input v-model="confirmed" type="checkbox" class="mt-0.5 size-4 shrink-0 accent-destructive"
                        data-testid="destination-delete-confirm" />
                    <span>{{ t('destinationDelete.confirmDetach', usage.policies.length) }}</span>
                </label>
            </div>

            <AlertDialogFooter>
                <AlertDialogCancel :disabled="deleting">{{ t('common.cancel') }}</AlertDialogCancel>
                <Button variant="destructive" :disabled="loading || deleting || !usage || (inUse && !confirmed)"
                    @click="confirmDelete">
                    {{ deleting ? t('destinations.deleting') : t('common.delete') }}
                </Button>
            </AlertDialogFooter>
        </AlertDialogContent>
    </AlertDialog>
</template>
