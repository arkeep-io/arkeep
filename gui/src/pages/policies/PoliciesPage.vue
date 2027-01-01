<script setup lang="ts">
import { ref, onMounted, computed, watch } from 'vue'
import { RouterLink, useRouter } from 'vue-router'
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
    DropdownMenu,
    DropdownMenuContent,
    DropdownMenuItem,
    DropdownMenuSeparator,
    DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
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
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'
import {
    Plus,
    MoreHorizontal,
    PencilLine,
    Copy,
    Trash2,
    Play,
    Power,
    PowerOff,
    ShieldCheck,
} from '@lucide/vue'
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip'
import { Checkbox } from '@/components/ui/checkbox'
import BulkActionBar from '@/components/shared/BulkActionBar.vue'
import BulkSummary from '@/components/shared/BulkSummary.vue'
import { useSelection } from '@/composables/useSelection'
import { runBulk, summarize, type BulkSummaryData } from '@/lib/bulk'
import RefreshButton from '@/components/shared/RefreshButton.vue'
import { useLiveRefresh, type FetchOptions } from '@/composables/useLiveRefresh'
import { requestOrder } from '@/lib/requestOrder'
import { api, apiErrorMessage } from '@/services/api'
import type { Policy, PolicyRecentJob, ApiResponse, TriggerResponse } from '@/types'
import { statusLabel } from '@/lib/jobUtils'
import { formatDateTime } from '@/lib/format'
import { jobStatus } from '@/lib/status'
import StatusDot from '@/components/shared/StatusDot.vue'
import { scheduleLabel } from '@/lib/cron'
import PolicySheet from '@/components/policies/PolicySheet.vue'
import SortableTableHead from '@/components/shared/SortableTableHead.vue'
import { useListSort } from '@/composables/useListSort'
import EnabledBadge from '@/components/shared/EnabledBadge.vue'
import TimeAgo from '@/components/shared/TimeAgo.vue'

interface PolicyListResponse {
    items: Policy[]
    total: number
}

// ---------------------------------------------------------------------------
// State
// ---------------------------------------------------------------------------

const router = useRouter()
const authStore = useAuthStore()
const { t } = useI18n()

const policies = ref<Policy[]>([])
const total = ref(0)
const loading = ref(true)
const error = ref<string | null>(null)

const page = ref(1)
const pageSize = 50
const offset = computed(() => (page.value - 1) * pageSize)
const totalPages = computed(() => Math.ceil(total.value / pageSize))

// Server-side column sort, kept in the URL; by name when unset (issue #320).
const { sortKey, sortOrder, queryParams: sortParams, toggle: toggleSort } = useListSort('policies', { keys: ['name', 'agent', 'status'], key: 'name' })

// Sheet
const sheetOpen = ref(false)
const editingPolicy = ref<Policy | null>(null)
// Source policy when duplicating; mutually exclusive with editingPolicy.
const cloningPolicy = ref<Policy | null>(null)

// Delete dialog
const deleteDialogOpen = ref(false)
const policyToDelete = ref<Policy | null>(null)
const deleteLoading = ref(false)

// Trigger
const triggeringId = ref<string | null>(null)

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

/** Number of recent runs shown as dots; the server returns at most this many. */
const RECENT_RUNS = 5

/** Most recent run first, as the API returns them. */
function recentJobs(policy: Policy): PolicyRecentJob[] {
    return policy.recent_jobs ?? []
}

/**
 * Recent runs oldest → newest, left to right, padded on the left with empty
 * slots so the latest run always sits in the same column.
 */
function runHistory(policy: Policy): (PolicyRecentJob | null)[] {
    const runs = recentJobs(policy).slice(0, RECENT_RUNS).reverse()
    return [...Array<null>(RECENT_RUNS - runs.length).fill(null), ...runs]
}

/** When the latest run started, or was queued if it has not started yet. */
function lastRunDate(policy: Policy): string | null {
    const last = recentJobs(policy)[0]
    return last ? (last.started_at ?? last.created_at) : null
}

// ---------------------------------------------------------------------------
// Data fetching
// ---------------------------------------------------------------------------

// Answers older than the one shown are dropped (see requestOrder): a live
// refresh may answer after a page, sort or filter change.
const beginRequest = requestOrder()

async function fetchPolicies({ quiet = false }: FetchOptions = {}) {
    const request = beginRequest()
    if (!quiet) {
        loading.value = true
        error.value = null
    }
    try {
        const res = await api<ApiResponse<PolicyListResponse>>(`/api/v1/policies?limit=${pageSize}&offset=${offset.value}${sortParams.value}`)
        if (!request.show()) return
        policies.value = res.data.items
        total.value = res.data.total
        error.value = null
    } catch (e: any) {
        if (request.stale) return
        error.value = apiErrorMessage(e, t('policies.loadFailed'))
    } finally {
        if (!quiet) loading.value = false
    }
}

// A new sort starts again from the first page.
watch(sortParams, () => {
    page.value = 1
    fetchPolicies()
})

// ---------------------------------------------------------------------------
// Sheet
// ---------------------------------------------------------------------------

function openCreate() {
    editingPolicy.value = null
    cloningPolicy.value = null
    sheetOpen.value = true
}

function openEditSheet(policy: Policy) {
    cloningPolicy.value = null
    editingPolicy.value = policy
    sheetOpen.value = true
}

function openCloneSheet(policy: Policy) {
    editingPolicy.value = null
    cloningPolicy.value = policy
    sheetOpen.value = true
}

function onSaved() {
    fetchPolicies()
}

async function goToPage(p: number) {
    if (p < 1 || p > totalPages.value) return
    page.value = p
    await fetchPolicies()
}

// ---------------------------------------------------------------------------
// Trigger
// ---------------------------------------------------------------------------

async function triggerPolicy(policy: Policy) {
    triggeringId.value = policy.id
    try {
        const res = await api<ApiResponse<TriggerResponse>>(`/api/v1/policies/${policy.id}/trigger`, { method: 'POST' })
        router.push({ name: 'job-detail', params: { id: res.data.job_id } })
    } catch (e: any) {
        error.value = apiErrorMessage(e, t('policies.triggerFailed', { name: policy.name }))
    } finally {
        triggeringId.value = null
    }
}

// ---------------------------------------------------------------------------
// Delete
// ---------------------------------------------------------------------------

function openDeleteDialog(policy: Policy) {
    policyToDelete.value = policy
    deleteDialogOpen.value = true
}

async function confirmDelete() {
    if (!policyToDelete.value) return
    deleteLoading.value = true
    try {
        await api(`/api/v1/policies/${policyToDelete.value.id}`, { method: 'DELETE' })
        deleteDialogOpen.value = false
        policyToDelete.value = null
        if (policies.value.length === 1 && page.value > 1) {
            page.value--
        }
        await fetchPolicies()
    } catch (e: any) {
        error.value = apiErrorMessage(e, t('policies.deleteFailed'))
    } finally {
        deleteLoading.value = false
    }
}

// ---------------------------------------------------------------------------
// Bulk actions (admins): run, enable, disable or delete the checked policies
// ---------------------------------------------------------------------------

const { count: selectedCount, allState, isSelected, toggle, toggleAll, keep, clear: clearSelection, selected } =
    useSelection(policies)
const bulkBusy = ref(false)
const bulkSummary = ref<BulkSummaryData | null>(null)
const bulkDeleteOpen = ref(false)
// The checkbox column comes first, for admins only.
const colCount = computed(() => (authStore.isAdmin ? 8 : 7))

// bulk runs one action on every checked policy, then shows what it did and
// leaves checked the policies it failed on.
async function bulk(action: string, run: (policy: Policy) => Promise<unknown>) {
    bulkBusy.value = true
    bulkSummary.value = null
    try {
        const result = await runBulk(selected.value, run, t('bulk.failedFallback'))
        bulkSummary.value = summarize(action, result, (p) => p.name)
        keep(result.failed.map((f) => f.item))
        await fetchPolicies({ quiet: true })
        // A page emptied by deletions shows the previous one.
        if (policies.value.length === 0 && page.value > 1) await goToPage(page.value - 1)
    } finally {
        bulkBusy.value = false
    }
}

function bulkRun() {
    return bulk(t('policies.runNow'), (p) => api(`/api/v1/policies/${p.id}/trigger`, { method: 'POST' }))
}

function bulkSetEnabled(enabled: boolean) {
    return bulk(enabled ? t('bulk.enable') : t('bulk.disable'), (p) =>
        api(`/api/v1/policies/${p.id}`, { method: 'PATCH', body: { enabled } }))
}

async function confirmBulkDelete() {
    bulkDeleteOpen.value = false
    await bulk(t('common.delete'), (p) => api(`/api/v1/policies/${p.id}`, { method: 'DELETE' }))
}

// ---------------------------------------------------------------------------
// Lifecycle
// ---------------------------------------------------------------------------

onMounted(fetchPolicies)

// Refresh in place when a policy, or a job of one (its recent runs), changes
// on the server.
useLiveRefresh(['policies', 'jobs'], fetchPolicies)
</script>

<template>
    <div class="flex flex-col gap-6 p-6">

        <!-- Header -->
        <div class="flex items-center justify-between">
            <div>
                <h1 class="text-2xl font-semibold tracking-tight">{{ t('policies.title') }}</h1>
                <p class="mt-1 text-sm text-muted-foreground">
                    {{ t('policies.subtitle') }}
                </p>
            </div>
            <div class="flex items-center gap-2">
                <RefreshButton live :loading="loading" :refresh="fetchPolicies" />
                <Button v-if="authStore.isAdmin" @click="openCreate">
                    <Plus class="w-4 h-4" />
                    {{ t('policies.newPolicy') }}
                </Button>
            </div>
        </div>

        <!-- Error banner -->
        <Alert v-if="error" variant="destructive">
            <AlertDescription>{{ error }}</AlertDescription>
        </Alert>

        <!-- Bulk actions on the checked policies -->
        <BulkSummary v-if="bulkSummary" :summary="bulkSummary" @dismiss="bulkSummary = null" />
        <BulkActionBar :count="selectedCount" :busy="bulkBusy" @clear="clearSelection">
            <Button size="sm" variant="outline" :disabled="bulkBusy" data-testid="bulk-run" @click="bulkRun">
                <Play class="w-4 h-4" />
                {{ t('policies.runNow') }}
            </Button>
            <Button size="sm" variant="outline" :disabled="bulkBusy" data-testid="bulk-enable" @click="bulkSetEnabled(true)">
                <Power class="w-4 h-4" />
                {{ t('bulk.enable') }}
            </Button>
            <Button size="sm" variant="outline" :disabled="bulkBusy" data-testid="bulk-disable" @click="bulkSetEnabled(false)">
                <PowerOff class="w-4 h-4" />
                {{ t('bulk.disable') }}
            </Button>
            <Button size="sm" variant="destructive" :disabled="bulkBusy" data-testid="bulk-delete" @click="bulkDeleteOpen = true">
                <Trash2 class="w-4 h-4" />
                {{ t('common.delete') }}
            </Button>
        </BulkActionBar>

        <!-- Table -->
        <div class="border rounded-md overflow-x-auto">
            <Table>
                <TableHeader>
                    <TableRow>
                        <TableHead v-if="authStore.isAdmin" class="w-10">
                            <Checkbox :model-value="allState" :disabled="loading || policies.length === 0"
                                :aria-label="t('bulk.selectAll')" data-testid="select-all" @update:model-value="toggleAll()" />
                        </TableHead>
                        <SortableTableHead :label="t('policies.colName')" :active="sortKey === 'name'" :order="sortOrder"
                            @toggle="toggleSort('name')" />
                        <SortableTableHead :label="t('policies.colAgent')" :active="sortKey === 'agent'" :order="sortOrder"
                            @toggle="toggleSort('agent')" />
                        <TableHead>{{ t('policies.colSchedule') }}</TableHead>
                        <TableHead>{{ t('policies.colLastRun') }}</TableHead>
                        <TableHead>{{ t('policies.colRecentRuns') }}</TableHead>
                        <SortableTableHead :label="t('policies.colStatus')" :active="sortKey === 'status'" :order="sortOrder"
                            @toggle="toggleSort('status', 'desc')" />
                        <TableHead class="w-13" />
                    </TableRow>
                </TableHeader>

                <TableBody>
                    <!-- Loading skeletons -->
                    <template v-if="loading">
                        <TableRow v-for="n in 5" :key="n">
                            <TableCell v-for="col in colCount" :key="col">
                                <Skeleton class="w-full h-4" />
                            </TableCell>
                        </TableRow>
                    </template>

                    <!-- Empty state -->
                    <template v-else-if="policies.length === 0">
                        <TableRow>
                            <TableCell :colspan="colCount">
                                <div class="flex flex-col items-center justify-center gap-3 py-16 text-center">
                                    <div class="p-4 rounded-full bg-muted">
                                        <ShieldCheck class="w-10 h-10 text-muted-foreground" />
                                    </div>
                                    <div>
                                        <p class="font-medium">{{ t('policies.empty') }}</p>
                                        <p class="mt-1 text-sm text-muted-foreground">
                                            {{ t('policies.emptyDetail') }}
                                        </p>
                                    </div>
                                    <Button v-if="authStore.isAdmin" size="sm" @click="openCreate">
                                        <Plus class="w-4 h-4" />
                                        {{ t('policies.newPolicy') }}
                                    </Button>
                                </div>
                            </TableCell>
                        </TableRow>
                    </template>

                    <!-- Data rows -->
                    <template v-else>
                        <TableRow v-for="policy in policies" :key="policy.id"
                            class="cursor-pointer hover:bg-muted/50"
                            tabindex="0"
                            role="link"
                            :aria-label="t('policies.viewPolicy', { name: policy.name })"
                            @click="router.push(`/policies/${policy.id}`)"
                            @keyup.enter="router.push(`/policies/${policy.id}`)">
                            <TableCell v-if="authStore.isAdmin" @click.stop @keyup.enter.stop>
                                <Checkbox :model-value="isSelected(policy)" :aria-label="t('bulk.selectRow', { name: policy.name })"
                                    data-testid="select-row" @update:model-value="toggle(policy, $event === true)" />
                            </TableCell>
                            <TableCell class="font-medium">{{ policy.name }}</TableCell>
                            <TableCell class="text-sm text-muted-foreground">
                                {{ policy.agent_name }}
                            </TableCell>
                            <TableCell>
                                <span class="font-mono text-xs text-muted-foreground" :title="policy.schedule">
                                    {{ scheduleLabel(policy.schedule) }}
                                </span>
                            </TableCell>
                            <TableCell class="text-sm text-muted-foreground whitespace-nowrap" data-testid="last-run">
                                <TimeAgo :value="lastRunDate(policy)" :fallback="t('policies.never')" />
                            </TableCell>
                            <!-- Oldest to newest; each dot opens its job instead of the policy -->
                            <TableCell>
                                <div class="flex items-center gap-1.5" role="list" :aria-label="t('policies.recentRuns')">
                                    <template v-for="(run, i) in runHistory(policy)" :key="run?.id ?? `empty-${i}`">
                                        <Tooltip v-if="run">
                                            <TooltipTrigger as-child>
                                                <RouterLink :to="{ name: 'job-detail', params: { id: run.id } }"
                                                    role="listitem"
                                                    data-testid="run-dot"
                                                    :data-status="run.status"
                                                    class="flex size-2.5 rounded-full transition-transform hover:scale-125 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-ring"
                                                    :aria-label="`${statusLabel(run.status)} — ${formatDateTime(run.started_at ?? run.created_at)}`"
                                                    @click.stop
                                                    @keyup.enter.stop>
                                                    <StatusDot :status="jobStatus(run.status)" :pulse="run.status === 'running'"
                                                        decorative class="size-full" />
                                                </RouterLink>
                                            </TooltipTrigger>
                                            <TooltipContent>
                                                {{ statusLabel(run.status) }} · {{ formatDateTime(run.started_at ?? run.created_at) }}
                                            </TooltipContent>
                                        </Tooltip>
                                        <span v-else role="listitem" :aria-label="t('policies.noRun')" data-testid="run-dot-empty"
                                            class="block size-2.5 rounded-full border border-dashed border-muted-foreground/40" />
                                    </template>
                                </div>
                            </TableCell>
                            <TableCell>
                                <EnabledBadge :enabled="policy.enabled" />
                            </TableCell>

                            <!-- Actions dropdown -->
                            <TableCell @click.stop>
                                <!-- Every action changes or runs the policy: admins only -->
                                <DropdownMenu v-if="authStore.isAdmin">
                                    <DropdownMenuTrigger as-child>
                                        <Button variant="ghost" size="icon" class="w-8 h-8">
                                            <MoreHorizontal class="w-4 h-4" />
                                            <span class="sr-only">{{ t('policies.openActions') }}</span>
                                        </Button>
                                    </DropdownMenuTrigger>
                                    <DropdownMenuContent align="end">
                                        <!-- The wrapper receives hover while the disabled item has pointer-events: none -->
                                        <Tooltip v-if="authStore.isAdmin" :disabled="policy.enabled">
                                            <TooltipTrigger as-child>
                                                <div>
                                                    <DropdownMenuItem
                                                        :disabled="!policy.enabled || triggeringId === policy.id"
                                                        @click="triggerPolicy(policy)">
                                                        <Play class="w-4 h-4 mr-2" />
                                                        {{ t('policies.runNow') }}
                                                    </DropdownMenuItem>
                                                </div>
                                            </TooltipTrigger>
                                            <TooltipContent side="left">{{ t('policies.enableToRun') }}</TooltipContent>
                                        </Tooltip>
                                        <DropdownMenuSeparator v-if="authStore.isAdmin" />
                                        <DropdownMenuItem @click="openEditSheet(policy)">
                                            <PencilLine class="w-4 h-4 mr-2" />
                                            {{ t('common.edit') }}
                                        </DropdownMenuItem>
                                        <DropdownMenuItem @click="openCloneSheet(policy)">
                                            <Copy class="w-4 h-4 mr-2" />
                                            {{ t('policies.duplicate') }}
                                        </DropdownMenuItem>
                                        <DropdownMenuSeparator v-if="authStore.isAdmin" />
                                        <DropdownMenuItem v-if="authStore.isAdmin"
                                            class="text-destructive focus:text-destructive"
                                            @click="openDeleteDialog(policy)">
                                            <Trash2 class="w-4 h-4 mr-2" />
                                            {{ t('common.delete') }}
                                        </DropdownMenuItem>
                                    </DropdownMenuContent>
                                </DropdownMenu>
                            </TableCell>
                        </TableRow>
                    </template>
                </TableBody>
            </Table>
        </div>

        <!-- Pagination -->
        <div v-if="!loading && totalPages > 1" class="flex items-center justify-between text-sm text-muted-foreground">
            <span>
                {{ t('policies.showing', {
                    from: offset + 1,
                    to: Math.min(offset + pageSize, total),
                    total,
                }) }}
            </span>
            <div class="flex items-center gap-2">
                <Button variant="outline" size="sm" :disabled="page === 1" @click="goToPage(page - 1)">
                    {{ t('agents.previous') }}
                </Button>
                <span class="px-2">{{ page }} / {{ totalPages }}</span>
                <Button variant="outline" size="sm" :disabled="page === totalPages" @click="goToPage(page + 1)">
                    {{ t('agents.next') }}
                </Button>
            </div>
        </div>

    </div>

    <!-- Edit / create sheet -->
    <PolicySheet :policy="editingPolicy" :clone-from="cloningPolicy" :open="sheetOpen" @update:open="sheetOpen = $event" @saved="onSaved" />

    <!-- Bulk delete confirmation -->
    <AlertDialog :open="bulkDeleteOpen" @update:open="bulkDeleteOpen = $event">
        <AlertDialogContent>
            <AlertDialogHeader>
                <AlertDialogTitle>{{ t('policies.bulkDeleteTitle', selectedCount, { named: { n: selectedCount } }) }}</AlertDialogTitle>
                <AlertDialogDescription>{{ t('policies.bulkDeleteBody') }}</AlertDialogDescription>
            </AlertDialogHeader>
            <AlertDialogFooter>
                <AlertDialogCancel>{{ t('common.cancel') }}</AlertDialogCancel>
                <AlertDialogAction variant="destructive" data-testid="confirm-bulk-delete" @click="confirmBulkDelete">
                    {{ t('common.delete') }}
                </AlertDialogAction>
            </AlertDialogFooter>
        </AlertDialogContent>
    </AlertDialog>

    <!-- Delete confirmation dialog -->
    <AlertDialog :open="deleteDialogOpen" @update:open="deleteDialogOpen = $event">
        <AlertDialogContent>
            <AlertDialogHeader>
                <AlertDialogTitle>{{ t('policies.deleteTitle') }}</AlertDialogTitle>
                <AlertDialogDescription>
                    <span v-if="policyToDelete">
                        {{ t('policies.deleteBody', { name: policyToDelete.name }) }}
                    </span>
                </AlertDialogDescription>
            </AlertDialogHeader>
            <AlertDialogFooter>
                <AlertDialogCancel :disabled="deleteLoading">{{ t('common.cancel') }}</AlertDialogCancel>
                <AlertDialogAction variant="destructive"
                    :disabled="deleteLoading" @click="confirmDelete">
                    {{ deleteLoading ? t('policies.deleting') : t('common.delete') }}
                </AlertDialogAction>
            </AlertDialogFooter>
        </AlertDialogContent>
    </AlertDialog>
</template>