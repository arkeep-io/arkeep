<script setup lang="ts">
import { ref, computed, onMounted, onUnmounted } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useAuthStore } from '@/stores/auth'
import { VisXYContainer, VisArea, VisAxis } from '@unovis/vue'
import {
    Table,
    TableBody,
    TableCell,
    TableHead,
    TableHeader,
    TableRow,
} from '@/components/ui/table'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'
import { Alert, AlertDescription } from '@/components/ui/alert'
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
import {
    ArrowLeft,
    PencilLine,
    Trash2,
    KeyRound,
    WifiOff,
    Cpu,
    MemoryStick,
    HardDrive,
    ClipboardList,
} from '@lucide/vue'
import RefreshButton from '@/components/shared/RefreshButton.vue'
import { useLiveRefresh, type FetchOptions } from '@/composables/useLiveRefresh'
import { api, apiErrorMessage } from '@/services/api'
import { useI18n } from 'vue-i18n'
import { statusLabel as jobStatusLabel } from '@/lib/jobUtils'
import { wsClient } from '@/services/websocket'
import type { Agent, AgentStatus, Job, ApiResponse } from '@/types'
import AgentSheet from '@/components/agents/AgentSheet.vue'
import AgentDeleteDialog from '@/components/agents/AgentDeleteDialog.vue'
import AgentToolsIndicator from '@/components/agents/AgentToolsIndicator.vue'
import {
    ChartContainer,
    ChartCrosshair,
    ChartTooltip,
    ChartTooltipContent,
    componentToString,
    type ChartConfig,
} from '@/components/ui/chart'

defineOptions({ inheritAttrs: false })

// ---------------------------------------------------------------------------
// Route / Router
// ---------------------------------------------------------------------------

const route = useRoute()
const router = useRouter()
const authStore = useAuthStore()
const { t, locale } = useI18n()
const agentId = route.params.id as string

// ---------------------------------------------------------------------------
// State — agent
// ---------------------------------------------------------------------------

const agent = ref<Agent | null>(null)
const loading = ref(true)
const error = ref<string | null>(null)
const liveStatus = ref<AgentStatus | null>(null)

const mergedAgent = computed(() => {
    if (!agent.value) return null
    return {
        ...agent.value,
        status: liveStatus.value ?? agent.value.status,
    }
})

// ---------------------------------------------------------------------------
// State — jobs
// ---------------------------------------------------------------------------

interface JobListResponse { items: Job[]; total: number }

const jobs = ref<Job[]>([])
const jobsLoading = ref(true)

// ---------------------------------------------------------------------------
// State — metrics history (rolling 10 points, one per heartbeat)
// ---------------------------------------------------------------------------

// Maximum number of data points to keep in the chart history.
const MAX_POINTS = 10

interface MetricPoint { cpu: number; mem: number; disk: number }

const metricsHistory = ref<MetricPoint[]>([])
const hasMetrics = computed(() => metricsHistory.value.length > 0)

// Reversed so newest is at index 0 (left). Label embedded so the tooltip
// cache key (which is based on the data object) naturally includes it.
const chartData = computed(() =>
    [...metricsHistory.value].reverse().map((p, i) => ({
        ...p,
        _label: t('agentDetail.secondsAgo', { n: i * 30 }),
    }))
)

const chartTickValues = computed(() =>
    chartData.value.map((_, i) => i)
)

const crosshairSeriesColors = [
    'var(--color-cpu)',
    'var(--color-mem)',
    'var(--color-disk)',
]

const crosshairColor = (_d: unknown, i: number) =>
    crosshairSeriesColors[i] ?? 'var(--foreground)'

// ---------------------------------------------------------------------------
// Edit / Delete sheet
// ---------------------------------------------------------------------------

const editSheetOpen = ref(false)
const deleteDialogOpen = ref(false)
const resetIdentityDialogOpen = ref(false)
const resetIdentityLoading = ref(false)

// ---------------------------------------------------------------------------
// Data fetching
// ---------------------------------------------------------------------------

async function fetchAgent({ quiet = false }: FetchOptions = {}) {
    if (!quiet) {
        loading.value = true
        error.value = null
    }
    try {
        const res = await api<ApiResponse<Agent>>(`/api/v1/agents/${agentId}`)
        agent.value = res.data
        error.value = null
    } catch (e: any) {
        error.value = apiErrorMessage(e, t('agentDetail.loadFailed'))
    } finally {
        if (!quiet) loading.value = false
    }
}

async function fetchJobs({ quiet = false }: FetchOptions = {}) {
    if (!quiet) jobsLoading.value = true
    try {
        const res = await api<ApiResponse<JobListResponse>>(
            `/api/v1/jobs?agent_id=${agentId}&limit=5&offset=0`
        )
        jobs.value = res.data.items
    } catch {
        // Non-fatal — jobs section just stays empty
    } finally {
        if (!quiet) jobsLoading.value = false
    }
}

// refreshAll reloads the agent and its latest jobs.
function refreshAll(options: FetchOptions = {}) {
    return Promise.all([fetchAgent(options), fetchJobs(options)])
}

// ---------------------------------------------------------------------------
// WebSocket subscription
// ---------------------------------------------------------------------------

let unsubscribe: (() => void) | null = null

function subscribe() {
    unsubscribe = wsClient.subscribe(`agent:${agentId}`, (msg: any) => {
        if (msg?.type === 'agent.status' && msg?.payload?.status) {
            liveStatus.value = msg.payload.status as AgentStatus
        }
        if (msg?.type === 'agent.metrics' && msg?.payload) {
            const p = msg.payload
            metricsHistory.value.push({
                cpu: Math.round(p.cpu_percent ?? 0),
                mem: Math.round(p.mem_percent ?? 0),
                disk: Math.round(p.disk_percent ?? 0),
            })
            // Keep only the last MAX_POINTS entries
            if (metricsHistory.value.length > MAX_POINTS) {
                metricsHistory.value.shift()
            }
        }
    })
}

// ---------------------------------------------------------------------------
// Delete
// ---------------------------------------------------------------------------


// ---------------------------------------------------------------------------
// Reset identity
// ---------------------------------------------------------------------------

async function confirmResetIdentity() {
    resetIdentityLoading.value = true
    try {
        await api(`/api/v1/agents/${agentId}/reset-identity`, { method: 'POST' })
        await fetchAgent()
    } catch (e: any) {
        error.value = apiErrorMessage(e, t('agentDetail.resetFailed'))
    } finally {
        resetIdentityLoading.value = false
        resetIdentityDialogOpen.value = false
    }
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

function statusVariant(status: AgentStatus): 'default' | 'secondary' | 'outline' {
    switch (status) {
        case 'online': return 'outline'
        case 'offline': return 'secondary'
        default: return 'outline'
    }
}

function statusClass(status: AgentStatus): string {
    switch (status) {
        case 'online': return 'bg-green-500/10 text-green-700 dark:text-green-400 border-green-500/20'
        case 'unknown': return 'bg-amber-500/10 text-amber-700 dark:text-amber-400 border-amber-500/20'
        default: return ''
    }
}

function agentStatusLabel(status: AgentStatus): string {
    switch (status) {
        case 'online': return t('agents.status.online')
        case 'offline': return t('agents.status.offline')
        case 'unknown': return t('agents.status.unknown')
        default: return status
    }
}

function formatLastSeen(lastSeenAt: string | null): string {
    if (!lastSeenAt) return '—'
    const date = new Date(lastSeenAt)
    if (isNaN(date.getTime())) return '—'
    const diff = Math.floor((Date.now() - date.getTime()) / 1000)
    if (diff < 60) return t('agents.lastSeenSeconds', { n: diff })
    if (diff < 3600) return t('agents.lastSeenMinutes', { n: Math.floor(diff / 60) })
    if (diff < 86400) return t('agents.lastSeenHours', { n: Math.floor(diff / 3600) })
    return date.toLocaleDateString(locale.value)
}

function jobStatusVariant(status: string): 'default' | 'secondary' | 'outline' | 'destructive' {
    switch (status) {
        case 'succeeded':
        case 'completed': return 'outline'
        case 'running': return 'outline'
        case 'failed': return 'destructive'
        default: return 'secondary'
    }
}

function jobStatusClass(status: string): string {
    switch (status) {
        case 'succeeded':
        case 'completed': return 'bg-green-500/10 text-green-700 dark:text-green-400 border-green-500/20'
        case 'running': return 'bg-blue-500/10 text-blue-700 dark:text-blue-400 border-blue-500/20'
        case 'pending': return 'bg-amber-500/10 text-amber-700 dark:text-amber-400 border-amber-500/20'
        case 'waiting': return 'bg-violet-500/10 text-violet-700 dark:text-violet-400 border-violet-500/20'
        default: return ''
    }
}

function formatDate(date: string | null): string {
    if (!date) return '—'
    return new Date(date).toLocaleString(locale.value)
}

// ---------------------------------------------------------------------------
// Chart configuration — colours from the design-system palette
// ---------------------------------------------------------------------------

// Labels are getters so the legend and tooltips follow a language change.
const metricsChartConfig = {
    cpu: { get label() { return t('agentDetail.cpu') }, color: 'var(--chart-2)' }, // teal
    mem: { get label() { return t('agentDetail.memory') }, color: 'var(--chart-3)' }, // warm yellow
    disk: { get label() { return t('agentDetail.disk') }, color: 'var(--chart-4)' }, // violet
} satisfies ChartConfig

// componentToString must be called during setup (it calls useId internally).
const metricsTooltip = componentToString(metricsChartConfig, ChartTooltipContent, {
    config: metricsChartConfig,
    labelKey: '_label',
    valueFormatter: (v: number) => `${v}%`,
} as any)

// ---------------------------------------------------------------------------
// Latest metric values for the legend
// ---------------------------------------------------------------------------

const latestMetrics = computed(() => {
    if (!hasMetrics.value) return null
    return metricsHistory.value[metricsHistory.value.length - 1]
})

// ---------------------------------------------------------------------------
// Lifecycle
// ---------------------------------------------------------------------------

onMounted(async () => {
    await Promise.all([fetchAgent(), fetchJobs()])
    subscribe()
})

onUnmounted(() => {
    unsubscribe?.()
})

// Refresh the recent jobs in place when a job is created or changes on the
// server.
useLiveRefresh('jobs', fetchJobs)

// Refresh the agent in place when it changes on the server (a rename, its
// identity, its status).
useLiveRefresh((c) => c.type === 'agents' && (c.id === agentId || c.id === ''), fetchAgent)
</script>

<template>
    <div class="flex flex-col gap-6 p-6">

        <!-- Back + Header -->
        <div class="flex items-start justify-between gap-4">
            <div class="flex items-center gap-3">
                <Button variant="ghost" size="icon" :aria-label="t('agentDetail.backToAgents')" @click="router.push('/agents')">
                    <ArrowLeft class="w-4 h-4" />
                </Button>
                <div>
                    <div v-if="loading" class="flex flex-col gap-1.5">
                        <Skeleton class="w-48 h-6" />
                        <Skeleton class="w-32 h-4" />
                    </div>
                    <template v-else-if="mergedAgent">
                        <div class="flex items-center gap-2.5">
                            <h1 class="text-2xl font-semibold tracking-tight">{{ mergedAgent.name }}</h1>
                            <Badge :variant="statusVariant(mergedAgent.status)" class="gap-1.5"
                                :class="statusClass(mergedAgent.status)">
                                <span class="inline-block h-1.5 w-1.5 rounded-full" :class="{
                                    'bg-emerald-400': mergedAgent.status === 'online',
                                    'bg-muted-foreground': mergedAgent.status === 'offline',
                                    'bg-yellow-400': mergedAgent.status === 'unknown',
                                }" />
                                {{ agentStatusLabel(mergedAgent.status) }}
                            </Badge>
                        </div>
                        <p class="mt-0.5 text-sm font-mono text-muted-foreground">
                            {{ mergedAgent.hostname || '—' }}
                        </p>
                    </template>
                </div>
            </div>

            <!-- Actions -->
            <div v-if="!loading && mergedAgent" class="flex items-center gap-2">
                <RefreshButton live :loading="loading" :refresh="refreshAll" />
                <Button v-if="authStore.isAdmin" variant="outline" size="sm" @click="editSheetOpen = true">
                    <PencilLine class="w-4 h-4 mr-1.5" />
                    {{ t('agentDetail.rename') }}
                </Button>
                <Button v-if="authStore.isAdmin && mergedAgent.identity_bound" variant="outline" size="sm"
                    @click="resetIdentityDialogOpen = true">
                    <KeyRound class="w-4 h-4 mr-1.5" />
                    {{ t('agentDetail.resetIdentity') }}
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

        <!-- Offline banner -->
        <Alert v-if="!loading && mergedAgent?.status === 'offline'"
            class="border-amber-500/30 bg-amber-500/5 text-amber-600 dark:text-amber-400">
            <WifiOff class="h-4 w-4" />
            <AlertDescription>
                {{ t('agentDetail.offline', { time: formatLastSeen(mergedAgent.last_seen_at) }) }}
            </AlertDescription>
        </Alert>

        <!-- Info cards -->
        <div v-if="loading" class="grid grid-cols-2 gap-4 sm:grid-cols-4">
            <div v-for="n in 4" :key="n" class="p-4 border rounded-md">
                <Skeleton class="w-16 h-3 mb-2" />
                <Skeleton class="w-24 h-4" />
            </div>
        </div>
        <div v-else-if="mergedAgent" class="grid grid-cols-2 gap-4 sm:grid-cols-4">
            <div class="p-4 border rounded-md">
                <p class="text-xs text-muted-foreground uppercase tracking-wide mb-1">{{ t('agentDetail.osArch') }}</p>
                <p class="text-sm font-medium">
                    {{ [mergedAgent.os, mergedAgent.arch].filter(Boolean).join(' / ') || '—' }}
                </p>
            </div>
            <div class="p-4 border rounded-md">
                <p class="text-xs text-muted-foreground uppercase tracking-wide mb-1">{{ t('agentDetail.version') }}</p>
                <div class="flex items-center gap-1.5">
                    <p class="text-sm font-mono font-medium">{{ mergedAgent.version || '—' }}</p>
                    <AgentToolsIndicator :restic-version="mergedAgent.restic_version"
                        :rclone-version="mergedAgent.rclone_version" />
                </div>
            </div>
            <div class="p-4 border rounded-md">
                <p class="text-xs text-muted-foreground uppercase tracking-wide mb-1">{{ t('agentDetail.lastSeen') }}</p>
                <p class="text-sm font-medium">{{ formatLastSeen(mergedAgent.last_seen_at) }}</p>
            </div>
            <div class="p-4 border rounded-md">
                <p class="text-xs text-muted-foreground uppercase tracking-wide mb-1">{{ t('agentDetail.registered') }}</p>
                <p class="text-sm font-medium">{{ formatDate(mergedAgent.created_at) }}</p>
            </div>
        </div>

        <!-- Metrics chart -->
        <div class="border rounded-md p-4 flex flex-col gap-3">
            <div class="flex items-center justify-between">
                <p class="text-sm font-medium">{{ t('agentDetail.resourceUsage') }}</p>
                <!-- Legend -->
                <div class="flex items-center gap-4 text-xs text-muted-foreground">
                    <div class="flex items-center gap-1.5">
                        <Cpu class="w-3.5 h-3.5" :style="{ color: 'var(--chart-2)' }" />
                        <span>{{ t('agentDetail.cpu') }}</span>
                        <span v-if="latestMetrics" class="font-mono font-medium text-foreground">
                            {{ latestMetrics.cpu }}%
                        </span>
                        <span v-else>—</span>
                    </div>
                    <div class="flex items-center gap-1.5">
                        <MemoryStick class="w-3.5 h-3.5" :style="{ color: 'var(--chart-3)' }" />
                        <span>{{ t('agentDetail.memory') }}</span>
                        <span v-if="latestMetrics" class="font-mono font-medium text-foreground">
                            {{ latestMetrics.mem }}%
                        </span>
                        <span v-else>—</span>
                    </div>
                    <div class="flex items-center gap-1.5">
                        <HardDrive class="w-3.5 h-3.5" :style="{ color: 'var(--chart-4)' }" />
                        <span>{{ t('agentDetail.disk') }}</span>
                        <span v-if="latestMetrics" class="font-mono font-medium text-foreground">
                            {{ latestMetrics.disk }}%
                        </span>
                        <span v-else>—</span>
                    </div>
                </div>
            </div>

            <!-- Chart or placeholder -->
            <div class="h-48 relative">
                <template v-if="hasMetrics">
                    <ChartContainer :config="metricsChartConfig" :cursor="true">
                        <VisXYContainer :data="chartData" :y-domain="[0, 100]">
                            <VisArea :x="(_d: any, i: number) => i" :y="(d: any) => d.cpu"
                                :color="() => 'var(--color-cpu)'" :opacity="0.15" :line="true" />
                            <VisArea :x="(_d: any, i: number) => i" :y="(d: any) => d.mem"
                                :color="() => 'var(--color-mem)'" :opacity="0.15" :line="true" />
                            <VisArea :x="(_d: any, i: number) => i" :y="(d: any) => d.disk"
                                :color="() => 'var(--color-disk)'" :opacity="0.15" :line="true" />

                            <VisAxis type="x" :tickValues="chartTickValues"
                                :tick-format="(v: number) => chartData[Math.round(v)]?._label ?? ''" />
                            <VisAxis type="y" :tickValues="[0, 20, 40, 60, 80, 100]"
                                :tick-format="(v: number) => `${v}%`" />
                            <ChartTooltip />
                            <ChartCrosshair :template="metricsTooltip" :color="crosshairColor" />
                        </VisXYContainer>
                    </ChartContainer>
                </template>
                <div v-else class="absolute inset-0 flex items-center justify-center text-sm text-muted-foreground">
                    {{ t('agentDetail.waitingHeartbeat') }}
                </div>
            </div>
            <p class="text-xs text-muted-foreground">
                {{ t('agentDetail.heartbeatNote', { n: MAX_POINTS }) }}
            </p>
        </div>

        <!-- Recent jobs -->
        <div class="flex flex-col gap-3">
            <p class="text-sm font-medium">{{ t('agentDetail.recentJobs') }}</p>
            <div class="border rounded-md overflow-x-auto">
                <Table>
                    <TableHeader>
                        <TableRow>
                            <TableHead>{{ t('agentDetail.colPolicy') }}</TableHead>
                            <TableHead>{{ t('agentDetail.colStatus') }}</TableHead>
                            <TableHead>{{ t('agentDetail.colStarted') }}</TableHead>
                            <TableHead>{{ t('agentDetail.colFinished') }}</TableHead>
                        </TableRow>
                    </TableHeader>
                    <TableBody>
                        <!-- Loading -->
                        <template v-if="jobsLoading">
                            <TableRow v-for="n in 5" :key="n">
                                <TableCell v-for="col in 4" :key="col">
                                    <Skeleton class="w-full h-4" />
                                </TableCell>
                            </TableRow>
                        </template>

                        <!-- Empty -->
                        <template v-else-if="jobs.length === 0">
                            <TableRow>
                                <TableCell colspan="4">
                                    <div class="flex flex-col items-center justify-center gap-3 py-10 text-center">
                                        <div class="p-4 rounded-full bg-muted">
                                            <ClipboardList class="w-10 h-10 text-muted-foreground" />
                                        </div>
                                        <div>
                                            <p class="font-medium">{{ t('agentDetail.noJobs') }}</p>
                                            <p class="mt-1 text-sm text-muted-foreground">
                                                {{ t('agentDetail.noJobsDetail') }}
                                            </p>
                                        </div>
                                    </div>
                                </TableCell>
                            </TableRow>
                        </template>

                        <!-- Rows -->
                        <template v-else>
                            <TableRow v-for="job in jobs" :key="job.id"
                                class="cursor-pointer hover:bg-muted/50"
                                tabindex="0"
                                role="link"
                                :aria-label="t('agentDetail.viewJob', { name: (job as any).policy_name || job.policy_id })"
                                @click="router.push(`/jobs/${job.id}`)"
                                @keyup.enter="router.push(`/jobs/${job.id}`)">
                                <TableCell class="font-medium">
                                    {{ (job as any).policy_name || job.policy_id }}
                                </TableCell>
                                <TableCell>
                                    <Badge :variant="jobStatusVariant(job.status)" :class="jobStatusClass(job.status)">
                                        {{ jobStatusLabel(job.status) }}
                                    </Badge>
                                </TableCell>
                                <TableCell class="text-sm text-muted-foreground">
                                    {{ formatDate((job as any).started_at) }}
                                </TableCell>
                                <TableCell class="text-sm text-muted-foreground">
                                    {{ formatDate((job as any).finished_at ?? (job as any).ended_at) }}
                                </TableCell>
                            </TableRow>
                        </template>
                    </TableBody>
                </Table>
                <div class="flex justify-end px-4 py-2 border-t">
                    <RouterLink
                        :to="{ name: 'jobs', query: { agent_id: agentId } }"
                        class="text-sm text-muted-foreground hover:text-foreground transition-colors"
                    >
                        {{ t('agentDetail.viewAllJobs') }}
                    </RouterLink>
                </div>
            </div>
        </div>

    </div>

    <!-- Edit sheet -->
    <AgentSheet v-if="mergedAgent && editSheetOpen" :agent="mergedAgent" :open="editSheetOpen"
        @update:open="editSheetOpen = $event" @saved="fetchAgent" />

    <!-- Delete dialog -->
    <AgentDeleteDialog :open="deleteDialogOpen" :agent="mergedAgent" @update:open="deleteDialogOpen = $event"
        @deleted="router.push('/agents')" />

    <!-- Reset identity dialog -->
    <AlertDialog :open="resetIdentityDialogOpen" @update:open="resetIdentityDialogOpen = $event">
        <AlertDialogContent>
            <AlertDialogHeader>
                <AlertDialogTitle>{{ t('agentDetail.resetTitle') }}</AlertDialogTitle>
                <AlertDialogDescription>
                    <span v-if="mergedAgent">
                        <strong>{{ mergedAgent.name }}</strong>{{ t('agentDetail.resetBodySuffix') }}
                    </span>
                </AlertDialogDescription>
            </AlertDialogHeader>
            <AlertDialogFooter>
                <AlertDialogCancel :disabled="resetIdentityLoading">{{ t('common.cancel') }}</AlertDialogCancel>
                <AlertDialogAction :disabled="resetIdentityLoading" @click="confirmResetIdentity">
                    {{ resetIdentityLoading ? t('agentDetail.resetting') : t('agentDetail.resetIdentity') }}
                </AlertDialogAction>
            </AlertDialogFooter>
        </AlertDialogContent>
    </AlertDialog>
</template>