// Retention scope of a destination (issue #559): the repository-wide pass a
// sweep can run besides the per-policy one, and how its form maps to the
// request. The server validates every request again (shared/retention).
import { z } from 'zod'
import { i18n } from '@/i18n'
import type { Destination, RetentionGroupBy, RetentionScopeRequest } from '@/types'
import { parseList } from '@/lib/repair'
import { REPAIR_HOST_RE, REPAIR_MAX_FILTERS, REPAIR_TAG_RE } from '@/lib/validation'

export const groupByOptions: { value: RetentionGroupBy; labelKey: string; descriptionKey: string }[] = [
  {
    value: 'host,paths,tags',
    labelKey: 'retentionScope.groupBy.hostPathsTags.label',
    descriptionKey: 'retentionScope.groupBy.hostPathsTags.description',
  },
  {
    value: 'host,paths',
    labelKey: 'retentionScope.groupBy.hostPaths.label',
    descriptionKey: 'retentionScope.groupBy.hostPaths.description',
  },
]

// The fields of the repository-wide pass form, before they become a request.
export interface RetentionScopeForm {
  groupBy: RetentionGroupBy
  hosts: string
  tags: string
}

// formFromDestination starts the form from the destination's stored settings,
// which are kept while the scope is back on policies.
export function formFromDestination(d: Destination): RetentionScopeForm {
  return {
    groupBy: d.retention_group_by || 'host,paths,tags',
    hosts: (d.retention_hosts ?? []).join(' '),
    tags: (d.retention_tags ?? []).join(' '),
  }
}

// listField validates a host or tag filter as shared/retention does: at most
// REPAIR_MAX_FILTERS values, each matching re, no duplicates.
function listField(whatKey: string, re: RegExp, ruleKey: string) {
  return z.string().superRefine((text, ctx) => {
    const { t } = i18n.global
    const values = parseList(text)
    if (values.length > REPAIR_MAX_FILTERS) {
      ctx.addIssue({ code: 'custom', message: t('retentionScope.validation.tooMany', { limit: REPAIR_MAX_FILTERS, what: t(whatKey) }) })
      return
    }
    const bad = values.find((v) => !re.test(v))
    if (bad !== undefined) {
      ctx.addIssue({ code: 'custom', message: t('retentionScope.validation.invalid', { what: t(whatKey), value: bad, rule: t(ruleKey) }) })
      return
    }
    const dup = values.find((v, i) => values.indexOf(v) !== i)
    if (dup !== undefined) {
      ctx.addIssue({ code: 'custom', message: t('retentionScope.validation.duplicate', { what: t(whatKey), value: dup }) })
    }
  })
}

export const retentionScopeFormSchema = z.object({
  groupBy: z.enum(['host,paths,tags', 'host,paths']),
  hosts: listField('retentionScope.validation.what.host', REPAIR_HOST_RE, 'retentionScope.validation.rule.host'),
  tags: listField('retentionScope.validation.what.tag', REPAIR_TAG_RE, 'retentionScope.validation.rule.tag'),
})

// buildPreviewRequest turns the form into the settings of the
// repository-wide pass, leaving out empty filters.
export function buildPreviewRequest(form: RetentionScopeForm): RetentionScopeRequest {
  const req: RetentionScopeRequest = { group_by: form.groupBy }
  const hosts = parseList(form.hosts)
  const tags = parseList(form.tags)
  if (hosts.length) req.hosts = hosts
  if (tags.length) req.tags = tags
  return req
}

// buildEnableRequest is the switch to the repository scope with these
// settings, confirmed with the destination's name.
export function buildEnableRequest(form: RetentionScopeForm, confirm: string): RetentionScopeRequest {
  return { scope: 'repository', ...buildPreviewRequest(form), confirm }
}

// settingsKey identifies the settings the form holds.
function settingsKey(form: RetentionScopeForm): string {
  return JSON.stringify(buildPreviewRequest(form))
}

// previewKey identifies what a preview ran with, the destination's keep rules
// included: the switch is only offered while none of it changed.
export function previewKey(form: RetentionScopeForm, d: Destination): string {
  return JSON.stringify([
    settingsKey(form), d.config, d.retention_agent_id,
    d.retention_last, d.retention_hourly, d.retention_daily, d.retention_weekly, d.retention_monthly, d.retention_yearly,
  ])
}

// sameAsStored reports whether the form holds the destination's current
// repository-wide settings.
export function sameAsStored(form: RetentionScopeForm, d: Destination): boolean {
  return settingsKey(form) === settingsKey(formFromDestination(d))
}

// describeScope summarises a destination's retention scope in one sentence.
export function describeScope(d: Destination): string {
  const { t } = i18n.global
  if (d.retention_scope !== 'repository') return t('retentionScope.current.policies')
  const option = groupByOptions.find((o) => o.value === d.retention_group_by)
  let text = t('retentionScope.current.repository', { groupBy: option ? t(option.labelKey) : d.retention_group_by })
  if (d.retention_hosts?.length) text += ' ' + t('retentionScope.current.hosts', { hosts: d.retention_hosts.join(', ') })
  if (d.retention_tags?.length) text += ' ' + t('retentionScope.current.tags', { tags: d.retention_tags.join(', ') })
  return text
}
