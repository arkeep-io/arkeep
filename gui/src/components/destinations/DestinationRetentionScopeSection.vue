<script setup lang="ts">
// Retention scope of a destination (issue #559). By default a sweep only
// forgets the snapshots of the policies attached to the destination, so the
// snapshots of an imported repository, or of a detached policy, are kept
// forever. An admin can widen the scope to the whole repository: the sweep
// then runs one more forget over every snapshot, with the same keep rules.
// That changes what Arkeep may delete, so the switch is only offered after a
// dry run of the same settings, and needs the destination's name typed back.
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { useField, useForm } from 'vee-validate'
import { toTypedSchema } from '@vee-validate/zod'
import { z } from 'zod'
import {
    AlertDialog,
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
import { Field, FieldError, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import {
    Select,
    SelectContent,
    SelectItem,
    SelectTrigger,
    SelectValue,
} from '@/components/ui/select'
import {
    Table,
    TableBody,
    TableCell,
    TableHead,
    TableHeader,
    TableRow,
} from '@/components/ui/table'
import { AlertTriangle, Eye, Loader2 } from '@lucide/vue'
import { api, apiErrorMessage } from '@/services/api'
import type { ApiResponse, Destination, RetentionGroupBy, RetentionPreview, RetentionScopeRequest } from '@/types'
import { formatDate } from '@/lib/jobUtils'
import {
    buildEnableRequest,
    buildPreviewRequest,
    describeScope,
    formFromDestination,
    groupByOptions,
    previewKey,
    retentionScopeFormSchema,
    sameAsStored,
    type RetentionScopeForm,
} from '@/lib/retentionScope'

const { t } = useI18n()

const props = defineProps<{ destination: Destination }>()
const emit = defineEmits<{ changed: [] }>()

// At most this many snapshots to remove are listed under the groups.
const LISTED_SNAPSHOTS = 100

const error = ref<string | null>(null)
const previewing = ref(false)
const saving = ref(false)
const confirmOpen = ref(false)

// The preview of the last settings that ran, with their key.
const preview = ref<RetentionPreview | null>(null)
const previewedKey = ref<string | null>(null)

// The section holds two forms (the settings and the name that confirms the
// switch): each field names the form it belongs to.
const scopeForm = useForm({
    validationSchema: toTypedSchema(retentionScopeFormSchema),
    initialValues: formFromDestination(props.destination),
})
const { value: groupBy } = useField<RetentionGroupBy>('groupBy', undefined, { form: scopeForm })
const { value: hosts, errorMessage: hostsError } = useField<string>('hosts', undefined, { form: scopeForm })
const { value: tags, errorMessage: tagsError } = useField<string>('tags', undefined, { form: scopeForm })

const form = computed(() => scopeForm.values as RetentionScopeForm)

const confirmForm = useForm({
    validationSchema: computed(() => toTypedSchema(z.object({
        name: z.string().refine((v) => v === props.destination.name, t('retentionScope.confirmNameMismatch')),
    }))),
    initialValues: { name: '' },
})
const { value: confirmName, errorMessage: confirmNameError } = useField<string>('name', undefined, { form: confirmForm })

const repositoryScope = computed(() => props.destination.retention_scope === 'repository')

// Why no preview can run now, or null when one can.
const blocked = computed<string | null>(() => {
    if (!props.destination.retention_agent_id) return t('retentionScope.blocked.noAgent')
    if (!props.destination.repository_retention_available) {
        return t('retentionScope.blocked.agentUnsupported', { name: props.destination.retention_agent_name || '' })
    }
    return null
})

// previewed: the form and the keep rules are still those of the last preview.
const previewed = computed(() => !!preview.value && previewedKey.value === previewKey(form.value, props.destination))

// unchanged: the repository scope is already on with these settings.
const unchanged = computed(() => repositoryScope.value && sameAsStored(form.value, props.destination))

const listedSnapshots = computed(() => {
    const all = (preview.value?.groups ?? []).flatMap((g) => g.remove)
    return all.slice(0, LISTED_SNAPSHOTS)
})
const unlistedCount = computed(() => (preview.value?.remove_count ?? 0) - listedSnapshots.value.length)

function shortId(id: string): string {
    return id.slice(0, 8)
}

function list(values: string[]): string {
    return values.length ? values.join(', ') : '-'
}

const runPreview = scopeForm.handleSubmit(async (values) => {
    const key = previewKey(values as RetentionScopeForm, props.destination)
    previewing.value = true
    error.value = null
    try {
        const res = await api<ApiResponse<RetentionPreview>>(
            `/api/v1/destinations/${props.destination.id}/retention-scope/preview`,
            { method: 'POST', body: buildPreviewRequest(values as RetentionScopeForm) },
        )
        preview.value = res.data
        previewedKey.value = key
    } catch (e: unknown) {
        preview.value = null
        previewedKey.value = null
        error.value = apiErrorMessage(e, t('retentionScope.previewFailed'))
    } finally {
        previewing.value = false
    }
})

async function putScope(body: RetentionScopeRequest, fallback: string) {
    saving.value = true
    error.value = null
    try {
        await api(`/api/v1/destinations/${props.destination.id}/retention-scope`, { method: 'PUT', body })
        emit('changed')
        return true
    } catch (e: unknown) {
        error.value = apiErrorMessage(e, fallback)
        return false
    } finally {
        saving.value = false
    }
}

function openConfirm() {
    confirmForm.resetForm()
    confirmOpen.value = true
}

const enable = confirmForm.handleSubmit(async (values) => {
    confirmOpen.value = false
    if (await putScope(buildEnableRequest(form.value, values.name), t('retentionScope.saveFailed'))) {
        preview.value = null
        previewedKey.value = null
    }
})

async function backToPolicies() {
    await putScope({ scope: 'policies' }, t('retentionScope.saveFailed'))
}

function selectGroupBy(value: unknown) {
    groupBy.value = value as RetentionGroupBy
}
</script>

<template>
    <div class="border rounded-md p-4 flex flex-col gap-4" data-testid="retention-scope-section">
        <div class="flex items-center justify-between gap-3">
            <h2 class="text-sm font-semibold">{{ t('retentionScope.title') }}</h2>
            <Badge variant="outline" data-testid="retention-scope-badge"
                :class="repositoryScope ? 'border-amber-500/40 text-amber-600 dark:text-amber-400' : ''">
                {{ repositoryScope ? t('retentionScope.badge.repository') : t('retentionScope.badge.policies') }}
            </Badge>
        </div>

        <p class="text-sm text-muted-foreground" data-testid="retention-scope-current">{{ describeScope(destination) }}</p>

        <Alert v-if="error" variant="destructive">
            <AlertDescription>{{ error }}</AlertDescription>
        </Alert>

        <Alert v-if="blocked" data-testid="retention-scope-blocked">
            <AlertDescription class="text-sm">{{ blocked }}</AlertDescription>
        </Alert>

        <div class="flex flex-col gap-3 border-t pt-4">
            <p class="text-sm text-muted-foreground">{{ t('retentionScope.help') }}</p>
            <Field>
                <FieldLabel for="retention-scope-group-by">{{ t('retentionScope.groupByLabel') }}</FieldLabel>
                <Select :model-value="groupBy" @update:model-value="selectGroupBy">
                    <SelectTrigger id="retention-scope-group-by" class="w-64" data-testid="retention-scope-group-by">
                        <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                        <SelectItem v-for="o in groupByOptions" :key="o.value" :value="o.value">{{ t(o.labelKey) }}</SelectItem>
                    </SelectContent>
                </Select>
                <p class="text-xs text-muted-foreground">{{ t(groupByOptions.find((o) => o.value === groupBy)?.descriptionKey ?? '') }}</p>
            </Field>
            <div class="grid gap-3 sm:grid-cols-2">
                <Field>
                    <FieldLabel for="retention-scope-hosts">{{ t('retentionScope.hosts') }} <span class="text-muted-foreground font-normal">{{ t('notificationProviders.optional') }}</span></FieldLabel>
                    <Input id="retention-scope-hosts" v-model="hosts" placeholder="helios selene"
                        :class="hostsError ? 'border-destructive focus-visible:ring-destructive/30' : ''" />
                    <FieldError v-if="hostsError">{{ hostsError }}</FieldError>
                </Field>
                <Field>
                    <FieldLabel for="retention-scope-tags">{{ t('retentionScope.tags') }} <span class="text-muted-foreground font-normal">{{ t('notificationProviders.optional') }}</span></FieldLabel>
                    <Input id="retention-scope-tags" v-model="tags" placeholder="legacy"
                        :class="tagsError ? 'border-destructive focus-visible:ring-destructive/30' : ''" />
                    <FieldError v-if="tagsError">{{ tagsError }}</FieldError>
                </Field>
            </div>
            <p class="text-xs text-muted-foreground">{{ t('retentionScope.noFilter') }}</p>

            <div class="flex items-center gap-2 flex-wrap">
                <Button size="sm" variant="outline" data-testid="retention-scope-preview"
                    :disabled="!!blocked || previewing" @click="runPreview()">
                    <Loader2 v-if="previewing" class="w-4 h-4 mr-1.5 animate-spin" />
                    <Eye v-else class="w-4 h-4 mr-1.5" />
                    {{ t('retentionScope.runPreview') }}
                </Button>
                <Button size="sm" data-testid="retention-scope-enable"
                    class="bg-destructive text-destructive-foreground hover:bg-destructive/90"
                    :disabled="!!blocked || saving || !previewed || unchanged" @click="openConfirm()">
                    {{ repositoryScope ? t('retentionScope.saveEllipsis') : t('retentionScope.enableEllipsis') }}
                </Button>
                <Button v-if="repositoryScope" size="sm" variant="outline" data-testid="retention-scope-policies"
                    :disabled="saving" @click="backToPolicies()">
                    {{ t('retentionScope.backToPolicies') }}
                </Button>
                <span v-if="!previewed && !unchanged" class="text-xs text-muted-foreground">
                    {{ t('retentionScope.previewHint') }}
                </span>
            </div>
        </div>

        <!-- Preview -->
        <div v-if="preview && previewed" class="flex flex-col gap-3 border-t pt-4" data-testid="retention-scope-result">
            <p class="text-sm" data-testid="retention-scope-summary">
                {{ t('retentionScope.summary', { remove: preview.remove_count, keep: preview.keep_count, groups: preview.groups.length }) }}
                <template v-if="preview.remove_policy_count > 0">
                    {{ t('retentionScope.summaryPolicy', { n: preview.remove_policy_count }) }}
                </template>
            </p>
            <div v-if="preview.groups.length" class="border rounded-md overflow-x-auto">
                <Table>
                    <TableHeader>
                        <TableRow>
                            <TableHead>{{ t('retentionScope.colHost') }}</TableHead>
                            <TableHead>{{ t('retentionScope.colPaths') }}</TableHead>
                            <TableHead>{{ t('retentionScope.colTags') }}</TableHead>
                            <TableHead class="text-right">{{ t('retentionScope.colKeep') }}</TableHead>
                            <TableHead class="text-right">{{ t('retentionScope.colRemove') }}</TableHead>
                        </TableRow>
                    </TableHeader>
                    <TableBody>
                        <TableRow v-for="(g, i) in preview.groups" :key="i">
                            <TableCell class="font-mono text-xs">{{ g.host || '-' }}</TableCell>
                            <TableCell class="font-mono text-xs">{{ list(g.paths) }}</TableCell>
                            <TableCell class="font-mono text-xs">{{ list(g.tags) }}</TableCell>
                            <TableCell class="text-right tabular-nums">{{ g.keep_count }}</TableCell>
                            <TableCell class="text-right tabular-nums">{{ g.remove_count }}</TableCell>
                        </TableRow>
                    </TableBody>
                </Table>
            </div>
            <div v-if="listedSnapshots.length" class="flex flex-col gap-2">
                <p class="text-xs font-medium">{{ t('retentionScope.toRemove') }}</p>
                <div class="border rounded-md overflow-x-auto max-h-80 overflow-y-auto">
                    <Table>
                        <TableBody>
                            <TableRow v-for="s in listedSnapshots" :key="s.id" data-testid="retention-scope-snapshot">
                                <TableCell class="font-mono text-xs">{{ shortId(s.id) }}</TableCell>
                                <TableCell class="text-xs">{{ formatDate(s.time) }}</TableCell>
                                <TableCell class="font-mono text-xs">{{ s.hostname }}</TableCell>
                                <TableCell class="font-mono text-xs">{{ list(s.paths) }}</TableCell>
                                <TableCell class="font-mono text-xs">{{ list(s.tags) }}</TableCell>
                                <TableCell>
                                    <Badge v-if="s.policy_snapshot" variant="outline">{{ t('retentionScope.policySnapshot') }}</Badge>
                                </TableCell>
                            </TableRow>
                        </TableBody>
                    </Table>
                </div>
                <p v-if="unlistedCount > 0" class="text-xs text-muted-foreground">
                    {{ t('retentionScope.more', { n: unlistedCount }) }}
                </p>
            </div>
        </div>
    </div>

    <!-- Enable confirmation -->
    <AlertDialog :open="confirmOpen" @update:open="confirmOpen = $event">
        <AlertDialogContent>
            <AlertDialogHeader>
                <AlertDialogTitle class="flex items-center gap-2">
                    <AlertTriangle class="w-4 h-4 text-destructive" />
                    {{ t('retentionScope.confirm.title') }}
                </AlertDialogTitle>
                <AlertDialogDescription>
                    {{ t('retentionScope.confirm.body', { remove: preview?.remove_count ?? 0 }) }}
                </AlertDialogDescription>
            </AlertDialogHeader>
            <Field>
                <FieldLabel for="retention-scope-confirm-name">
                    {{ t('retentionScope.confirmNameBefore') }}<strong>{{ destination.name }}</strong>{{ t('retentionScope.confirmNameAfter') }}
                </FieldLabel>
                <Input id="retention-scope-confirm-name" v-model="confirmName" data-testid="retention-scope-confirm-name" autocomplete="off"
                    :class="confirmNameError ? 'border-destructive focus-visible:ring-destructive/30' : ''" @keydown.enter.prevent="enable()" />
                <FieldError v-if="confirmNameError">{{ confirmNameError }}</FieldError>
            </Field>
            <AlertDialogFooter>
                <AlertDialogCancel>{{ t('common.cancel') }}</AlertDialogCancel>
                <Button data-testid="retention-scope-confirm"
                    class="bg-destructive text-destructive-foreground hover:bg-destructive/90"
                    :disabled="saving" @click="enable()">
                    {{ t('retentionScope.confirm.apply') }}
                </Button>
            </AlertDialogFooter>
        </AlertDialogContent>
    </AlertDialog>
</template>
