<script setup lang="ts">
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from '@/components/ui/collapsible'
import {
  Field,
  FieldError,
  FieldGroup,
  FieldLabel,
} from '@/components/ui/field'
import CronHint from '@/components/shared/CronHint.vue'
import StaleAlertField from '@/components/shared/StaleAlertField.vue'
import { AsyncCombobox } from '@/components/ui/async-combobox'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { Separator } from '@/components/ui/separator'
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from '@/components/ui/sheet'
import { Switch } from '@/components/ui/switch'
import { api, apiErrorMessage } from '@/services/api'
import { useAuthStore } from '@/stores/auth'
import type { Agent, ApiResponse, Destination, NotifyOverride, Policy, VolumeInfo } from '@/types'
import { toTypedSchema } from '@vee-validate/zod'
import {
  AlertCircle,
  AlertTriangle,
  ChevronDown,
  ChevronRight,
  ChevronUp,
  Eye,
  EyeOff,
  Loader2,
  Plus,
  RefreshCw,
  Search,
  Trash2,
} from '@lucide/vue'
import { useField, useFieldArray, useForm } from 'vee-validate'
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useDebounceFn } from '@vueuse/core'
import * as z from 'zod'
import {
  integerInRange, isHttpURL, MAX_HOOK_TIMEOUT_SECS, MAX_RATE_LIMIT_KIB, MIN_REPO_PASSWORD_LENGTH,
  RATE_UNITS, splitRateKiB, type RateUnit,
} from '@/lib/validation'
import { staleAfterHours, staleHours, staleHoursRule, staleMode, type StaleMode } from '@/lib/staleness'

const authStore = useAuthStore()
const { t } = useI18n()

// ---------------------------------------------------------------------------
// Props / emits
// ---------------------------------------------------------------------------

const props = defineProps<{
  open: boolean
  policy: Policy | null
  // cloneFrom pre-fills the form from an existing policy but submits as a
  // create (POST). Sensitive fields (repo password) are never copied.
  cloneFrom?: Policy | null
}>()

const emit = defineEmits<{
  'update:open': [value: boolean]
  saved: []
}>()

const isEdit = computed(() => !!props.policy)
// Clone mode: pre-filled from an existing policy but created anew. isEdit stays
// false so the form validates and submits exactly like a create.
const isClone = computed(() => !props.policy && !!props.cloneFrom)

// ---------------------------------------------------------------------------
// Remote data
// ---------------------------------------------------------------------------

const availableDestinations = ref<Destination[]>([])
const loadingData = ref(false)
const destSearch = ref('')

async function loadRemoteData() {
  loadingData.value = true
  try {
    const params = new URLSearchParams({ limit: '50' })
    if (destSearch.value) params.set('search', destSearch.value)
    const destRes = await api<ApiResponse<{ items: Destination[]; total: number }>>(`/api/v1/destinations?${params}`)
    availableDestinations.value = (destRes.data.items ?? []).filter(d => d.enabled)
  } catch {
    // Non-fatal — destination list may render empty.
  } finally {
    loadingData.value = false
  }
}

const debouncedDestSearch = useDebounceFn(loadRemoteData, 300)
watch(destSearch, debouncedDestSearch)

// ---------------------------------------------------------------------------
// Docker volume auto-discovery
// ---------------------------------------------------------------------------

// Volumes are fetched lazily when the user selects a docker-volume source
// type. The list is cached per agent for the duration of the sheet session
// and cleared on close to avoid stale data.
const agentVolumes = ref<VolumeInfo[]>([])
const volumesLoading = ref(false)
const volumesError = ref('')

// DisplayVolume extends VolumeInfo with an optional notFound flag for volumes
// that are saved in the policy but no longer present in Docker on the agent.
type DisplayVolume = VolumeInfo & { notFound?: true }

// displayVolumes merges live Docker volumes with any "ghost" volumes that are
// saved in selectedVolumes for this row but absent from the live discovery.
// Ghost volumes are appended at the bottom so the user can see and remove them.
// Discovered volumes are sorted alphabetically for stable ordering across refreshes.
function displayVolumes(rowKey: string): DisplayVolume[] {
  const selected = selectedVolumes.value[rowKey] ?? new Set<string>()
  const knownNames = new Set(agentVolumes.value.map(v => v.name))

  const ghosts: DisplayVolume[] = []
  for (const name of selected) {
    if (!knownNames.has(name)) {
      ghosts.push({ name, mountpoint: '', driver: '', notFound: true })
    }
  }

  // agentVolumes is already sorted alphabetically by fetchVolumes(); ghosts follow.
  return [...agentVolumes.value, ...ghosts]
}

// selectedVolumes maps field.key -> Set of selected volume names.
// Used for the multi-select UI when source type is docker-volume.
// On submit, each source with multiple selected volumes is expanded into
// separate source entries so the backend receives one path per entry.
const selectedVolumes = ref<Record<string, Set<string>>>({})

function getSelectedVolumes(key: string): Set<string> {
  if (!selectedVolumes.value[key]) {
    selectedVolumes.value[key] = new Set()
  }
  return selectedVolumes.value[key]!
}

function toggleVolume(key: string, name: string) {
  const set = getSelectedVolumes(key)
  if (set.has(name)) set.delete(name)
  else set.add(name)
  // Trigger reactivity — replace the set reference
  selectedVolumes.value = { ...selectedVolumes.value, [key]: new Set(set) }
}


async function fetchVolumes() {
  if (!agentValue.value) return
  agentVolumes.value = []
  volumesError.value = ''
  volumesLoading.value = true
  try {
    const res = await api<ApiResponse<VolumeInfo[]>>(`/api/v1/agents/${agentValue.value}/volumes`)
    agentVolumes.value = [...res.data].sort((a, b) => a.name.localeCompare(b.name))
  } catch (err: any) {
    const code = err?.data?.error?.code
    if (code === 'conflict') {
      volumesError.value = t('policySheet.volumeAgentOffline')
    } else if (code === 'docker_unavailable') {
      volumesError.value = t('policySheet.volumeDockerUnavailable')
    } else if (code === 'timeout') {
      volumesError.value = t('policySheet.volumeTimeout')
    } else {
      volumesError.value = t('policySheet.volumeLoadFailed')
    }
  } finally {
    volumesLoading.value = false
  }
}


// ---------------------------------------------------------------------------
// Zod schema
// ---------------------------------------------------------------------------

// The source types the server accepts (server/internal/policyutil). "command" backs up the stdout of a shell command via restic's
// --stdin-from-command (e.g. a pg_dump), instead of a filesystem path.
const SOURCE_TYPES = ['directory', 'docker-volume', 'command'] as const
type SourceTypeValue = typeof SOURCE_TYPES[number]

// commandSourceNameRe mirrors server/internal/api/source_validation.go's
// commandSourceNameRe: the name is interpolated into a restic retention tag
// and used as --stdin-filename.
const commandSourceNameRe = /^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/

// textLines splits a one-entry-per-line textarea into its entries: trimmed,
// without blank lines and "#" comments.
function textLines(text: string | undefined): string[] {
  return (text ?? '')
    .split('\n')
    .map(l => l.trim())
    .filter(l => l.length > 0 && !l.startsWith('#'))
}

// jsonLinesText is the reverse of textLines for a JSON array field of a policy.
function jsonLinesText(json: string | undefined): string {
  try {
    const arr = JSON.parse(json || '[]')
    return Array.isArray(arr) ? arr.join('\n') : ''
  } catch { return '' }
}

const sourceItemSchema = z.object({
  type: z.enum(SOURCE_TYPES),
  // path is required for directory; for docker-volume the selection lives in
  // selectedVolumes and path stays empty until serialisation. For command,
  // path holds the shell command itself.
  path: z.string().optional().default(''),
  // label is optional display text for directory/docker-volume, but is the
  // required source name for command (see commandSourceNameRe above).
  label: z.string().optional(),
}).superRefine((val, ctx) => {
  if (val.type === 'directory' && (!val.path || val.path.trim() === '')) {
    ctx.addIssue({ code: 'custom', path: ['path'], message: t('policySheet.validation.pathRequired') })
  }
  // Cosmetic only — the real enforcement is server- and agent-side (a path
  // starting with "-" would otherwise be parsed by restic as a flag).
  if (val.type === 'directory' && val.path.startsWith('-')) {
    ctx.addIssue({ code: 'custom', path: ['path'], message: t('policySheet.validation.pathNoDash') })
  }
  if (val.type === 'command') {
    if (!val.path || val.path.trim() === '') {
      ctx.addIssue({ code: 'custom', path: ['path'], message: t('policySheet.validation.commandRequired') })
    }
    // label is the source name: it becomes the restic retention tag suffix
    // and the filename inside the snapshot, so the server enforces this
    // charset too.
    if (!val.label || !commandSourceNameRe.test(val.label)) {
      ctx.addIssue({ code: 'custom', path: ['label'], message: t('policySheet.validation.sourceNameRequired') })
    }
  }
})

// The timeout is checked only on an enabled hook: a disabled one is hidden
// and never sent.
const hookFieldSchema = z.object({
  enabled: z.boolean(),
  name: z.string().optional(),
  command: z.string().optional(),
  args: z.array(z.string()).optional(),
  // Checked in superRefine. Not a z.union: @vee-validate/zod reads zod 3
  // union errors and fails on zod 4 ones.
  timeout_secs: z.unknown(),
}).superRefine((hook, ctx) => {
  if (!hook.enabled) return
  const result = integerInRange(0, MAX_HOOK_TIMEOUT_SECS).safeParse(hook.timeout_secs)
  if (!result.success) {
    ctx.addIssue({ code: 'custom', path: ['timeout_secs'], message: result.error.issues[0]!.message })
  }
})

const schema = z.object({
  name: z.string().min(1, { error: () => t('validation.nameRequired') }),
  agent_id: z.string().min(1, { error: () => t('policySheet.validation.agentRequired') }),
  enabled: z.boolean(),

  // Write-only — required on create, optional on edit (blank = keep existing).
  repo_password: z.string().optional(),
  repo_password_confirm: z.string().optional(),
  // When true (create only), the password is resolved server-side from the
  // selected destinations' own stored password instead of the fields above.
  use_destination_password: z.boolean(),

  schedule: z.string().min(1, { error: () => t('policySheet.validation.scheduleRequired') }),

  sources: z.array(sourceItemSchema).min(1, { error: () => t('policySheet.validation.sourceRequired') }),

  // Destination IDs in priority order (index 0 = priority 1).
  ordered_destination_ids: z.array(z.string()).min(1, { error: () => t('policySheet.validation.destinationRequired') }),

  hook_pre: hookFieldSchema,
  hook_post: hookFieldSchema,
  exclude_patterns_text: z.string().optional(),
  // "filename[:header]" per line. Mirrors validateExcludeIfPresent in
  // server/internal/api/policies.go: restic fails on an entry with no file name.
  exclude_if_present_text: z.string().optional().refine(
    v => textLines(v).every(l => !l.startsWith(':')),
    { error: () => t('policySheet.validation.excludeIfPresentName') },
  ),
  exclude_caches: z.boolean(),
  one_file_system: z.boolean(),

  resume_interrupted: z.boolean(),
  notify_on_success: z.enum(['inherit', 'always', 'never']),
  notify_on_failure: z.enum(['inherit', 'always', 'never']),
  healthcheck_url: z.string().trim().refine(v => v === '' || isHttpURL(v), { error: () => t('policySheet.validation.httpUrl') }),
  // Transfer rate limits, typed as an amount in a unit and sent in KiB/s.
  // 0 keeps the agent's default.
  limit_upload: integerInRange(0, MAX_RATE_LIMIT_KIB),
  limit_upload_unit: z.enum(['KiB', 'MiB']),
  limit_download: integerInRange(0, MAX_RATE_LIMIT_KIB),
  limit_download_unit: z.enum(['KiB', 'MiB']),
  stale_mode: z.enum(['auto', 'custom', 'off']),
  // Checked in superRefine, only for a custom limit.
  stale_hours: z.unknown(),
}).superRefine((data, ctx) => {
  // The amount's own rule allows MAX_RATE_LIMIT_KIB; in MiB/s the bound is
  // lower. Mirrors validateRateLimit on the server, which sees KiB/s.
  for (const dir of ['limit_upload', 'limit_download'] as const) {
    const factor = RATE_UNITS[data[`${dir}_unit`]]
    if (data[dir] * factor > MAX_RATE_LIMIT_KIB) {
      ctx.addIssue({
        code: 'custom',
        path: [dir],
        message: t('validation.wholeNumberBetween', { min: 0, max: MAX_RATE_LIMIT_KIB / factor }),
      })
    }
  }
  if (data.stale_mode === 'custom') {
    const result = staleHoursRule.safeParse(data.stale_hours)
    if (!result.success) ctx.addIssue({ code: 'custom', path: ['stale_hours'], message: result.error.issues[0]!.message })
  }
  // A docker-volume row keeps its ticked volumes outside the form values
  // (selectedVolumes); a name typed in the manual fallback input is its path.
  data.sources.forEach((s, idx) => {
    if (s.type !== 'docker-volume') return
    const ticked = selectedVolumes.value[String(idx)]?.size ?? 0
    if (ticked === 0 && !s.path.trim()) {
      ctx.addIssue({ code: 'custom', path: ['sources', idx, 'path'], message: t('policySheet.validation.volumeRequired') })
    }
  })
  if (!isEdit.value) {
    if (data.use_destination_password) {
      // Password resolved server-side from the selected destination(s).
    } else if (!data.repo_password || data.repo_password.length < MIN_REPO_PASSWORD_LENGTH) {
      ctx.addIssue({
        code: "custom",
        path: ['repo_password'],
        message: t('policySheet.validation.repositoryPasswordMin', { min: MIN_REPO_PASSWORD_LENGTH }),
      })
    }
    if (data.repo_password !== data.repo_password_confirm) {
      ctx.addIssue({
        code: "custom",
        path: ['repo_password_confirm'],
        message: t('validation.passwordsDoNotMatch'),
      })
    }
  }
})

type FormValues = z.infer<typeof schema>

// ---------------------------------------------------------------------------
// Form setup
// ---------------------------------------------------------------------------

const { handleSubmit, resetForm, setValues, errors, submitCount } = useForm<FormValues>({
  validationSchema: toTypedSchema(schema),
  initialValues: defaultValues(),
})

// sourceError returns the validation error of one field of source row idx.
// Source rows are a field array, so their errors are read from the form's
// error bag (keys like "sources[0].path") rather than from useField. The bag
// also holds the errors of the silent validation that follows resetForm, so
// they are shown only once the form has been submitted, like the other fields.
function sourceError(idx: number, field: 'path' | 'label'): string | undefined {
  if (submitCount.value === 0) return undefined
  return (errors.value as Record<string, string | undefined>)[`sources[${idx}].${field}`]
}

// General
const { value: nameValue, errorMessage: nameError } = useField<string>('name')
const { value: agentValue, errorMessage: agentError } = useField<string>('agent_id')

// The agent currently selected in the form — used to decide whether
// to show the Docker Volume option and to fetch volumes on demand.
// Updated when the user selects from the AsyncCombobox or when editing.
const selectedAgent = ref<Agent | null>(null)

function onAgentSelected(item: Record<string, unknown> | null) {
  selectedAgent.value = item as Agent | null
}

// When the agent selection changes, clear the cached volume list.
// It will be re-fetched on demand when the user opens a docker-volume source.
watch(
  () => agentValue.value,
  (newId) => {
    agentVolumes.value = []
    volumesError.value = ''
    selectedVolumes.value = {}
    // Auto-fetch if there's already a docker-volume source row
    if (newId && sourceFields.value.some(f => (f.value as any).type === 'docker-volume')) {
      fetchVolumes()
    }
  }
)

// Called when a source's type changes. Triggers a volume fetch if needed.
function onSourceTypeChange(idx: number, newType: string) {
  ; (sourceFields.value[idx]!.value as any).path = ''
  // Clear any previous volume selection for this row
  selectedVolumes.value = { ...selectedVolumes.value, [String(idx)]: new Set() }
  if (newType === 'docker-volume' && agentValue.value) {
    if (agentVolumes.value.length === 0 && !volumesLoading.value) {
      fetchVolumes()
    }
  }
}
const { value: enabledValue } = useField<boolean>('enabled')

// Repository password
const { value: repoPassValue, errorMessage: repoPassError } = useField<string>('repo_password')
const { value: repoPassConfirmValue, errorMessage: repoPassConfirmError } = useField<string>('repo_password_confirm')
const { value: useDestinationPasswordValue } = useField<boolean>('use_destination_password')
const showPassword = ref(false)

// Sources
const { fields: sourceFields, push: pushSource, remove: removeSource } =
  useFieldArray<z.infer<typeof sourceItemSchema>>('sources')

function addSource() {
  pushSource({ type: 'directory', path: '', label: '' })
}

function removeSourceRow(idx: number) {
  removeSource(idx)
  // Re-index selectedVolumes: shift keys > idx down by one and drop the removed key.
  const rebuilt: Record<string, Set<string>> = {}
  for (const [k, v] of Object.entries(selectedVolumes.value)) {
    const n = Number(k)
    if (n < idx) rebuilt[k] = v
    else if (n > idx) rebuilt[String(n - 1)] = v
    // n === idx is dropped
  }
  selectedVolumes.value = rebuilt
}

// Schedule
const { value: scheduleValue, errorMessage: scheduleError } = useField<string>('schedule')

const SCHEDULE_PRESETS = computed(() => [
  { label: t('policySheet.schedulePresets.everyHour'), value: '0 * * * *' },
  { label: t('policySheet.schedulePresets.dailyAt', { time: '02:00' }), value: '0 2 * * *' },
  { label: t('policySheet.schedulePresets.dailyAtMidnight'), value: '0 0 * * *' },
  { label: t('policySheet.schedulePresets.weeklySunday'), value: '0 2 * * 0' },
  { label: t('policySheet.schedulePresets.weeklyMonday'), value: '0 2 * * 1' },
  { label: t('policySheet.schedulePresets.monthly'), value: '0 2 1 * *' },
])

const selectedPreset = ref('')

function applyPreset(value: string) {
  scheduleValue.value = value
  selectedPreset.value = value
}

// Destinations
const { value: orderedDestIds, errorMessage: orderedDestIdsError } = useField<string[]>('ordered_destination_ids')

function toggleDest(id: string) {
  const arr = [...(orderedDestIds.value ?? [])]
  const idx = arr.indexOf(id)
  if (idx === -1) arr.push(id)
  else arr.splice(idx, 1)
  orderedDestIds.value = arr
}

function moveDestUp(index: number) {
  const arr = [...(orderedDestIds.value ?? [])]
  if (index === 0) return
  const tmp = arr[index - 1] as string
  arr[index - 1] = arr[index] as string
  arr[index] = tmp
  orderedDestIds.value = arr
}

function moveDestDown(index: number) {
  const arr = [...(orderedDestIds.value ?? [])]
  if (index >= arr.length - 1) return
  const tmp = arr[index] as string
  arr[index] = arr[index + 1] as string
  arr[index + 1] = tmp
  orderedDestIds.value = arr
}

function isDestSelected(id: string): boolean {
  return orderedDestIds.value?.includes(id) ?? false
}

function destPriority(id: string): number {
  return (orderedDestIds.value?.indexOf(id) ?? -1) + 1
}

function destByIdName(id: string): string {
  return availableDestinations.value.find(d => d.id === id)?.name ?? id
}

// A local destination is a path on the disk of whichever agent runs the backup:
// one set up for another agent sends this policy's backups to that path on its
// own machine. Only a warning, since the path can be a share mounted on both.
function isLocalElsewhere(dest: Destination): boolean {
  return dest.type === 'local' && isDestSelected(dest.id)
    && !!agentValue.value && !!dest.retention_agent_id && dest.retention_agent_id !== agentValue.value
}

// The "use the destination's password" option is only offered when every
// selected destination is known to have one on file — if the destinations
// disagree with each other, the server rejects the request with a clear
// error instead (the actual passwords never reach the browser, so that
// mismatch can't be detected here).
const canUseDestinationPassword = computed(() => {
  const ids = orderedDestIds.value ?? []
  if (ids.length === 0) return false
  return ids.every(id => availableDestinations.value.find(d => d.id === id)?.has_repo_password)
})

watch(canUseDestinationPassword, (can) => {
  if (!can) useDestinationPasswordValue.value = false
})

// Live "does this destination already have a repository, and does this
// password unlock it?" check. Reuses the read-only check-repo endpoint
// (restic snapshots/stats only — nothing is written) so a wrong manually
// entered password is caught immediately instead of at the first scheduled
// backup. Only runs on the manual-password path — when the reuse switch
// above is on, the DB-backed value is already correct and needs no agent
// round-trip.
type RepoCheckStatus = 'checking' | 'no_repo' | 'ok' | 'wrong_password' | 'unknown'
const repoCheckByDest = ref<Record<string, { status: RepoCheckStatus; message: string }>>({})

function repoCheckStatusLabel(destId: string): string {
  const check = repoCheckByDest.value[destId]
  if (!check) return ''
  switch (check.status) {
    case 'checking': return t('policySheet.repoCheckChecking')
    case 'no_repo': return t('policySheet.repoCheckNoRepo')
    case 'ok': return t('policySheet.repoCheckOk')
    case 'wrong_password': return check.message || t('policySheet.repoCheckWrongPassword')
    case 'unknown': return check.message || t('policySheet.repoCheckUnknown')
  }
}

async function runRepoChecks() {
  const ids = orderedDestIds.value ?? []
  const pwd = repoPassValue.value
  if (ids.length === 0 || !pwd || pwd.length < 8 || !agentValue.value) {
    repoCheckByDest.value = {}
    return
  }
  for (const id of ids) repoCheckByDest.value[id] = { status: 'checking', message: '' }
  await Promise.all(ids.map(async (id) => {
    try {
      const res = await api<ApiResponse<{ status: RepoCheckStatus; message: string }>>(
        `/api/v1/destinations/${id}/check-repo`,
        { method: 'POST', body: { agent_id: agentValue.value, repo_password: pwd } },
      )
      repoCheckByDest.value = { ...repoCheckByDest.value, [id]: { status: res.data.status, message: res.data.message } }
    } catch (e: any) {
      repoCheckByDest.value = { ...repoCheckByDest.value, [id]: { status: 'unknown', message: e?.data?.error?.message ?? t('policySheet.couldNotVerify') } }
    }
  }))
}

const debouncedRepoCheck = useDebounceFn(runRepoChecks, 500)
watch([orderedDestIds, repoPassValue, useDestinationPasswordValue], () => {
  if (isEdit.value || useDestinationPasswordValue.value) {
    repoCheckByDest.value = {}
    return
  }
  debouncedRepoCheck()
})

// Hooks
const { value: hookPreEnabled } = useField<boolean>('hook_pre.enabled')
const { value: hookPreName } = useField<string>('hook_pre.name')
const { value: hookPreCommand } = useField<string>('hook_pre.command')
const { value: hookPreArgs } = useField<string[]>('hook_pre.args')
const { value: hookPreTimeout, errorMessage: hookPreTimeoutError } = useField<number | string>('hook_pre.timeout_secs')

const { value: hookPostEnabled } = useField<boolean>('hook_post.enabled')
const { value: hookPostName } = useField<string>('hook_post.name')
const { value: hookPostCommand } = useField<string>('hook_post.command')
const { value: hookPostArgs } = useField<string[]>('hook_post.args')
const { value: hookPostTimeout, errorMessage: hookPostTimeoutError } = useField<number | string>('hook_post.timeout_secs')

function addHookPreArg() { hookPreArgs.value = [...(hookPreArgs.value ?? []), ''] }
function removeHookPreArg(idx: number) { hookPreArgs.value = (hookPreArgs.value ?? []).filter((_, i) => i !== idx) }
function updateHookPreArg(idx: number, val: string) {
  const arr = [...(hookPreArgs.value ?? [])]
  arr[idx] = val
  hookPreArgs.value = arr
}

function addHookPostArg() { hookPostArgs.value = [...(hookPostArgs.value ?? []), ''] }
function removeHookPostArg(idx: number) { hookPostArgs.value = (hookPostArgs.value ?? []).filter((_, i) => i !== idx) }
function updateHookPostArg(idx: number, val: string) {
  const arr = [...(hookPostArgs.value ?? [])]
  arr[idx] = val
  hookPostArgs.value = arr
}

const hooksOpen = ref(false)

// Exclude patterns and restic's other exclusion options
const { value: excludePatternsText } = useField<string>('exclude_patterns_text')
const { value: excludeIfPresentText, errorMessage: excludeIfPresentError } = useField<string>('exclude_if_present_text')
const { value: excludeCaches } = useField<boolean>('exclude_caches')
const { value: oneFileSystem } = useField<boolean>('one_file_system')

// Resume of backups interrupted by an agent disconnection.
const { value: resumeInterrupted } = useField<boolean>('resume_interrupted')

// Transfer rate limits of the policy's backups.
const { value: limitUpload, errorMessage: limitUploadError } = useField<number | ''>('limit_upload')
const { value: limitUploadUnit } = useField<RateUnit>('limit_upload_unit')
const { value: limitDownload, errorMessage: limitDownloadError } = useField<number | ''>('limit_download')
const { value: limitDownloadUnit } = useField<RateUnit>('limit_download_unit')
const RATE_UNIT_NAMES = Object.keys(RATE_UNITS) as RateUnit[]

// Per-policy override of the global notification toggles.
const { value: notifyOnSuccess } = useField<NotifyOverride>('notify_on_success')
const { value: notifyOnFailure } = useField<NotifyOverride>('notify_on_failure')
// Healthchecks.io ping URL (admin only) and its "Send test ping" state.
const { value: healthcheckURL, errorMessage: healthcheckURLError } = useField<string>('healthcheck_url')
const hcTestState = ref<'idle' | 'sending' | 'ok' | 'error'>('idle')
const hcTestError = ref('')
watch(healthcheckURL, () => { hcTestState.value = 'idle' })

async function sendTestPing() {
  hcTestState.value = 'sending'
  try {
    await api('/api/v1/policies/healthcheck/test', { method: 'POST', body: { url: (healthcheckURL.value ?? '').trim() } })
    hcTestState.value = 'ok'
  } catch (e: unknown) {
    hcTestError.value = apiErrorMessage(e, t('policySheet.testPingFailed'))
    hcTestState.value = 'error'
  }
}

// Staleness alert: no successful backup for too long.
const { value: staleModeValue } = useField<StaleMode>('stale_mode')
const { value: staleHoursValue, errorMessage: staleHoursError } = useField<number | string>('stale_hours')

const NOTIFY_OVERRIDE_OPTIONS: { value: NotifyOverride; labelKey: string }[] = [
  { value: 'inherit', labelKey: 'policySheet.notifyInherit' },
  { value: 'always', labelKey: 'policySheet.notifyAlways' },
  { value: 'never', labelKey: 'policySheet.notifyNever' },
]

// ---------------------------------------------------------------------------
// Reset / populate
// ---------------------------------------------------------------------------

function defaultValues(): FormValues {
  return {
    name: '',
    agent_id: '',
    enabled: true,
    repo_password: '',
    repo_password_confirm: '',
    use_destination_password: false,
    schedule: '0 2 * * *',
    sources: [{ type: 'directory', path: '', label: '' }],
    ordered_destination_ids: [],
    hook_pre: { enabled: false, name: '', command: '', args: [], timeout_secs: 30 },
    hook_post: { enabled: false, name: '', command: '', args: [], timeout_secs: 30 },
    exclude_patterns_text: '',
    exclude_if_present_text: '',
    exclude_caches: false,
    one_file_system: false,
    resume_interrupted: true,
    notify_on_success: 'inherit',
    notify_on_failure: 'inherit',
    healthcheck_url: '',
    limit_upload: 0,
    limit_upload_unit: 'KiB',
    limit_download: 0,
    limit_download_unit: 'KiB',
    stale_mode: 'auto' as StaleMode,
    stale_hours: 24 as number | string,
  }
}

watch(
  () => props.open,
  async (open) => {
    if (!open) {
      // Clear volume cache on close to avoid stale data next time.
      agentVolumes.value = []
      volumesError.value = ''
      selectedVolumes.value = {}
      selectedAgent.value = null
      destSearch.value = ''
      repoCheckByDest.value = {}
      return
    }

    selectedPreset.value = ''
    hooksOpen.value = false
    showPassword.value = false

    // Reset the form immediately with whatever data is already available so
    // the sheet never shows stale values from a previous session while the
    // async fetches are in flight. Edit and clone both pre-fill from a source
    // policy; clone additionally blanks the name/password (see populateForm).
    const source = props.policy ?? props.cloneFrom ?? null
    if (source) {
      populateForm(source, isClone.value)
    } else {
      resetForm({ values: defaultValues() })
      selectedPreset.value = '0 2 * * *'
    }

    // Load destinations and — when pre-filling — the full policy record and
    // selected agent details concurrently.
    const remoteDataPromise = loadRemoteData()

    if (source) {
      const [, fullRes, agentRes] = await Promise.allSettled([
        remoteDataPromise,
        api<ApiResponse<Policy>>(`/api/v1/policies/${source.id}`),
        source.agent_id
          ? api<ApiResponse<Agent>>(`/api/v1/agents/${source.agent_id}`)
          : Promise.resolve(null),
      ])

      // Populate selected agent to enable docker_available checks.
      if (agentRes.status === 'fulfilled' && agentRes.value) {
        selectedAgent.value = agentRes.value.data
      }

      // Re-populate with the complete record once both fetches are done.
      if (fullRes.status === 'fulfilled') {
        populateForm(fullRes.value.data, isClone.value)
      }
    } else {
      await remoteDataPromise
    }
  },
  { immediate: true }
)

// ---------------------------------------------------------------------------
// populateForm — fills the form from a Policy object.
// Called immediately on open with the list payload (fast, no destinations),
// then again once the full record arrives (adds destinations + volumes).
// ---------------------------------------------------------------------------

function populateForm(p: Policy, asClone = false) {
  let parsedSources: RawSource[] = []
  let parsedPreHook: RawHook | null = null
  let parsedPostHook: RawHook | null = null

  try {
    parsedSources = typeof p.sources === 'string' ? JSON.parse(p.sources) : (p.sources ?? [])
  } catch { /* fallback to empty */ }

  try {
    parsedPreHook = typeof p.hook_pre_backup === 'string' ? JSON.parse(p.hook_pre_backup) : null
  } catch { /* fallback to null */ }

  try {
    parsedPostHook = typeof p.hook_post_backup === 'string' ? JSON.parse(p.hook_post_backup) : null
  } catch { /* fallback to null */ }

  type RawHook = {name: string, command: string, args: string[], timeout_secs: number}

  // Re-group docker-volume entries that were expanded on save back into a
  // single source row per group. Two entries belong to the same group when
  // they are adjacent, share the same type "docker-volume", and have the
  // same label. directory entries are kept as-is (one entry = one row).
  type RawSource = { type: string; path: string; label?: string }
  const grouped: RawSource[] = []
  const volumesByRowIndex: Record<number, string[]> = {}

  for (const src of parsedSources) {
    if (src.type !== 'docker-volume') {
      grouped.push(src)
      continue
    }
    // Find an existing docker-volume row with the same label to merge into.
    let existingIdx = -1
    for (let i = grouped.length - 1; i >= 0; i--) {
      if (grouped[i]!.type === 'docker-volume' && (grouped[i]!.label ?? '') === (src.label ?? '')) {
        existingIdx = i
        break
      }
    }
    if (existingIdx !== -1) {
      // Merge into existing row — accumulate volume name.
      if (!volumesByRowIndex[existingIdx]) volumesByRowIndex[existingIdx] = []
      volumesByRowIndex[existingIdx]!.push(src.path)
    } else {
      // New row — record this as a new group.
      const newIdx = grouped.length
      grouped.push({ type: src.type, path: '', label: src.label ?? '' })
      volumesByRowIndex[newIdx] = [src.path]
    }
  }

  const mappedSources = grouped.map(s => ({
    type: s.type as SourceTypeValue,
    path: s.path ?? '',
    label: s.label ?? '',
  }))

  // Build the new selectedVolumes map indexed by source row position.
  const newSelectedVolumes: Record<string, Set<string>> = {}
  for (const [idxStr, names] of Object.entries(volumesByRowIndex)) {
    newSelectedVolumes[idxStr] = new Set(names)
  }
  selectedVolumes.value = newSelectedVolumes

  const preDestIds = (p.destinations ?? [])
    .sort((a, b) => a.priority - b.priority)
    .map(d => d.destination_id)

  setValues({
    // Clone starts from a suggested "Copy of …" name; the repo password is
    // never copied (blanked below) so the user must re-enter it.
    name: asClone ? t('policySheet.cloneName', { name: p.name }) : p.name,
    agent_id: p.agent_name ? p.agent_id : '',
    enabled: p.enabled,
    repo_password: '',
    repo_password_confirm: '',
    use_destination_password: false,
    schedule: p.schedule,
    sources: mappedSources.length > 0
      ? mappedSources
      : [{ type: 'directory', path: '', label: '' }],
    ordered_destination_ids: preDestIds,
    hook_pre: parsedPreHook === null ? { enabled: false, name: '', command: '', args: [], timeout_secs: 30 } : { enabled: true, ...parsedPreHook },
    hook_post: parsedPostHook === null ? { enabled: false, name: '', command: '', args: [], timeout_secs: 30 } : { enabled: true, ...parsedPostHook },
    exclude_patterns_text: jsonLinesText(p.exclude_patterns),
    exclude_if_present_text: jsonLinesText(p.exclude_if_present),
    exclude_caches: p.exclude_caches ?? false,
    one_file_system: p.one_file_system ?? false,
    // Policies created before this option existed report it as enabled.
    resume_interrupted: p.resume_interrupted ?? true,
    notify_on_success: p.notify_on_success,
    notify_on_failure: p.notify_on_failure,
    healthcheck_url: p.healthcheck_url ?? '',
    ...(() => {
      const up = splitRateKiB(p.limit_upload_kib ?? 0)
      const down = splitRateKiB(p.limit_download_kib ?? 0)
      return {
        limit_upload: up.amount,
        limit_upload_unit: up.unit,
        limit_download: down.amount,
        limit_download_unit: down.unit,
      }
    })(),
    stale_mode: staleMode(p.stale_after_hours),
    stale_hours: staleHours(p.stale_after_hours),
  } as unknown as FormValues)

  const match = SCHEDULE_PRESETS.value.find(s => s.value === p.schedule)
  selectedPreset.value = match?.value ?? ''

  // Pre-fetch volumes if any source row is docker-volume type.
  if (mappedSources.some(s => s.type === 'docker-volume') && p.agent_id) {
    fetchVolumes()
  }
}

// ---------------------------------------------------------------------------
// Submit
// ---------------------------------------------------------------------------

const submitError = ref<string | null>(null)
const submitting = ref(false)

/**
 * Converts a hook form section to a JSON string for the API.
 * Returns an empty string when the hook is disabled or has no command.
 */
function serialiseHook(hook: z.infer<typeof hookFieldSchema>): string {
  if (!hook.enabled || !hook.command) return ''
  return JSON.stringify({
    name: hook.name ?? '',
    command: hook.command,
    args: hook.args ?? [],
    timeout_secs: Number(hook.timeout_secs ?? 30),
  })
}

const onSubmit = handleSubmit(async (values) => {
  if (!isEdit.value && !values.use_destination_password) {
    const hasWrongPassword = Object.values(repoCheckByDest.value).some(c => c.status === 'wrong_password')
    if (hasWrongPassword) {
      submitError.value = t('policySheet.wrongPasswordSubmit')
      return
    }
  }

  submitting.value = true
  submitError.value = null

  try {
    const destinationsPayload = values.ordered_destination_ids.map((id, idx) => ({
      destination_id: id,
      priority: idx + 1,
    }))

    const body: Record<string, unknown> = {
      name: values.name,
      schedule: values.schedule,
      sources: JSON.stringify(
        values.sources.flatMap((s, idx) => {
          if (s.type !== 'docker-volume') return [s]
          const sel = selectedVolumes.value[String(idx)]
          if (!sel || sel.size === 0) return [{ ...s, path: s.path || '' }]
          // Expand each selected volume into its own source entry
          return Array.from(sel).map(name => ({ type: s.type, path: name, label: s.label ?? '' }))
        })
      ),
      hook_pre_backup: serialiseHook(values.hook_pre),
      hook_post_backup: serialiseHook(values.hook_post),
      exclude_patterns: JSON.stringify(textLines(values.exclude_patterns_text)),
      exclude_if_present: JSON.stringify(textLines(values.exclude_if_present_text)),
      exclude_caches: values.exclude_caches,
      one_file_system: values.one_file_system,
      resume_interrupted: values.resume_interrupted,
      notify_on_success: values.notify_on_success,
      notify_on_failure: values.notify_on_failure,
      limit_upload_kib: values.limit_upload * RATE_UNITS[values.limit_upload_unit],
      limit_download_kib: values.limit_download * RATE_UNITS[values.limit_download_unit],
      stale_after_hours: staleAfterHours(values.stale_mode, values.stale_hours as number | string),
    }
    // Admin only on the server. Non-admins leave it out, so editing or cloning
    // a policy whose URL an admin set doesn't get refused.
    if (authStore.isAdmin) body.healthcheck_url = values.healthcheck_url

    if (isEdit.value) {
      // PATCH: enabled, destinations, and agent (to allow reassignment). The
      // repository password cannot be changed after creation.
      body.enabled = values.enabled
      body.agent_id = values.agent_id
      body.destinations = destinationsPayload
    } else {
      // POST-only: agent, password (required unless resolved from the
      // destination), destinations
      body.agent_id = values.agent_id
      if (values.use_destination_password) {
        body.use_destination_password = true
      } else {
        body.repo_password = values.repo_password ?? ''
      }
      body.destinations = destinationsPayload
    }

    if (isEdit.value && props.policy) {
      await api(`/api/v1/policies/${props.policy.id}`, { method: 'PATCH', body })
    } else {
      const created = await api<ApiResponse<Policy>>('/api/v1/policies', { method: 'POST', body })
      // Create always enables the policy. A clone preserves the original's
      // enabled state, so disable it explicitly when cloning a disabled one.
      if (isClone.value && !values.enabled && created?.data?.id) {
        await api(`/api/v1/policies/${created.data.id}`, { method: 'PATCH', body: { enabled: false } })
      }
    }

    emit('update:open', false)
    emit('saved')
  } catch (e: any) {
    submitError.value = apiErrorMessage(e, t('policySheet.saveFailed'))
  } finally {
    submitting.value = false
  }
})

function onOpenChange(value: boolean) {
  if (!value) {
    submitError.value = null
  }
  emit('update:open', value)
}
</script>

<template>
  <Sheet :open="props.open" @update:open="onOpenChange">
    <SheetContent class="sm:max-w-2xl overflow-y-auto">
      <SheetHeader>
        <SheetTitle>{{ isEdit ? t('policySheet.editTitle') : isClone ? t('policySheet.cloneTitle') : t('policySheet.newTitle') }}</SheetTitle>
        <SheetDescription>
          {{ isEdit ? t('policySheet.editDescription') : isClone ? t('policySheet.cloneDescription') : t('policySheet.newDescription') }}
        </SheetDescription>
      </SheetHeader>

      <form class="py-6 px-4" novalidate @submit.prevent="onSubmit">
        <FieldGroup>

          <!-- Error banner -->
          <Transition enter-active-class="transition-all duration-200" enter-from-class="-translate-y-1 opacity-0"
            leave-active-class="transition-all duration-150" leave-to-class="-translate-y-1 opacity-0">
            <Alert v-if="submitError" variant="destructive">
              <AlertCircle class="size-4" />
              <AlertDescription>{{ submitError }}</AlertDescription>
            </Alert>
          </Transition>

          <!-- ══════════════════════════════════════════════════
                         1. GENERAL
                    ══════════════════════════════════════════════════ -->

          <!-- Name -->
          <Field>
            <FieldLabel for="policy-name">{{ t('policySheet.name') }}</FieldLabel>
            <Input id="policy-name" v-model="nameValue" :placeholder="t('policySheet.namePlaceholder')"
              autocomplete="off" data-bwignore data-1p-ignore data-lpignore="true"
              :class="nameError ? 'border-destructive focus-visible:ring-destructive/30' : ''" />
            <FieldError v-if="nameError">{{ nameError }}</FieldError>
          </Field>

          <!-- Agent -->
          <Field>
            <FieldLabel for="agent">{{ t('policySheet.agent') }}</FieldLabel>
            <AsyncCombobox
              endpoint="/api/v1/agents"
              :model-value="agentValue ?? ''"
              :initial-label="props.policy?.agent_name ?? props.cloneFrom?.agent_name"
              :placeholder="t('policySheet.selectAgent')"
              :class="agentError ? '[&_button]:border-destructive [&_button]:focus-visible:ring-destructive/30' : ''"
              @update:model-value="agentValue = $event"
              @update:item="onAgentSelected"
            />
            <FieldError v-if="agentError">{{ agentError }}</FieldError>
          </Field>

          <Separator />

          <!-- ══════════════════════════════════════════════════
                         2. SOURCES
                    ══════════════════════════════════════════════════ -->
          <div class="flex items-center justify-between">
            <p class="text-sm font-medium">{{ t('policySheet.sources') }}</p>
            <Button type="button" variant="outline" size="sm" @click="addSource">
              <Plus class="w-3.5 h-3.5" />
              {{ t('policySheet.addSource') }}
            </Button>
          </div>

          <div v-if="sourceFields.length === 0"
            class="rounded-md border border-dashed px-4 py-6 text-center text-sm text-muted-foreground">
            {{ t('policySheet.noSources') }}
          </div>
          <FieldError v-if="errors.sources">{{ errors.sources }}</FieldError>

          <div v-for="(field, idx) in sourceFields" :key="field.key" class="flex flex-col gap-3 rounded-md border p-3">
            <div class="flex items-center justify-between">
              <span class="text-xs font-medium text-muted-foreground">{{ t('policySheet.sourceNumber', { n: idx + 1 }) }}</span>
              <Button type="button" variant="ghost" size="icon"
                class="w-6 h-6 text-muted-foreground hover:text-destructive" @click="removeSourceRow(idx)">
                <Trash2 class="w-3.5 h-3.5" />
              </Button>
            </div>

            <!-- Type — full width -->
            <div class="flex flex-col gap-1.5">
              <Label :for="`source-type-${idx}`" class="text-sm">{{ t('policySheet.type') }}</Label>
              <Select :model-value="(field.value as any).type as string"
                @update:model-value="(v) => { (field.value as any).type = v as SourceTypeValue; onSourceTypeChange(idx, v as string) }">
                <SelectTrigger :id="`source-type-${idx}`" class="w-full">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="directory">{{ t('policySheet.directory') }}</SelectItem>
                  <SelectItem value="docker-volume"
                    :disabled="selectedAgent !== null && !selectedAgent.docker_available">
                    {{ t('policySheet.dockerVolume') }}
                    <span v-if="selectedAgent && !selectedAgent.docker_available"
                      class="text-xs text-muted-foreground ml-1">{{ t('policySheet.unavailable') }}</span>
                  </SelectItem>
                  <SelectItem value="command" :disabled="!authStore.isAdmin">
                    {{ t('policySheet.commandStdin') }}
                    <span v-if="!authStore.isAdmin" class="text-xs text-muted-foreground ml-1">{{ t('policySheet.adminsOnly') }}</span>
                  </SelectItem>
                </SelectContent>
              </Select>
            </div>

            <!-- Admin-only warning for command sources -->
            <Alert v-if="!authStore.isAdmin && (field.value as any).type === 'command'" variant="default"
              class="border-amber-200 bg-amber-50 dark:border-amber-800 dark:bg-amber-950/30">
              <AlertCircle class="h-4 w-4 text-amber-600 dark:text-amber-400" />
              <AlertDescription class="text-amber-800 dark:text-amber-300 text-xs">
                {{ t('policySheet.commandSourceWarning') }}
              </AlertDescription>
            </Alert>

            <!-- Label — full width -->
            <div class="flex flex-col gap-1.5">
              <Label :for="`source-label-${idx}`" class="text-sm">
                {{ (field.value as any).type === 'command' ? t('policySheet.name') : t('policySheet.label') }}
                <span v-if="(field.value as any).type !== 'command'" class="text-muted-foreground font-normal">{{ t('policySheet.optional') }}</span>
              </Label>
              <Input :id="`source-label-${idx}`" :model-value="(field.value as any).label as string" class="w-full"
                :disabled="!authStore.isAdmin && (field.value as any).type === 'command'"
                :placeholder="(field.value as any).type === 'command' ? t('policySheet.sourceNamePlaceholder') : t('policySheet.labelPlaceholder')"
                :class="sourceError(idx, 'label') ? 'border-destructive focus-visible:ring-destructive/30' : ''"
                @update:model-value="(field.value as any).label = $event" />
              <FieldError v-if="sourceError(idx, 'label')">{{ sourceError(idx, 'label') }}</FieldError>
            </div>

            <!-- Path / Volumes / Command — full width -->
            <div class="flex flex-col gap-1.5">
              <div class="flex items-center justify-between">
                <Label class="text-sm">
                  {{ (field.value as any).type === 'docker-volume' ? t('policySheet.volumes')
                    : (field.value as any).type === 'command' ? t('policySheet.command') : t('policySheet.path') }}
                </Label>
                <button v-if="(field.value as any).type === 'docker-volume' && agentValue" type="button"
                  class="flex items-center gap-1 text-xs text-muted-foreground hover:text-foreground transition-colors"
                  :disabled="volumesLoading" @click="fetchVolumes">
                  <RefreshCw class="w-3 h-3" :class="{ 'animate-spin': volumesLoading }" />
                  {{ t('policySheet.refresh') }}
                </button>
              </div>

              <!-- docker-volume -->
              <template v-if="(field.value as any).type === 'docker-volume'">

                <!-- Multi-select checklist: shown whenever there are volumes to display
                     (discovered volumes, ghost volumes saved in policy, or both).
                     Ghost volumes are volumes saved in the policy that Docker no longer
                     reports — they can still be deselected and removed from the policy. -->
                <template v-if="!volumesLoading && (agentVolumes.length > 0 || getSelectedVolumes(String(idx)).size > 0)">
                  <div class="flex flex-col gap-1 rounded-md border p-2">
                    <label v-for="vol in displayVolumes(String(idx))" :key="vol.name"
                      class="flex items-center gap-2.5 rounded px-2 py-1.5 cursor-pointer hover:bg-muted/50 transition-colors">
                      <div class="w-4 h-4 rounded border shrink-0 flex items-center justify-center transition-colors"
                        :class="getSelectedVolumes(String(idx)).has(vol.name)
                          ? 'bg-primary border-primary'
                          : 'border-muted-foreground/40'">
                        <svg v-if="getSelectedVolumes(String(idx)).has(vol.name)"
                          class="w-2.5 h-2.5 text-primary-foreground" viewBox="0 0 10 10" fill="none">
                          <path d="M1.5 5l2.5 2.5 4.5-4.5" stroke="currentColor" stroke-width="1.5"
                            stroke-linecap="round" stroke-linejoin="round" />
                        </svg>
                      </div>
                      <input type="checkbox" class="sr-only" :checked="getSelectedVolumes(String(idx)).has(vol.name)"
                        @change="toggleVolume(String(idx), vol.name)" />
                      <span class="font-mono text-sm truncate max-w-[60%]">{{ vol.name }}</span>
                      <!-- Ghost volume: saved in policy but not found in Docker -->
                      <span v-if="vol.notFound"
                        class="text-xs text-orange-500 dark:text-orange-400 ml-auto shrink-0 flex items-center gap-1">
                        <AlertTriangle class="size-3" /> {{ t('policySheet.notFound') }}
                      </span>
                      <span v-else class="text-xs text-muted-foreground ml-auto shrink-0">{{ vol.driver }}</span>
                    </label>
                  </div>
                  <!-- Error notice shown alongside the list (e.g. refresh failed but saved volumes still visible) -->
                  <p v-if="volumesError" class="text-xs text-destructive">
                    {{ volumesError }}.
                    <button type="button" class="underline hover:no-underline" @click="fetchVolumes">{{ t('policySheet.retry') }}</button>
                  </p>
                  <p v-if="getSelectedVolumes(String(idx)).size === 0" class="text-xs text-muted-foreground">
                    {{ t('policySheet.selectAtLeastOneVolume') }}
                  </p>
                </template>

                <!-- Loading / error / no agent state (shown only when list is empty) -->
                <template v-else>
                  <div v-if="volumesLoading" class="flex items-center gap-2 text-sm text-muted-foreground py-2">
                    <Loader2 class="size-4 animate-spin" />
                    {{ t('policySheet.loadingVolumes') }}
                  </div>
                  <template v-else>
                    <p v-if="volumesError" class="text-xs text-destructive">
                      {{ volumesError }}.
                      <button type="button" class="underline hover:no-underline" @click="fetchVolumes">{{ t('policySheet.retry') }}</button>
                      {{ t('policySheet.orEnterNames') }}
                    </p>
                    <p v-else-if="!agentValue" class="text-xs text-muted-foreground">
                      {{ t('policySheet.selectAgentFirst') }}
                    </p>
                    <!-- Manual fallback input (always shown when no list) -->
                    <Input :id="`source-path-${idx}`" :model-value="(field.value as any).path as string"
                      class="font-mono w-full" :placeholder="t('policySheet.volumePlaceholder')"
                      @update:model-value="(field.value as any).path = $event" />
                  </template>
                </template>
              </template>

              <!-- command: shell command whose stdout is streamed into restic -->
              <template v-else-if="(field.value as any).type === 'command'">
                <Input :id="`source-path-${idx}`" :model-value="(field.value as any).path as string"
                  class="font-mono w-full" :placeholder="t('policySheet.commandPlaceholder')"
                  :disabled="!authStore.isAdmin"
                  :class="sourceError(idx, 'path') ? 'border-destructive focus-visible:ring-destructive/30' : ''"
                  @update:model-value="(field.value as any).path = $event" />
                <p class="text-xs text-muted-foreground">
                  {{ t('policySheet.commandHelp') }}
                </p>
              </template>

              <!-- directory: plain path input -->
              <template v-else>
                <Input :id="`source-path-${idx}`" :model-value="(field.value as any).path as string"
                  class="font-mono w-full" :placeholder="t('policySheet.pathPlaceholder')"
                  :class="sourceError(idx, 'path') ? 'border-destructive focus-visible:ring-destructive/30' : ''"
                  @update:model-value="(field.value as any).path = $event" />
              </template>
              <FieldError v-if="sourceError(idx, 'path')">{{ sourceError(idx, 'path') }}</FieldError>
            </div>
          </div>

          <Separator />

          <!-- ══════════════════════════════════════════════════
                         3. SCHEDULE
                    ══════════════════════════════════════════════════ -->
          <p class="text-sm font-medium">{{ t('policySheet.schedule') }}</p>

          <!-- Preset buttons -->
          <div class="flex flex-wrap gap-1.5">
            <button v-for="preset in SCHEDULE_PRESETS" :key="preset.value" type="button"
              class="rounded-full border px-2.5 py-0.5 text-xs transition-colors" :class="selectedPreset === preset.value
                ? 'border-primary bg-primary text-primary-foreground'
                : 'border-border hover:border-primary/50 hover:bg-muted'" @click="applyPreset(preset.value)">
              {{ preset.label }}
            </button>
          </div>

          <Field>
            <FieldLabel for="schedule">{{ t('policySheet.cronExpression') }}</FieldLabel>
            <Input id="schedule" v-model="scheduleValue" class="font-mono" placeholder="0 2 * * *"
              :class="scheduleError ? 'border-destructive focus-visible:ring-destructive/30' : ''" />
            <FieldError v-if="scheduleError">{{ scheduleError }}</FieldError>
            <CronHint v-else :expression="scheduleValue" />
          </Field>

          <Separator />

          <!-- ══════════════════════════════════════════════════
                         4. DESTINATIONS
                    ══════════════════════════════════════════════════ -->
          <p class="text-sm font-medium">{{ t('policySheet.destinations') }}</p>
          <p class="text-muted-foreground text-xs -mt-3">
            {{ t('policySheet.destinationsHelp') }}
          </p>

          <!-- Destination search -->
          <div class="relative">
            <Search class="absolute left-2.5 top-1/2 -translate-y-1/2 size-3.5 text-muted-foreground pointer-events-none" />
            <Input v-model="destSearch" class="pl-8 h-8 text-sm" :placeholder="t('policySheet.searchDestinations')"
              autocomplete="off" data-bwignore data-1p-ignore data-lpignore="true" />
          </div>

          <div v-if="availableDestinations.length === 0 && !loadingData"
            class="rounded-md border border-dashed px-4 py-6 text-center text-sm text-muted-foreground">
            {{ destSearch ? t('policySheet.noMatchingDestinations') : t('policySheet.noAvailableDestinations') }}
          </div>

          <div v-else class="flex flex-col gap-1">
            <div v-for="dest in availableDestinations" :key="dest.id"
              class="flex items-center justify-between rounded-md border px-3 py-2 cursor-pointer transition-colors"
              :class="isDestSelected(dest.id) ? 'border-primary/50 bg-primary/5' : 'hover:bg-muted/50'"
              @click="toggleDest(dest.id)">
              <div class="flex items-center gap-2.5">
                <!-- Custom checkbox indicator -->
                <div class="w-4 h-4 rounded border flex items-center justify-center shrink-0 transition-colors"
                  :class="isDestSelected(dest.id) ? 'bg-primary border-primary' : 'border-muted-foreground/40'">
                  <svg v-if="isDestSelected(dest.id)" class="w-2.5 h-2.5 text-primary-foreground" viewBox="0 0 10 10"
                    fill="none">
                    <path d="M1.5 5l2.5 2.5 4.5-4.5" stroke="currentColor" stroke-width="1.5" stroke-linecap="round"
                      stroke-linejoin="round" />
                  </svg>
                </div>
                <div>
                  <p class="text-sm font-medium leading-none">{{ dest.name }}</p>
                  <p class="text-xs text-muted-foreground mt-0.5">{{ dest.type }}</p>
                  <!-- Retention now lives on the destination (issue #130) —
                       a destination used by other policies shares one
                       retention configuration with them, informational only. -->
                  <p v-if="dest.policy_count > 0" class="text-xs text-muted-foreground mt-0.5">
                    {{ t('policySheet.alreadyUsedBy', dest.policy_count, { named: { n: dest.policy_count } }) }}
                  </p>
                  <p v-if="isLocalElsewhere(dest)" data-testid="local-elsewhere"
                    class="text-xs text-amber-700 dark:text-amber-400 mt-1">
                    {{ t('policySheet.localElsewhere', { agent: dest.retention_agent_name }) }}
                  </p>
                </div>
              </div>
              <Badge v-if="isDestSelected(dest.id)" variant="outline" class="text-xs tabular-nums">
                #{{ destPriority(dest.id) }}
              </Badge>
            </div>
          </div>

          <!-- Priority order list — shown only when ≥1 destination is selected -->
          <div v-if="orderedDestIds && orderedDestIds.length > 0" class="flex flex-col gap-1">
            <p class="text-xs font-medium text-muted-foreground">{{ t('policySheet.priorityOrder') }}</p>
            <div v-for="(id, idx) in orderedDestIds" :key="id"
              class="flex items-center gap-2 rounded-md bg-muted/50 px-3 py-1.5">
              <span class="text-xs font-mono text-muted-foreground w-5 shrink-0">{{ idx + 1 }}.</span>
              <span class="text-sm flex-1">{{ destByIdName(id) }}</span>
              <div class="flex gap-0.5">
                <Button type="button" variant="ghost" size="icon" class="w-6 h-6" :disabled="idx === 0"
                  @click.stop="moveDestUp(idx)">
                  <ChevronUp class="w-3.5 h-3.5" />
                </Button>
                <Button type="button" variant="ghost" size="icon" class="w-6 h-6"
                  :disabled="idx === orderedDestIds.length - 1" @click.stop="moveDestDown(idx)">
                  <ChevronDown class="w-3.5 h-3.5" />
                </Button>
              </div>
            </div>
          </div>
          <FieldError v-if="orderedDestIdsError">{{ orderedDestIdsError }}</FieldError>

          <Separator />

          <!-- ══════════════════════════════════════════════════
                         5. REPOSITORY PASSWORD (create only)
                    ══════════════════════════════════════════════════ -->
          <template v-if="!isEdit">
            <p class="text-sm font-medium">{{ t('policySheet.repositoryPassword') }}</p>
            <p class="text-muted-foreground text-xs -mt-3">
              {{ t('policySheet.repositoryPasswordHelp') }}
            </p>

            <!-- Selected destination(s) already have a password on file (imported
                 from a pre-existing repository) — offer to reuse it instead of
                 asking the user to retype a secret the server already has. -->
            <div v-if="canUseDestinationPassword" class="flex items-center justify-between gap-4">
              <div>
                <p class="text-sm font-medium">{{ t('policySheet.useExistingPassword') }}</p>
                <p class="text-muted-foreground text-xs">
                  {{ t('policySheet.useExistingPasswordHelp') }}
                </p>
              </div>
              <Switch :model-value="useDestinationPasswordValue"
                @update:model-value="useDestinationPasswordValue = $event" />
            </div>

            <template v-if="!useDestinationPasswordValue">
            <Field>
              <FieldLabel for="repo_password">{{ t('policySheet.password') }} <span class="text-destructive">*</span></FieldLabel>
              <div class="relative">
                <Input id="repo_password" v-model="repoPassValue" :type="showPassword ? 'text' : 'password'"
                  autocomplete="new-password" :placeholder="t('policySheet.passwordPlaceholder')"
                  :class="['pr-10', repoPassError ? 'border-destructive focus-visible:ring-destructive/30' : '']" />
                <button type="button"
                  class="absolute right-3 top-1/2 -translate-y-1/2 text-muted-foreground hover:text-foreground transition-colors"
                  @click="showPassword = !showPassword">
                  <EyeOff v-if="showPassword" class="size-4" />
                  <Eye v-else class="size-4" />
                </button>
              </div>
              <FieldError v-if="repoPassError">{{ repoPassError }}</FieldError>
            </Field>

            <Field>
              <FieldLabel for="repo_password_confirm">{{ t('policySheet.confirmPassword') }} <span class="text-destructive">*</span>
              </FieldLabel>
              <Input id="repo_password_confirm" v-model="repoPassConfirmValue"
                :type="showPassword ? 'text' : 'password'" autocomplete="new-password" :placeholder="t('policySheet.repeatPassword')"
                :class="repoPassConfirmError ? 'border-destructive focus-visible:ring-destructive/30' : ''" />
              <FieldError v-if="repoPassConfirmError">{{ repoPassConfirmError }}</FieldError>
            </Field>
            </template>

            <!-- Live existing-repository check (manual password entry only) —
                 catches a wrong password at create time instead of at the
                 first scheduled backup. -->
            <div v-if="!useDestinationPasswordValue && Object.keys(repoCheckByDest).length" class="flex flex-col gap-1">
              <template v-for="destId in orderedDestIds" :key="destId">
                <p v-if="repoCheckByDest[destId]" class="text-xs flex items-center gap-1.5" :class="{
                  'text-muted-foreground': repoCheckByDest[destId].status === 'checking' || repoCheckByDest[destId].status === 'no_repo',
                  'text-emerald-600 dark:text-emerald-400': repoCheckByDest[destId].status === 'ok',
                  'text-destructive': repoCheckByDest[destId].status === 'wrong_password',
                  'text-amber-600 dark:text-amber-400': repoCheckByDest[destId].status === 'unknown',
                }">
                  <Loader2 v-if="repoCheckByDest[destId].status === 'checking'" class="size-3 animate-spin shrink-0" />
                  <AlertCircle v-else-if="repoCheckByDest[destId].status === 'wrong_password'" class="size-3 shrink-0" />
                  <AlertTriangle v-else-if="repoCheckByDest[destId].status === 'unknown'" class="size-3 shrink-0" />
                  <span>{{ destByIdName(destId) }}: {{ repoCheckStatusLabel(destId) }}</span>
                </p>
              </template>
            </div>

            <Separator />
          </template>

          <!-- ══════════════════════════════════════════════════
                         6. HOOKS (collapsible)
                    ══════════════════════════════════════════════════ -->
          <Collapsible v-model:open="hooksOpen">
            <CollapsibleTrigger as-child>
              <button type="button"
                class="flex w-full items-center justify-between text-sm font-medium hover:text-foreground/80 transition-colors">
                <span>
                  {{ t('policySheet.hooks') }}
                  <span class="text-muted-foreground font-normal">{{ t('policySheet.hooksOptional') }}</span>
                </span>
                <ChevronRight class="w-4 h-4 text-muted-foreground transition-transform duration-200"
                  :class="hooksOpen ? 'rotate-90' : ''" />
              </button>
            </CollapsibleTrigger>

            <CollapsibleContent>
              <div class="flex flex-col gap-4 mt-4">

                <!-- Admin-only warning -->
                <Alert v-if="!authStore.isAdmin" variant="default" class="border-amber-200 bg-amber-50 dark:border-amber-800 dark:bg-amber-950/30">
                  <AlertCircle class="h-4 w-4 text-amber-600 dark:text-amber-400" />
                  <AlertDescription class="text-amber-800 dark:text-amber-300 text-xs">
                    {{ t('policySheet.hookWarning') }}
                  </AlertDescription>
                </Alert>

                <!-- Pre-backup hook -->
                <div class="rounded-md border p-3 flex flex-col gap-3">
                  <div class="flex items-center justify-between">
                    <p class="text-sm font-medium">{{ t('policySheet.preBackup') }}</p>
                    <Switch :model-value="hookPreEnabled ?? false"
                      :disabled="!authStore.isAdmin"
                      @update:model-value="(v: boolean) => hookPreEnabled = v" />
                  </div>
                  <template v-if="hookPreEnabled">
                    <div class="grid grid-cols-2 gap-3">
                      <div class="flex flex-col gap-1.5">
                        <Label for="hook-pre-name" class="text-sm">{{ t('policySheet.name') }}</Label>
                        <Input id="hook-pre-name" v-model="hookPreName" :placeholder="t('policySheet.hookNameStop')" :disabled="!authStore.isAdmin" />
                      </div>
                      <div class="flex flex-col gap-1.5">
                        <Label for="hook-pre-timeout" class="text-sm">{{ t('policySheet.timeout') }}</Label>
                        <Input id="hook-pre-timeout" v-model="hookPreTimeout" type="number" min="0"
                          :max="MAX_HOOK_TIMEOUT_SECS" :disabled="!authStore.isAdmin"
                          :class="hookPreTimeoutError ? 'border-destructive focus-visible:ring-destructive/30' : ''" />
                        <p class="text-xs text-muted-foreground">{{ t('policySheet.timeoutHelp') }}</p>
                        <FieldError v-if="hookPreTimeoutError">{{ hookPreTimeoutError }}</FieldError>
                      </div>
                    </div>
                    <div class="flex flex-col gap-1.5">
                      <Label for="hook-pre-cmd" class="text-sm">{{ t('policySheet.command') }}</Label>
                      <Input id="hook-pre-cmd" v-model="hookPreCommand" class="font-mono" :placeholder="t('policySheet.hookCommandPlaceholder')" :disabled="!authStore.isAdmin" />
                    </div>
                    <div class="flex flex-col gap-1.5">
                      <div class="flex items-center justify-between">
                        <Label class="text-sm">{{ t('policySheet.arguments') }}</Label>
                        <Button type="button" variant="outline" size="sm" :disabled="!authStore.isAdmin"
                          @click="addHookPreArg">
                          <Plus class="w-3 h-3" />
                          {{ t('policySheet.add') }}
                        </Button>
                      </div>
                      <p v-if="!hookPreArgs || hookPreArgs.length === 0"
                        class="text-xs text-muted-foreground">
                        {{ t('policySheet.noArguments') }}
                      </p>
                      <div v-for="(arg, argIdx) in (hookPreArgs ?? [])" :key="argIdx"
                        class="flex items-center gap-2">
                        <Input :model-value="arg" class="font-mono flex-1"
                          :placeholder="t('policySheet.argPlaceholder', { n: argIdx + 1 })" :disabled="!authStore.isAdmin"
                          @update:model-value="updateHookPreArg(argIdx, String($event))" />
                        <Button type="button" variant="ghost" size="icon"
                          class="w-6 h-6 shrink-0 text-muted-foreground hover:text-destructive"
                          :disabled="!authStore.isAdmin" @click="removeHookPreArg(argIdx)">
                          <Trash2 class="w-3.5 h-3.5" />
                        </Button>
                      </div>
                    </div>
                  </template>
                </div>

                <!-- Post-backup hook -->
                <div class="rounded-md border p-3 flex flex-col gap-3">
                  <div class="flex items-center justify-between">
                    <p class="text-sm font-medium">{{ t('policySheet.postBackup') }}</p>
                    <Switch :model-value="hookPostEnabled ?? false"
                      :disabled="!authStore.isAdmin"
                      @update:model-value="(v: boolean) => hookPostEnabled = v" />
                  </div>
                  <template v-if="hookPostEnabled">
                    <div class="grid grid-cols-2 gap-3">
                      <div class="flex flex-col gap-1.5">
                        <Label for="hook-post-name" class="text-sm">{{ t('policySheet.name') }}</Label>
                        <Input id="hook-post-name" v-model="hookPostName" :placeholder="t('policySheet.hookNameStart')" :disabled="!authStore.isAdmin" />
                      </div>
                      <div class="flex flex-col gap-1.5">
                        <Label for="hook-post-timeout" class="text-sm">{{ t('policySheet.timeout') }}</Label>
                        <Input id="hook-post-timeout" v-model="hookPostTimeout" type="number" min="0"
                          :max="MAX_HOOK_TIMEOUT_SECS" :disabled="!authStore.isAdmin"
                          :class="hookPostTimeoutError ? 'border-destructive focus-visible:ring-destructive/30' : ''" />
                        <p class="text-xs text-muted-foreground">{{ t('policySheet.timeoutHelp') }}</p>
                        <FieldError v-if="hookPostTimeoutError">{{ hookPostTimeoutError }}</FieldError>
                      </div>
                    </div>
                    <div class="flex flex-col gap-1.5">
                      <Label for="hook-post-cmd" class="text-sm">{{ t('policySheet.command') }}</Label>
                      <Input id="hook-post-cmd" v-model="hookPostCommand" class="font-mono" :placeholder="t('policySheet.hookCommandPlaceholder')" :disabled="!authStore.isAdmin" />
                    </div>
                    <div class="flex flex-col gap-1.5">
                      <div class="flex items-center justify-between">
                        <Label class="text-sm">{{ t('policySheet.arguments') }}</Label>
                        <Button type="button" variant="outline" size="sm" :disabled="!authStore.isAdmin"
                          @click="addHookPostArg">
                          <Plus class="w-3 h-3" />
                          {{ t('policySheet.add') }}
                        </Button>
                      </div>
                      <p v-if="!hookPostArgs || hookPostArgs.length === 0"
                        class="text-xs text-muted-foreground">
                        {{ t('policySheet.noArguments') }}
                      </p>
                      <div v-for="(arg, argIdx) in (hookPostArgs ?? [])" :key="argIdx"
                        class="flex items-center gap-2">
                        <Input :model-value="arg" class="font-mono flex-1"
                          :placeholder="t('policySheet.argPlaceholder', { n: argIdx + 1 })" :disabled="!authStore.isAdmin"
                          @update:model-value="updateHookPostArg(argIdx, String($event))" />
                        <Button type="button" variant="ghost" size="icon"
                          class="w-6 h-6 shrink-0 text-muted-foreground hover:text-destructive"
                          :disabled="!authStore.isAdmin" @click="removeHookPostArg(argIdx)">
                          <Trash2 class="w-3.5 h-3.5" />
                        </Button>
                      </div>
                    </div>
                  </template>
                </div>

              </div>
            </CollapsibleContent>
          </Collapsible>

          <!-- Exclude Patterns -->
          <Separator />
          <div class="space-y-2">
            <div>
              <p class="text-sm font-medium">{{ t('policySheet.excludePatterns') }}</p>
              <p class="text-muted-foreground text-xs">
                {{ t('policySheet.excludeHelp') }}
              </p>
            </div>
            <textarea
              id="exclude-patterns"
              v-model="excludePatternsText"
              rows="4"
              placeholder="*.log&#10;**/.cache&#10;/tmp"
              class="border-input bg-background placeholder:text-muted-foreground focus-visible:ring-ring flex w-full rounded-md border px-3 py-2 text-sm shadow-sm focus-visible:outline-none focus-visible:ring-1 font-mono"
            />
          </div>
          <div class="space-y-2">
            <div>
              <p class="text-sm font-medium">{{ t('policySheet.excludeIfPresent') }}</p>
              <p class="text-muted-foreground text-xs">
                {{ t('policySheet.excludeIfPresentHelp') }}
              </p>
            </div>
            <textarea
              id="exclude-if-present"
              v-model="excludeIfPresentText"
              rows="2"
              placeholder=".nobackup"
              :class="['border-input bg-background placeholder:text-muted-foreground focus-visible:ring-ring flex w-full rounded-md border px-3 py-2 text-sm shadow-sm focus-visible:outline-none focus-visible:ring-1 font-mono',
                excludeIfPresentError ? 'border-destructive focus-visible:ring-destructive/30' : '']"
            />
            <FieldError v-if="excludeIfPresentError">{{ excludeIfPresentError }}</FieldError>
          </div>
          <div class="flex items-center justify-between gap-4">
            <div>
              <p class="text-sm font-medium">{{ t('policySheet.excludeCaches') }}</p>
              <p class="text-muted-foreground text-xs">
                {{ t('policySheet.excludeCachesHelp') }}
              </p>
            </div>
            <Switch id="exclude-caches" :model-value="excludeCaches ?? false"
              @update:model-value="excludeCaches = $event" />
          </div>
          <div class="flex items-center justify-between gap-4">
            <div>
              <p class="text-sm font-medium">{{ t('policySheet.oneFileSystem') }}</p>
              <p class="text-muted-foreground text-xs">
                {{ t('policySheet.oneFileSystemHelp') }}
              </p>
            </div>
            <Switch id="one-file-system" :model-value="oneFileSystem ?? false"
              @update:model-value="oneFileSystem = $event" />
          </div>

          <!-- Resume interrupted backups -->
          <Separator />
          <div class="flex items-center justify-between gap-4">
            <div>
              <p class="text-sm font-medium">{{ t('policySheet.resumeInterrupted') }}</p>
              <p class="text-muted-foreground text-xs">
                {{ t('policySheet.resumeHelp') }}
              </p>
            </div>
            <Switch :model-value="resumeInterrupted ?? true"
              @update:model-value="resumeInterrupted = $event" />
          </div>

          <!-- Transfer rate limits -->
          <Separator />
          <div class="space-y-3">
            <div>
              <p class="text-sm font-medium">{{ t('policySheet.bandwidth') }}</p>
              <p class="text-muted-foreground text-xs">
                {{ t('policySheet.bandwidthHelp') }}
              </p>
            </div>
            <div class="space-y-1.5">
              <div class="flex items-center justify-between gap-4">
                <Label for="limit-upload" class="text-sm font-normal">{{ t('policySheet.uploadLimit') }}</Label>
                <div class="flex gap-2">
                  <Input id="limit-upload" v-model="limitUpload" type="number" min="0" class="w-28"
                    :class="limitUploadError ? 'border-destructive focus-visible:ring-destructive/30' : ''" />
                  <Select :model-value="limitUploadUnit" @update:model-value="limitUploadUnit = $event as RateUnit">
                    <SelectTrigger id="limit-upload-unit" class="w-24">
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem v-for="u in RATE_UNIT_NAMES" :key="u" :value="u">
                        {{ t('policySheet.rateUnit', { unit: u }) }}
                      </SelectItem>
                    </SelectContent>
                  </Select>
                </div>
              </div>
              <FieldError v-if="limitUploadError">{{ limitUploadError }}</FieldError>
            </div>
            <div class="space-y-1.5">
              <div class="flex items-center justify-between gap-4">
                <Label for="limit-download" class="text-sm font-normal">{{ t('policySheet.downloadLimit') }}</Label>
                <div class="flex gap-2">
                  <Input id="limit-download" v-model="limitDownload" type="number" min="0" class="w-28"
                    :class="limitDownloadError ? 'border-destructive focus-visible:ring-destructive/30' : ''" />
                  <Select :model-value="limitDownloadUnit" @update:model-value="limitDownloadUnit = $event as RateUnit">
                    <SelectTrigger id="limit-download-unit" class="w-24">
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem v-for="u in RATE_UNIT_NAMES" :key="u" :value="u">
                        {{ t('policySheet.rateUnit', { unit: u }) }}
                      </SelectItem>
                    </SelectContent>
                  </Select>
                </div>
              </div>
              <FieldError v-if="limitDownloadError">{{ limitDownloadError }}</FieldError>
            </div>
          </div>

          <!-- Per-policy notification override -->
          <Separator />
          <div class="space-y-3">
            <div>
              <p class="text-sm font-medium">{{ t('policySheet.notifications') }}</p>
              <p class="text-muted-foreground text-xs">
                {{ t('policySheet.notificationsHelp') }}
              </p>
            </div>
            <div class="flex items-center justify-between gap-4">
              <p class="text-sm">{{ t('policySheet.onSuccess') }}</p>
              <Select :model-value="notifyOnSuccess" @update:model-value="notifyOnSuccess = $event as NotifyOverride">
                <SelectTrigger class="w-48">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem v-for="o in NOTIFY_OVERRIDE_OPTIONS" :key="o.value" :value="o.value">
                    {{ t(o.labelKey) }}
                  </SelectItem>
                </SelectContent>
              </Select>
            </div>
            <div class="flex items-center justify-between gap-4">
              <p class="text-sm">{{ t('policySheet.onFailure') }}</p>
              <Select :model-value="notifyOnFailure" @update:model-value="notifyOnFailure = $event as NotifyOverride">
                <SelectTrigger class="w-48">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem v-for="o in NOTIFY_OVERRIDE_OPTIONS" :key="o.value" :value="o.value">
                    {{ t(o.labelKey) }}
                  </SelectItem>
                </SelectContent>
              </Select>
            </div>
          </div>

          <Separator />

          <!-- Staleness alert -->
          <StaleAlertField id="policy-stale" v-model:mode="staleModeValue" v-model:hours="staleHoursValue"
            :label="t('policySheet.staleAlert')" :help="t('policySheet.staleAlertHelp')"
            :limit-hours="isEdit && props.policy?.stale_after_hours === -1 ? props.policy?.stale_limit_hours : undefined"
            :error="staleHoursError" />

          <Separator />

          <!-- Healthchecks.io -->
          <Field>
            <div>
              <p class="text-sm font-medium">{{ t('policySheet.healthchecks') }}</p>
              <p class="text-muted-foreground text-xs">
                {{ t('policySheet.healthchecksHelp') }}
              </p>
            </div>
            <div class="flex gap-2">
              <Input id="policy-healthcheck-url" v-model="healthcheckURL" placeholder="https://hc-ping.com/your-uuid"
                autocomplete="off" data-bwignore data-1p-ignore data-lpignore="true"
                :disabled="!authStore.isAdmin"
                :class="healthcheckURLError ? 'border-destructive focus-visible:ring-destructive/30' : ''" />
              <Button v-if="authStore.isAdmin" type="button" variant="outline"
                :disabled="!healthcheckURL?.trim() || !!healthcheckURLError || hcTestState === 'sending'"
                @click="sendTestPing">
                <Loader2 v-if="hcTestState === 'sending'" class="size-4 animate-spin" />
                {{ t('policySheet.sendTestPing') }}
              </Button>
            </div>
            <FieldError v-if="healthcheckURLError">{{ healthcheckURLError }}</FieldError>
            <p v-else-if="hcTestState === 'ok'" class="text-xs text-green-600 dark:text-green-400">
              {{ t('policySheet.testPingOk') }}
            </p>
            <FieldError v-else-if="hcTestState === 'error'">{{ hcTestError }}</FieldError>
            <p v-if="!authStore.isAdmin" class="text-muted-foreground text-xs">
              {{ t('policySheet.onlyAdminsUrl') }}
            </p>
          </Field>

          <!-- Enabled toggle — edit and clone modes (clone copies the original's state) -->
          <template v-if="isEdit || isClone">
            <Separator />
            <div class="flex items-center justify-between">
              <div>
                <p class="text-sm font-medium">{{ t('policySheet.enabled') }}</p>
                <p class="text-muted-foreground text-xs">
                  {{ t('policySheet.enabledHelp') }}
                </p>
              </div>
              <Switch :model-value="enabledValue ?? true" @update:model-value="enabledValue = $event" />
            </div>
          </template>

          <SheetFooter class="mt-2 px-0">
            <Button type="button" variant="outline" :disabled="submitting" @click="onOpenChange(false)">
              {{ t('policySheet.cancel') }}
            </Button>
            <Button type="submit" :disabled="submitting || loadingData">
              <Loader2 v-if="submitting" class="size-4 animate-spin" />
              {{ submitting ? t('policySheet.saving') : (isEdit ? t('policySheet.saveChanges') : t('policySheet.createPolicy')) }}
            </Button>
          </SheetFooter>
        </FieldGroup>
      </form>
    </SheetContent>
  </Sheet>
</template>