// Integrity checks (issue #307): wording for the settings a check job ran
// with, stored as the job's params by the server (checkscheduler.Params).
import { i18n } from '@/i18n'
import type { CheckParams, Job } from '@/types'

// checkParams returns the settings a check job ran with, or null for any other
// job and for a check queued by a server older than job params on checks.
export function checkParams(job: Pick<Job, 'type' | 'params'>): CheckParams | null {
  if (job.type !== 'check' || !job.params || !('mode' in job.params)) return null
  return job.params as CheckParams
}

// checkParamsLabel describes how much data a check job read, e.g.
// "Part 3 of 30 of the data", or '' when the job has no check params.
export function checkParamsLabel(job: Pick<Job, 'type' | 'params'>): string {
  const p = checkParams(job)
  if (!p) return ''
  const { t } = i18n.global
  switch (p.mode) {
    case 'structure':
      return t('checkParams.structure')
    case 'subset':
      return t('checkParams.subset', { percent: p.subset_percent ?? 0 })
    case 'full':
      return t('checkParams.full')
    case 'rolling':
      return t('checkParams.rolling', { part: p.part ?? 0, parts: p.parts ?? 0 })
    default:
      return ''
  }
}
