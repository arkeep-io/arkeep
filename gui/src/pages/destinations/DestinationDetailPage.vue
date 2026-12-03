<script setup lang="ts">
import { ref, onMounted } from 'vue'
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
    CalendarClock,
    AlertTriangle,
    RefreshCcw,
    ShieldCheck,
    DatabaseBackup,
} from '@lucide/vue'
import RefreshButton from '@/components/shared/RefreshButton.vue'
import { useLiveRefresh, type FetchOptions } from '@/composables/useLiveRefresh'
import { api, apiErrorMessage } from '@/services/api'
import type { Destination, Job, ApiResponse, SyncDestinationResponse } from '@/types'
import { statusVariant, statusClass, statusLabel, jobTypeLabel, formatDate, formatBytes, formatDuration } from '@/lib/jobUtils'
import { checkParamsLabel } from '@/lib/check'
import { summariseSync } from '@/lib/syncSummary'
import { lockExplanation, lockLabel } from '@/lib/destinationLocks'
import { scheduleLabel } from '@/lib/cron'
import DestinationSheet from '@/components/destinations/DestinationSheet.vue'
import DestinationRepairSection from '@/components/destinations/DestinationRepairSection.vue'
import EnabledBadge from '@/components/shared/EnabledBadge.vue'
import MaintenanceBadge from '@/components/destinations/MaintenanceBadge.vue'
import DestinationRetentionScopeSection from '@/components/destinations/DestinationRetentionScopeSection.vue'
import { describeScope } from '@/lib/retentionScope'

defineOptions({ inheritAttrs: false })

// ---------------------------------------------------------------------------
// Route / Router
// ---------------------------------------------------------------------------

const route = useRoute()
const router = useRouter()
const authStore = useAuthStore()
const { t, te } = useI18n()
const destinationId = route.params.id as string

// ---------------------------------------------------------------------------
// State — destination
// ---------------------------------------------------------------------------

const destination = ref<Destination | null>(null)
const loading = ref(true)
const error = ref<string | null>(null)

// ---------------------------------------------------------------------------
// State — jobs (retention runs + backups touching this destination)
// ---------------------------------------------------------------------------

interface JobListResponse { items: Job[]; total: number }

const jobs = ref<Job[]>([])
// checkJobs: the latest integrity checks of this destination, newest first.
const checkJobs = ref<Job[]>([])
const jobsLoading = ref(true)

// ---------------------------------------------------------------------------
// Edit / Delete / Trigger
// ---------------------------------------------------------------------------

const editSheetOpen = ref(false)
const deleteDialogOpen = ref(false)
const deleteLoading = ref(false)
const triggerLoading = ref(false)
const checkLoading = ref(false)
const syncLoading = ref(false)
const syncMessage = ref<string | null>(null)
const resetRepoDialogOpen = ref(false)
const resetRepoLoading = ref(false)

// ---------------------------------------------------------------------------
// Data fetching
// ---------------------------------------------------------------------------

async function fetchDestination({ quiet = false }: FetchOptions = {}) {
    if (!quiet) {
        loading.value = true
        error.value = null
    }
    try {
        const res = await api<ApiResponse<Destination>>(`/api/v1/destinations/${destinationId}`)
        destination.value = res.data
        error.value = null
    } catch (e: any) {
        error.value = apiErrorMessage(e, t('destinationDetail.loadFailed'))
    } finally {
        if (!quiet) loading.value = false
    }
}

// refreshDestination reloads the destination without the loading state, so
// the sections stay mounted: the repair section keeps following its job.
async function refreshDestination() {
    try {
        const res = await api<ApiResponse<Destination>>(`/api/v1/destinations/${destinationId}`)
        destination.value = res.data
    } catch (e: any) {
        error.value = apiErrorMessage(e, t('destinationDetail.loadFailed'))
    }
}

function onRepairChanged() {
    refreshDestination()
    fetchJobs()
}

// CHECK_HISTORY_SIZE is how many recent checks the integrity check section lists.
const CHECK_HISTORY_SIZE = 5

async function fetchJobs({ quiet = false }: FetchOptions = {}) {
    if (!quiet) jobsLoading.value = true
    try {
        const [res, checks] = await Promise.all([
            api<ApiResponse<JobListResponse>>(`/api/v1/jobs?destination_id=${destinationId}&limit=10&offset=0`),
            api<ApiResponse<JobListResponse>>(`/api/v1/jobs?destination_id=${destinationId}&type=check&limit=${CHECK_HISTORY_SIZE}&offset=0`),
        ])
        jobs.value = res.data.items
        checkJobs.value = checks.data.items
    } catch {
        // Non-fatal — jobs section stays empty
    } finally {
        if (!quiet) jobsLoading.value = false
    }
}

// refreshAll reloads the destination and its latest jobs.
function refreshAll(options: FetchOptions = {}) {
    return Promise.all([fetchDestination(options), fetchJobs(options)])
}

// ---------------------------------------------------------------------------
// Actions
// ---------------------------------------------------------------------------

async function triggerRetention() {
    triggerLoading.value = true
    error.value = null
    try {
        await api(`/api/v1/destinations/${destinationId}/trigger-retention`, { method: 'POST' })
        setTimeout(fetchJobs, 800)
    } catch (e: any) {
        error.value = apiErrorMessage(e, t('destinationDetail.triggerRetentionFailed'))
    } finally {
        triggerLoading.value = false
    }
}

// triggerCheck runs the destination's integrity check now (issue #307). Works
// even when scheduled checks are off: it only needs the maintenance agent.
async function triggerCheck() {
    checkLoading.value = true
    error.value = null
    try {
        await api(`/api/v1/destinations/${destinationId}/trigger-check`, { method: 'POST' })
        setTimeout(fetchJobs, 800)
    } catch (e: any) {
        error.value = apiErrorMessage(e, t('destinationDetail.triggerCheckFailed'))
    } finally {
        checkLoading.value = false
    }
}

// syncSnapshots re-reads the repository so snapshots pruned or added outside
// Arkeep are reflected in the snapshot list (issue #288).
async function syncSnapshots() {
    syncLoading.value = true
    error.value = null
    syncMessage.value = null
    try {
        const res = await api<ApiResponse<SyncDestinationResponse>>(
            `/api/v1/destinations/${destinationId}/sync`, { method: 'POST' })
        syncMessage.value = summariseSync([res.data])
        setTimeout(() => { syncMessage.value = null }, 6000)
        fetchDestination()
    } catch (e: any) {
        error.value = apiErrorMessage(e, t('destinationDetail.syncFailed'))
    } finally {
        syncLoading.value = false
    }
}

// confirmResetRepository forgets that the repository existed, so the next
// backup creates a new one: for storage replaced on purpose. Until then a
// missing repository fails backups instead of being recreated empty.
async function confirmResetRepository() {
    resetRepoLoading.value = true
    error.value = null
    try {
        const res = await api<ApiResponse<Destination>>(
            `/api/v1/destinations/${destinationId}/reset-repository`, { method: 'POST' })
        destination.value = res.data
    } catch (e: any) {
        error.value = apiErrorMessage(e, t('destinationDetail.resetFailed'))
    } finally {
        resetRepoLoading.value = false
        resetRepoDialogOpen.value = false
    }
}

async function confirmDelete() {
    deleteLoading.value = true
    try {
        await api(`/api/v1/destinations/${destinationId}`, { method: 'DELETE' })
        router.push('/destinations')
    } catch (e: any) {
        error.value = apiErrorMessage(e, t('destinationDetail.deleteFailed'))
    } finally {
        deleteLoading.value = false
        deleteDialogOpen.value = false
    }
}

function onSaved() {
    fetchDestination()
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

function typeLabel(type: string): string {
    const key = `destinations.type.${type}`
    return te(key) ? t(key) : type
}

// DeleteRights says who can delete from a destination's repository (ADR 0031):
// nobody (append-only), only the maintenance agent (maintenance credentials),
// every backup host (s3 and rest with one credential set), or whatever the
// storage itself allows (local, sftp) or each agent's rclone.conf (rclone).
type DeleteRights = 'none' | 'maintenance' | 'shared' | 'storage' | 'rclone'

function deleteRights(d: Destination): DeleteRights {
    if (d.append_only) return 'none'
    if (d.type === 'rclone') return 'rclone'
    if (d.type !== 's3' && d.type !== 'rest') return 'storage'
    return d.has_maintenance_credentials ? 'maintenance' : 'shared'
}

function checkModeLabel(d: Destination): string {
    switch (d.check_mode) {
        case 'structure': return t('destinationDetail.checkStructure')
        case 'full': return t('destinationDetail.checkFull')
        case 'rolling': return t('destinationDetail.checkRolling', { parts: d.check_rolling_parts, next: d.check_rolling_next })
        default: return t('destinationDetail.checkSubset', { percent: d.check_subset_percent })
    }
}

// ---------------------------------------------------------------------------
// Lifecycle
// ---------------------------------------------------------------------------

onMounted(() => Promise.all([fetchDestination(), fetchJobs()]))

// Refresh the recent jobs in place when a job is created or changes on the
// server.
useLiveRefresh('jobs', fetchJobs)

// Refresh the destination in place when it changes on the server, or a job
// does: the jobs holding it (locks) are released by the job's own writes.
useLiveRefresh((c) => c.type === 'jobs' || (c.type === 'destinations' && (c.id === destinationId || c.id === '')), fetchDestination)
</script>

<template>
    <div class="flex flex-col gap-6 p-6">

        <!-- ── Header ─────────────────────────────────────────────────────── -->
        <div class="flex items-start justify-between gap-4">
            <div class="flex items-center gap-3">
                <Button variant="ghost" size="icon" :aria-label="t('destinationDetail.backToDestinations')" @click="router.push('/destinations')">
                    <ArrowLeft class="w-4 h-4" />
                </Button>
                <div>
                    <div v-if="loading" class="flex flex-col gap-1.5">
                        <Skeleton class="w-48 h-6" />
                        <Skeleton class="w-32 h-4" />
                    </div>
                    <template v-else-if="destination">
                        <div class="flex items-center gap-2.5 flex-wrap">
                            <h1 class="text-2xl font-semibold tracking-tight">{{ destination.name }}</h1>
                            <EnabledBadge :enabled="destination.enabled" />
<Badge v-if="destination.append_only" variant="outline">{{ t('destinations.appendOnly') }}</Badge>
                            <MaintenanceBadge v-if="destination.maintenance" :maintenance="destination.maintenance" />
                            <Badge v-if="destination.locks.length" variant="outline">{{ lockLabel(destination.locks) }}</Badge>
                            <Badge v-if="destination.retention_needs_review" variant="destructive">
                                {{ t('destinations.retentionNeedsReview') }}
                            </Badge>
                        </div>
                        <p class="mt-0.5 text-sm text-muted-foreground">
                            <i18n-t keypath="destinationDetail.type" scope="global">
                                <template #type><span class="font-medium text-foreground uppercase">{{ typeLabel(destination.type) }}</span></template>
                            </i18n-t>
                            <span v-if="destination.policy_count > 0">
                                · {{ t('destinationDetail.usedBy', destination.policy_count, { named: { n: destination.policy_count } }) }}
                            </span>
                            <span v-if="destination.locks.length">
                                · {{ t('destinationDetail.inUseSince', { since: formatDate(destination.locks[0].since) }) }}
                                <template v-for="(lock, i) in destination.locks" :key="lock.job_id">
                                    <template v-if="i > 0">{{ t('common.listSeparator') }}</template>
                                    <RouterLink :to="{ name: 'job-detail', params: { id: lock.job_id } }"
                                        class="underline underline-offset-4 hover:text-foreground">
                                        {{ destination.locks.length === 1 ? t('destinationDetail.thisJob') : t('destinationDetail.jobNumber', { n: i + 1 }) }}
                                    </RouterLink>
                                </template>
                                — {{ lockExplanation(destination.locks) }}
                            </span>
                        </p>
                    </template>
                </div>
            </div>

            <!-- Actions -->
            <div v-if="!loading && destination" class="flex items-center gap-2">
                <RefreshButton live :loading="loading" :refresh="refreshAll" />
                <Button v-if="authStore.isAdmin && destination.retention_enabled && !destination.append_only"
                    variant="outline" size="sm" :disabled="triggerLoading" @click="triggerRetention">
                    <Loader2 v-if="triggerLoading" class="w-4 h-4 mr-1.5 animate-spin" />
                    <Play v-else class="w-4 h-4 mr-1.5" />
                    {{ t('destinationDetail.runRetentionNow') }}
                </Button>
                <Button v-if="authStore.isAdmin && destination.retention_agent_id"
                    variant="outline" size="sm" :disabled="checkLoading" @click="triggerCheck">
                    <Loader2 v-if="checkLoading" class="w-4 h-4 mr-1.5 animate-spin" />
                    <ShieldCheck v-else class="w-4 h-4 mr-1.5" />
                    {{ t('destinationDetail.runCheckNow') }}
                </Button>
                <Button v-if="authStore.isAdmin" variant="outline" size="sm" :disabled="syncLoading"
                    @click="syncSnapshots">
                    <Loader2 v-if="syncLoading" class="w-4 h-4 mr-1.5 animate-spin" />
                    <RefreshCcw v-else class="w-4 h-4 mr-1.5" />
                    {{ t('destinationDetail.syncSnapshots') }}
                </Button>
                <Button v-if="authStore.isAdmin && destination.repo_initialized_at" variant="outline" size="sm"
                    data-testid="reset-repository" @click="resetRepoDialogOpen = true">
                    <DatabaseBackup class="w-4 h-4 mr-1.5" />
                    {{ t('destinationDetail.newRepository') }}
                </Button>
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
        <Alert v-if="syncMessage" class="border-emerald-500/30 bg-emerald-500/5 text-emerald-600 dark:text-emerald-400">
            <AlertDescription>{{ syncMessage }}</AlertDescription>
        </Alert>

        <!-- ── Info cards ──────────────────────────────────────────────────── -->
        <div v-if="loading" class="grid grid-cols-2 gap-4 sm:grid-cols-3">
            <div v-for="n in 3" :key="n" class="p-4 border rounded-md">
                <Skeleton class="w-16 h-3 mb-2" />
                <Skeleton class="w-24 h-4" />
            </div>
        </div>
        <div v-else-if="destination" class="grid grid-cols-2 gap-4 sm:grid-cols-3">
            <div class="p-4 border rounded-md">
                <p class="text-xs text-muted-foreground uppercase tracking-wide mb-1">{{ t('destinationDetail.repoSize') }}</p>
                <p class="text-sm font-medium">{{ formatBytes(destination.repo_size_bytes) }}</p>
            </div>
            <div class="p-4 border rounded-md">
                <p class="text-xs text-muted-foreground uppercase tracking-wide mb-1">{{ t('destinationDetail.retentionSchedule') }}</p>
                <p class="text-sm font-mono font-medium" :title="destination.retention_schedule">
                    {{ destination.append_only || !destination.retention_enabled ? '—' : (scheduleLabel(destination.retention_schedule) || t('destinationDetail.notScheduled')) }}
                </p>
            </div>
            <div class="p-4 border rounded-md">
                <p class="text-xs text-muted-foreground uppercase tracking-wide mb-1">{{ t('destinationDetail.created') }}</p>
                <p class="text-sm font-medium">{{ formatDate(destination.created_at) }}</p>
            </div>
        </div>

        <!-- ── Retention ───────────────────────────────────────────────────── -->
        <div v-if="!loading && destination" class="border rounded-md p-4 flex flex-col gap-3">
            <h2 class="text-sm font-semibold">{{ t('destinationDetail.retention') }}</h2>

            <Alert v-if="destination.append_only">
                <AlertDescription class="text-sm text-muted-foreground">
                    {{ t('destinationDetail.appendOnlyWarning') }}
                </AlertDescription>
            </Alert>

            <template v-else-if="destination.retention_needs_review">
                <Alert variant="destructive">
                    <AlertTriangle class="h-4 w-4" />
                    <AlertDescription class="text-xs">
                        {{ t('destinationDetail.needsReviewWarning') }}
                    </AlertDescription>
                </Alert>
                <Button v-if="authStore.isAdmin" variant="outline" size="sm" class="self-start" @click="editSheetOpen = true">
                    <PencilLine class="w-4 h-4 mr-1.5" />
                    {{ t('destinationDetail.configureRetention') }}
                </Button>
            </template>

            <template v-else-if="!destination.retention_enabled">
                <p class="text-sm text-muted-foreground">{{ t('destinationDetail.retentionNotConfigured') }}</p>
            </template>

            <template v-else>
                <div class="grid grid-cols-2 gap-x-4 gap-y-2 sm:grid-cols-3">
                    <div class="flex items-center justify-between">
                        <span class="text-xs text-muted-foreground">{{ t('destinationDetail.retentionLast') }}</span>
                        <span class="text-sm font-mono font-medium">{{ destination.retention_last }}</span>
                    </div>
                    <div class="flex items-center justify-between">
                        <span class="text-xs text-muted-foreground">{{ t('destinationDetail.retentionHourly') }}</span>
                        <span class="text-sm font-mono font-medium">{{ destination.retention_hourly }}</span>
                    </div>
                    <div class="flex items-center justify-between">
                        <span class="text-xs text-muted-foreground">{{ t('destinationDetail.retentionDaily') }}</span>
                        <span class="text-sm font-mono font-medium">{{ destination.retention_daily }}</span>
                    </div>
                    <div class="flex items-center justify-between">
                        <span class="text-xs text-muted-foreground">{{ t('destinationDetail.retentionWeekly') }}</span>
                        <span class="text-sm font-mono font-medium">{{ destination.retention_weekly }}</span>
                    </div>
                    <div class="flex items-center justify-between">
                        <span class="text-xs text-muted-foreground">{{ t('destinationDetail.retentionMonthly') }}</span>
                        <span class="text-sm font-mono font-medium">{{ destination.retention_monthly }}</span>
                    </div>
                    <div class="flex items-center justify-between">
                        <span class="text-xs text-muted-foreground">{{ t('destinationDetail.retentionYearly') }}</span>
                        <span class="text-sm font-mono font-medium">{{ destination.retention_yearly }}</span>
                    </div>
                </div>
                <p class="text-xs text-muted-foreground">
                    <i18n-t keypath="destinationDetail.agent" scope="global">
                        <template #name><span class="font-medium text-foreground">{{ destination.retention_agent_name || '—' }}</span></template>
                    </i18n-t>
                </p>
                <p class="text-xs text-muted-foreground" data-testid="retention-scope-line">{{ describeScope(destination) }}</p>
            </template>
        </div>
        <div v-else-if="loading" class="border rounded-md p-4 flex flex-col gap-3">
            <Skeleton class="w-24 h-4" />
            <Skeleton class="w-full h-8" />
        </div>

        <!-- ── Retention scope (issue #559) ────────────────────────────────── -->
        <DestinationRetentionScopeSection
            v-if="!loading && destination && authStore.isAdmin && destination.retention_enabled && !destination.append_only && !destination.retention_needs_review"
            :destination="destination" @changed="onRepairChanged" />

        <!-- ── Delete rights (ADR 0031) ─────────────────────────────────────
             Which hosts receive credentials that can delete this repository. -->
        <div v-if="!loading && destination" data-testid="delete-rights" class="border rounded-md p-4 flex flex-col gap-3">
            <h2 class="text-sm font-semibold">{{ t('destinationDetail.deleteRights') }}</h2>
            <p v-if="deleteRights(destination) === 'none'" class="text-sm text-muted-foreground">
                {{ t('destinationDetail.deleteRightsNone') }}
            </p>
            <p v-else-if="deleteRights(destination) === 'maintenance'" class="text-sm text-muted-foreground">
                <i18n-t v-if="destination.retention_agent_name" keypath="destinationDetail.deleteRightsMaintenance" scope="global">
                    <template #name><span class="font-medium text-foreground">{{ destination.retention_agent_name }}</span></template>
                </i18n-t>
                <template v-else>{{ t('destinationDetail.deleteRightsMaintenanceNoAgent') }}</template>
            </p>
            <Alert v-else-if="deleteRights(destination) === 'shared'" data-testid="delete-rights-shared"
                class="border-amber-200 bg-amber-50 dark:border-amber-800 dark:bg-amber-950/30">
                <AlertTriangle class="h-4 w-4 text-amber-600 dark:text-amber-400" />
                <AlertDescription class="text-amber-800 dark:text-amber-300 text-xs">
                    {{ t('destinationDetail.deleteRightsShared') }}
                </AlertDescription>
            </Alert>
            <p v-else-if="deleteRights(destination) === 'rclone'" class="text-sm text-muted-foreground">
                {{ t('destinationDetail.deleteRightsRclone') }}
            </p>
            <p v-else class="text-sm text-muted-foreground">
                {{ t('destinationDetail.deleteRightsStorage') }}
            </p>
        </div>

        <!-- ── Integrity check (issue #307) ────────────────────────────────── -->
        <div v-if="!loading && destination" class="border rounded-md p-4 flex flex-col gap-3">
            <h2 class="text-sm font-semibold">{{ t('destinationDetail.integrityCheck') }}</h2>

            <p v-if="!destination.check_enabled" class="text-sm text-muted-foreground">
                {{ t('destinationDetail.checksDisabled') }}
            </p>
            <div v-else class="grid grid-cols-1 gap-x-4 gap-y-2 sm:grid-cols-2">
                <div class="flex items-center justify-between">
                    <span class="text-xs text-muted-foreground">{{ t('destinationDetail.depth') }}</span>
                    <span class="text-sm font-medium">{{ checkModeLabel(destination) }}</span>
                </div>
                <div class="flex items-center justify-between">
                    <span class="text-xs text-muted-foreground">{{ t('destinationDetail.schedule') }}</span>
                    <span class="text-sm font-mono font-medium" :title="destination.check_schedule">{{ scheduleLabel(destination.check_schedule) || t('destinationDetail.notScheduled') }}</span>
                </div>
            </div>

            <div class="flex items-center gap-2 text-sm">
                <span class="text-xs text-muted-foreground">{{ t('destinationDetail.lastCheck') }}</span>
                <template v-if="destination.last_check_status">
                    <Badge :variant="destination.last_check_status === 'succeeded' ? 'outline' : 'destructive'"
                        :class="destination.last_check_status === 'succeeded' ? 'border-emerald-500/40 text-emerald-600 dark:text-emerald-400' : ''">
                        {{ destination.last_check_status === 'succeeded' ? t('destinationDetail.passed') : t('destinationDetail.failed') }}
                    </Badge>
                    <span class="text-muted-foreground">{{ formatDate(destination.last_check_at) }}</span>
                    <RouterLink v-if="destination.last_check_job_id"
                        :to="{ name: 'job-detail', params: { id: destination.last_check_job_id } }"
                        class="text-xs underline underline-offset-4 text-muted-foreground hover:text-foreground">
                        {{ t('destinationDetail.viewJob') }}
                    </RouterLink>
                </template>
                <span v-else class="text-muted-foreground">{{ t('destinationDetail.neverRun') }}</span>
            </div>

            <!-- When all pack data was last read without error: a full check or a
                 completed rolling cycle. -->
            <div v-if="destination.check_mode === 'rolling' || destination.last_full_coverage_at"
                class="flex items-center gap-2 text-sm" data-testid="full-coverage">
                <span class="text-xs text-muted-foreground">{{ t('destinationDetail.fullCoverage') }}</span>
                <span :class="destination.last_full_coverage_at ? '' : 'text-muted-foreground'">
                    {{ destination.last_full_coverage_at ? formatDate(destination.last_full_coverage_at) : t('destinationDetail.fullCoverageNever') }}
                </span>
            </div>

            <div v-if="checkJobs.length" class="flex flex-col gap-1.5" data-testid="check-history">
                <span class="text-xs text-muted-foreground">{{ t('destinationDetail.checkHistory') }}</span>
                <ul class="flex flex-col gap-1.5 text-sm">
                    <li v-for="job in checkJobs" :key="job.id" class="flex flex-wrap items-center gap-x-3 gap-y-1">
                        <Badge :variant="statusVariant(job.status)" :class="statusClass(job.status)" :title="job.error || undefined">
                            {{ statusLabel(job.status) }}
                        </Badge>
                        <span class="text-muted-foreground">{{ formatDate(job.started_at || job.created_at) }}</span>
                        <span class="text-xs text-muted-foreground">{{ formatDuration(job.started_at, job.ended_at) }}</span>
                        <span v-if="checkParamsLabel(job)" class="text-xs text-muted-foreground">{{ checkParamsLabel(job) }}</span>
                        <RouterLink :to="{ name: 'job-detail', params: { id: job.id } }"
                            class="text-xs underline underline-offset-4 text-muted-foreground hover:text-foreground">
                            {{ t('destinationDetail.viewJob') }}
                        </RouterLink>
                    </li>
                </ul>
            </div>

            <p v-if="destination.check_enabled && !destination.retention_agent_id" class="text-xs text-destructive">
                {{ t('destinationDetail.noMaintenanceAgent') }}
            </p>
        </div>

        <!-- ── Maintenance & repair (ADR 0026) ─────────────────────────────── -->
        <DestinationRepairSection v-if="!loading && destination && authStore.isAdmin"
            :destination="destination" @changed="onRepairChanged" />

        <!-- ── Recent Jobs (backups + retention runs) ─────────────────────── -->
        <div class="flex flex-col gap-3">
            <div class="flex items-center justify-between">
                <h2 class="text-sm font-semibold">{{ t('destinationDetail.recentJobs') }}</h2>
                <Button variant="ghost" size="icon" class="w-7 h-7" :disabled="jobsLoading" @click="fetchJobs">
                    <RefreshCw class="w-3.5 h-3.5" :class="{ 'animate-spin': jobsLoading }" />
                </Button>
            </div>

            <div class="border rounded-md">
                <Table>
                    <TableHeader>
                        <TableRow>
                            <TableHead>{{ t('destinationDetail.colType') }}</TableHead>
                            <TableHead>{{ t('destinationDetail.colStatus') }}</TableHead>
                            <TableHead>{{ t('destinationDetail.colStarted') }}</TableHead>
                            <TableHead>{{ t('destinationDetail.colFinished') }}</TableHead>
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
                                            <p class="font-medium text-sm">{{ t('destinationDetail.noJobs') }}</p>
                                            <p class="mt-1 text-xs text-muted-foreground">
                                                {{ t('destinationDetail.noJobsDetail') }}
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
                                <TableCell class="text-sm text-muted-foreground">{{ jobTypeLabel(job.type) }}</TableCell>
                                <TableCell>
                                    <Badge :variant="statusVariant(job.status)" :class="statusClass(job.status)">
                                        {{ statusLabel(job.status) }}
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
                        :to="{ name: 'jobs', query: { destination_id: destinationId } }"
                        class="text-sm text-muted-foreground hover:text-foreground transition-colors"
                    >
                        {{ t('destinationDetail.viewAllJobs') }}
                    </RouterLink>
                </div>
            </div>
        </div>

    </div>

    <!-- Edit sheet -->
    <DestinationSheet v-if="destination" :destination="destination" :open="editSheetOpen"
        @update:open="editSheetOpen = $event" @saved="onSaved" />

    <!-- New repository dialog -->
    <AlertDialog :open="resetRepoDialogOpen" @update:open="resetRepoDialogOpen = $event">
        <AlertDialogContent>
            <AlertDialogHeader>
                <AlertDialogTitle>{{ t('destinationDetail.resetTitle') }}</AlertDialogTitle>
                <AlertDialogDescription>
                    <span v-if="destination">
                        {{ t('destinationDetail.resetBody', { name: destination.name }) }}
                    </span>
                </AlertDialogDescription>
            </AlertDialogHeader>
            <AlertDialogFooter>
                <AlertDialogCancel :disabled="resetRepoLoading">{{ t('common.cancel') }}</AlertDialogCancel>
                <AlertDialogAction data-testid="confirm-reset-repository" :disabled="resetRepoLoading"
                    @click="confirmResetRepository">
                    {{ resetRepoLoading ? t('destinationDetail.resetting') : t('destinationDetail.startNewRepository') }}
                </AlertDialogAction>
            </AlertDialogFooter>
        </AlertDialogContent>
    </AlertDialog>

    <!-- Delete dialog -->
    <AlertDialog :open="deleteDialogOpen" @update:open="deleteDialogOpen = $event">
        <AlertDialogContent>
            <AlertDialogHeader>
                <AlertDialogTitle>{{ t('destinations.deleteTitle') }}</AlertDialogTitle>
                <AlertDialogDescription>
                    <span v-if="destination">
                        {{ t('destinations.deleteBody', { name: destination.name }) }}
                    </span>
                </AlertDialogDescription>
            </AlertDialogHeader>
            <AlertDialogFooter>
                <AlertDialogCancel :disabled="deleteLoading">{{ t('common.cancel') }}</AlertDialogCancel>
                <AlertDialogAction class="bg-destructive text-destructive-foreground hover:bg-destructive/90"
                    :disabled="deleteLoading" @click="confirmDelete">
                    {{ deleteLoading ? t('destinations.deleting') : t('common.delete') }}
                </AlertDialogAction>
            </AlertDialogFooter>
        </AlertDialogContent>
    </AlertDialog>
</template>
