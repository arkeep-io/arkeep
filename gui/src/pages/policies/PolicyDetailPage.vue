<script setup lang="ts">
import { ref, computed, onMounted } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useI18n } from 'vue-i18n'
import { useAuthStore } from '@/stores/auth'
import {
    Table,
    TableBody,
    TableCell,
    TableHead,
    TableHeader,
    TableRow,
} from '@/components/ui/table'
import {
    AlertDialog,
    AlertDialogAction,
    AlertDialogCancel,
    AlertDialogContent,
    AlertDialogDescription,
    AlertDialogFooter,
    AlertDialogHeader,
    AlertDialogTitle,
} from '@/components/ui/alert-dialog'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'
import {
    ArrowLeft,
    RefreshCw,
    PencilLine,
    Trash2,
    Play,
    Loader2,
    FolderOpen,
    Container,
    Terminal,
    CalendarClock,
} from '@lucide/vue'
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip'
import RefreshButton from '@/components/shared/RefreshButton.vue'
import { useLiveRefresh, type FetchOptions } from '@/composables/useLiveRefresh'
import { api, apiErrorMessage } from '@/services/api'
import { statusLabel as jobStatusLabel } from '@/lib/jobUtils'
import type { Policy, Job, ApiResponse } from '@/types'
import PolicySheet from '@/components/policies/PolicySheet.vue'
import { scheduleLabel } from '@/lib/cron'

defineOptions({ inheritAttrs: false })

// ---------------------------------------------------------------------------
// Route / Router
// ---------------------------------------------------------------------------

const route = useRoute()
const router = useRouter()
const authStore = useAuthStore()
const { t, locale } = useI18n()
const policyId = route.params.id as string

// ---------------------------------------------------------------------------
// State — policy
// ---------------------------------------------------------------------------

const policy = ref<Policy | null>(null)
const loading = ref(true)
const error = ref<string | null>(null)

// ---------------------------------------------------------------------------
// State — jobs
// ---------------------------------------------------------------------------

interface JobListResponse { items: Job[]; total: number }

const jobs = ref<Job[]>([])
const jobsLoading = ref(true)

// ---------------------------------------------------------------------------
// Edit / Delete / Trigger
// ---------------------------------------------------------------------------

const editSheetOpen = ref(false)
const deleteDialogOpen = ref(false)
const deleteLoading = ref(false)
const triggerLoading = ref(false)

// ---------------------------------------------------------------------------
// Data fetching
// ---------------------------------------------------------------------------

async function fetchPolicy({ quiet = false }: FetchOptions = {}) {
    if (!quiet) {
        loading.value = true
        error.value = null
    }
    try {
        const res = await api<ApiResponse<Policy>>(`/api/v1/policies/${policyId}`)
        policy.value = res.data
        error.value = null
    } catch (e: any) {
        error.value = apiErrorMessage(e, t('policyDetail.loadFailed'))
    } finally {
        if (!quiet) loading.value = false
    }
}

async function fetchJobs({ quiet = false }: FetchOptions = {}) {
    if (!quiet) jobsLoading.value = true
    try {
        const res = await api<ApiResponse<JobListResponse>>(
            `/api/v1/policies/${policyId}/jobs?limit=10&offset=0`
        )
        jobs.value = res.data.items
    } catch {
        // Non-fatal — jobs section stays empty
    } finally {
        if (!quiet) jobsLoading.value = false
    }
}

// refreshAll reloads the policy and its latest jobs.
function refreshAll(options: FetchOptions = {}) {
    return Promise.all([fetchPolicy(options), fetchJobs(options)])
}

// ---------------------------------------------------------------------------
// Actions
// ---------------------------------------------------------------------------

// sourceTypeLabel names a source type as the policy form's type selector does.
function sourceTypeLabel(type: string): string {
    if (type === 'directory') return t('policySheet.directory')
    if (type === 'docker-volume') return t('policySheet.dockerVolume')
    if (type === 'command') return t('policySheet.commandStdin')
    return type
}

async function triggerPolicy() {
    triggerLoading.value = true
    error.value = null
    try {
        await api(`/api/v1/policies/${policyId}/trigger`, { method: 'POST' })
        // Refresh jobs after a short delay to pick up the new pending job
        setTimeout(fetchJobs, 800)
    } catch (e: any) {
        error.value = apiErrorMessage(e, t('policyDetail.triggerFailed'))
    } finally {
        triggerLoading.value = false
    }
}

async function confirmDelete() {
    deleteLoading.value = true
    try {
        await api(`/api/v1/policies/${policyId}`, { method: 'DELETE' })
        router.push('/policies')
    } catch (e: any) {
        error.value = apiErrorMessage(e, t('policyDetail.deleteFailed'))
    } finally {
        deleteLoading.value = false
        deleteDialogOpen.value = false
    }
}

function onSaved() {
    fetchPolicy()
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

/**
 * Parses the sources JSON string into an array of source objects.
 * Returns an empty array on parse failure so the UI degrades gracefully.
 */
const parsedSources = computed(() => {
    if (!policy.value?.sources) return []
    try {
        const raw = typeof policy.value.sources === 'string'
            ? JSON.parse(policy.value.sources)
            : policy.value.sources
        return raw as { type: string; path: string; label?: string }[]
    } catch {
        return []
    }
})

function formatDate(date: string | null | undefined): string {
    if (!date) return '—'
    return new Date(date).toLocaleString(locale.value)
}

function jobStatusVariant(status: string): 'default' | 'secondary' | 'outline' | 'destructive' {
    switch (status) {
        case 'succeeded': return 'default'
        case 'running': return 'outline'
        case 'failed': return 'destructive'
        default: return 'secondary'
    }
}

// ---------------------------------------------------------------------------
// Lifecycle
// ---------------------------------------------------------------------------

onMounted(() => Promise.all([fetchPolicy(), fetchJobs()]))

// Refresh the recent jobs in place when a job is created or changes on the
// server.
useLiveRefresh('jobs', fetchJobs)

// Refresh the policy in place when it changes on the server (an edit, its
// last and next run).
useLiveRefresh((c) => c.type === 'policies' && (c.id === policyId || c.id === ''), fetchPolicy)
</script>

<template>
    <div class="flex flex-col gap-6 p-6">

        <!-- ── Header ─────────────────────────────────────────────────────── -->
        <div class="flex items-start justify-between gap-4">
            <div class="flex items-center gap-3">
                <Button variant="ghost" size="icon" :aria-label="t('policyDetail.backToPolicies')" @click="router.push('/policies')">
                    <ArrowLeft class="w-4 h-4" />
                </Button>
                <div>
                    <div v-if="loading" class="flex flex-col gap-1.5">
                        <Skeleton class="w-48 h-6" />
                        <Skeleton class="w-32 h-4" />
                    </div>
                    <template v-else-if="policy">
                        <div class="flex items-center gap-2.5">
                            <h1 class="text-2xl font-semibold tracking-tight">{{ policy.name }}</h1>
                            <Badge :variant="policy.enabled ? 'default' : 'secondary'">
                                {{ policy.enabled ? t('common.enabled') : t('common.disabled') }}
                            </Badge>
                        </div>
                        <p class="mt-0.5 text-sm text-muted-foreground">
                            <i18n-t keypath="policyDetail.agent" scope="global">
                                <template #name><span class="font-medium text-foreground">{{ policy.agent_name || '—' }}</span></template>
                            </i18n-t>
                        </p>
                    </template>
                </div>
            </div>

            <!-- Actions -->
            <div v-if="!loading && policy" class="flex items-center gap-2">
                <RefreshButton live :loading="loading" :refresh="refreshAll" />
                <!-- The span receives hover while the disabled button has pointer-events: none -->
                <Tooltip v-if="authStore.isAdmin" :disabled="policy.enabled">
                    <TooltipTrigger as-child>
                        <span :tabindex="policy.enabled ? undefined : 0">
                            <Button variant="outline" size="sm" :disabled="!policy.enabled || triggerLoading"
                                @click="triggerPolicy">
                                <Loader2 v-if="triggerLoading" class="w-4 h-4 mr-1.5 animate-spin" />
                                <Play v-else class="w-4 h-4 mr-1.5" />
                                {{ t('policies.runNow') }}
                            </Button>
                        </span>
                    </TooltipTrigger>
                    <TooltipContent>{{ t('policies.enableToRun') }}</TooltipContent>
                </Tooltip>
                <Button v-if="authStore.isAdmin" variant="outline" size="sm" @click="editSheetOpen = true">
                    <PencilLine class="w-4 h-4 mr-1.5" />
                    {{ t('common.edit') }}
                </Button>
                <Button v-if="authStore.isAdmin" variant="outline" size="sm"
                    class="text-destructive hover:text-destructive border-destructive/30 hover:bg-destructive/5"
                    @click="deleteDialogOpen = true">
                    <Trash2 class="w-4 h-4 mr-1.5" />
                    {{ t('common.delete') }}
                </Button>
            </div>
        </div>

        <!-- Error banner -->
        <Alert v-if="error" variant="destructive">
            <AlertDescription>{{ error }}</AlertDescription>
        </Alert>

        <!-- ── Info cards ──────────────────────────────────────────────────── -->
        <div v-if="loading" class="grid grid-cols-2 gap-4 sm:grid-cols-4">
            <div v-for="n in 4" :key="n" class="p-4 border rounded-md">
                <Skeleton class="w-16 h-3 mb-2" />
                <Skeleton class="w-24 h-4" />
            </div>
        </div>
        <div v-else-if="policy" class="grid grid-cols-2 gap-4 sm:grid-cols-4">
            <div class="p-4 border rounded-md">
                <p class="text-xs text-muted-foreground uppercase tracking-wide mb-1">{{ t('policyDetail.schedule') }}</p>
                <p class="text-sm font-mono font-medium" :title="policy.schedule">{{ scheduleLabel(policy.schedule) }}</p>
            </div>
            <div class="p-4 border rounded-md">
                <p class="text-xs text-muted-foreground uppercase tracking-wide mb-1">{{ t('policyDetail.lastRun') }}</p>
                <p class="text-sm font-medium">{{ formatDate(policy.last_run_at) }}</p>
            </div>
            <div class="p-4 border rounded-md">
                <p class="text-xs text-muted-foreground uppercase tracking-wide mb-1">{{ t('policyDetail.nextRun') }}</p>
                <p class="text-sm font-medium">{{ formatDate(policy.next_run_at) }}</p>
            </div>
            <div class="p-4 border rounded-md">
                <p class="text-xs text-muted-foreground uppercase tracking-wide mb-1">{{ t('policyDetail.created') }}</p>
                <p class="text-sm font-medium">{{ formatDate(policy.created_at) }}</p>
            </div>
        </div>

        <!-- ── Sources + Retention + Destinations ─────────────────────────── -->
        <div v-if="!loading && policy" class="grid grid-cols-1 gap-4 sm:grid-cols-2">

            <!-- Sources -->
            <div class="border rounded-md p-4 flex flex-col gap-3">
                <h2 class="text-sm font-semibold">{{ t('policyDetail.sources') }}</h2>
                <div v-if="parsedSources.length === 0" class="text-sm text-muted-foreground">{{ t('policyDetail.noSources') }}
                </div>
                <div v-else class="flex flex-col gap-2">
                    <div v-for="(src, idx) in parsedSources" :key="idx"
                        class="flex items-start gap-2.5 rounded-md bg-muted/50 px-3 py-2">
                        <Container v-if="src.type === 'docker-volume'"
                            class="w-4 h-4 mt-0.5 shrink-0 text-muted-foreground" />
                        <Terminal v-else-if="src.type === 'command'"
                            class="w-4 h-4 mt-0.5 shrink-0 text-muted-foreground" />
                        <FolderOpen v-else class="w-4 h-4 mt-0.5 shrink-0 text-muted-foreground" />
                        <div class="min-w-0">
                            <!-- The server sends a command source's command to admins only. -->
                            <p v-if="src.type === 'command' && !src.path" class="text-sm italic text-muted-foreground"
                                data-testid="command-hidden">{{ t('policyDetail.commandHidden') }}</p>
                            <p v-else class="text-sm font-mono truncate">{{ src.path }}</p>
                            <p v-if="src.label" class="text-xs text-muted-foreground">{{ src.label }}</p>
                            <p v-else class="text-xs text-muted-foreground">{{ sourceTypeLabel(src.type) }}</p>
                        </div>
                    </div>
                </div>
            </div>

            <!-- Destinations — retention moved to the destination itself
                 (issue #130): a Destination now has one retention
                 configuration, shared by every policy that writes to it, on
                 its own independent schedule. See the destination's own
                 detail page for its retention config and history. -->
            <div class="border rounded-md p-4 flex flex-col gap-3">
                <h2 class="text-sm font-semibold">{{ t('policyDetail.destinations') }}</h2>
                <div v-if="!policy.destinations || policy.destinations.length === 0"
                    class="text-sm text-muted-foreground">{{ t('policyDetail.noDestinations') }}</div>
                <div v-else class="flex flex-col gap-1.5">
                    <div v-for="dest in policy.destinations" :key="dest.destination_id"
                        class="flex items-center gap-2 rounded-md bg-muted/50 px-3 py-1.5">
                        <span class="text-xs font-mono text-muted-foreground w-5 shrink-0">
                            {{ dest.priority }}.
                        </span>
                        <span class="text-sm flex-1 truncate">
                            {{ dest.destination_name || dest.destination_id }}
                        </span>
                    </div>
                </div>
            </div>
        </div>

        <!-- Skeletons for sources/retention while loading -->
        <div v-else-if="loading" class="grid grid-cols-1 gap-4 sm:grid-cols-2">
            <div v-for="n in 2" :key="n" class="border rounded-md p-4 flex flex-col gap-3">
                <Skeleton class="w-24 h-4" />
                <Skeleton class="w-full h-8" />
                <Skeleton class="w-full h-8" />
            </div>
        </div>

        <!-- ── Recent Jobs ─────────────────────────────────────────────────── -->
        <div class="flex flex-col gap-3">
            <div class="flex items-center justify-between">
                <h2 class="text-sm font-semibold">{{ t('policyDetail.recentJobs') }}</h2>
                <Button variant="ghost" size="icon" class="w-7 h-7" :disabled="jobsLoading" @click="fetchJobs">
                    <RefreshCw class="w-3.5 h-3.5" :class="{ 'animate-spin': jobsLoading }" />
                </Button>
            </div>

            <div class="border rounded-md">
                <Table>
                    <TableHeader>
                        <TableRow>
                            <TableHead>{{ t('policyDetail.colStatus') }}</TableHead>
                            <TableHead>{{ t('policyDetail.colStarted') }}</TableHead>
                            <TableHead>{{ t('policyDetail.colFinished') }}</TableHead>
                        </TableRow>
                    </TableHeader>
                    <TableBody>
                        <!-- Loading -->
                        <template v-if="jobsLoading">
                            <TableRow v-for="n in 3" :key="n">
                                <TableCell v-for="col in 4" :key="col">
                                    <Skeleton class="w-full h-4" />
                                </TableCell>
                            </TableRow>
                        </template>

                        <!-- Empty -->
                        <template v-else-if="jobs.length === 0">
                            <TableRow>
                                <TableCell colspan="4">
                                    <div class="flex flex-col items-center justify-center gap-3 py-12 text-center">
                                        <div class="p-3 rounded-full bg-muted">
                                            <CalendarClock class="w-6 h-6 text-muted-foreground" />
                                        </div>
                                        <div>
                                            <p class="font-medium text-sm">{{ t('policyDetail.noJobs') }}</p>
                                            <p class="mt-1 text-xs text-muted-foreground">
                                                {{ t('policyDetail.noJobsDetail') }}
                                            </p>
                                        </div>
                                    </div>
                                </TableCell>
                            </TableRow>
                        </template>

                        <!-- Rows -->
                        <template v-else>
                            <TableRow v-for="job in jobs" :key="job.id" class="cursor-pointer"
                                @click="router.push(`/jobs/${job.id}`)">
                                <TableCell>
                                    <Badge :variant="jobStatusVariant(job.status)">
                                        {{ jobStatusLabel(job.status) }}
                                    </Badge>
                                </TableCell>
                                <TableCell class="text-sm text-muted-foreground">
                                    {{ formatDate(job.started_at) }}
                                </TableCell>
                                <TableCell class="text-sm text-muted-foreground">
                                    {{ formatDate(job.ended_at) }}
                                </TableCell>
                            </TableRow>
                        </template>
                    </TableBody>
                </Table>
                <div class="flex justify-end px-4 py-2 border-t">
                    <RouterLink
                        :to="{ name: 'jobs', query: { policy_id: policyId } }"
                        class="text-sm text-muted-foreground hover:text-foreground transition-colors"
                    >
                        {{ t('policyDetail.viewAllJobs') }}
                    </RouterLink>
                </div>
            </div>
        </div>

    </div>

    <!-- Edit sheet -->
    <PolicySheet v-if="policy" :policy="policy" :open="editSheetOpen" @update:open="editSheetOpen = $event"
        @saved="onSaved" />

    <!-- Delete dialog -->
    <AlertDialog :open="deleteDialogOpen" @update:open="deleteDialogOpen = $event">
        <AlertDialogContent>
            <AlertDialogHeader>
                <AlertDialogTitle>{{ t('policies.deleteTitle') }}</AlertDialogTitle>
                <AlertDialogDescription>
                    <span v-if="policy">
                        {{ t('policies.deleteBody', { name: policy.name }) }}
                    </span>
                </AlertDialogDescription>
            </AlertDialogHeader>
            <AlertDialogFooter>
                <AlertDialogCancel :disabled="deleteLoading">{{ t('common.cancel') }}</AlertDialogCancel>
                <AlertDialogAction class="bg-destructive text-destructive-foreground hover:bg-destructive/90"
                    :disabled="deleteLoading" @click="confirmDelete">
                    {{ deleteLoading ? t('policies.deleting') : t('common.delete') }}
                </AlertDialogAction>
            </AlertDialogFooter>
        </AlertDialogContent>
    </AlertDialog>
</template>