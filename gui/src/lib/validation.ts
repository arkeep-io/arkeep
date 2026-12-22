import { z } from 'zod'
import { i18n } from '@/i18n'

// Validation rules shared by the forms. Each mirrors a rule the server
// enforces — the server stays the authority, so keep the values in sync.

// MIN_PASSWORD_LENGTH mirrors auth.MinPasswordLen on the server.
export const MIN_PASSWORD_LENGTH = 8

// MIN_REPO_PASSWORD_LENGTH mirrors minRepoPasswordLen in the server's policy
// handler: the repository password typed for a policy.
export const MIN_REPO_PASSWORD_LENGTH = 8

// MAX_HOOK_TIMEOUT_SECS mirrors maxHookTimeoutSecs on the server. 0 means
// the agent's default hook timeout.
export const MAX_HOOK_TIMEOUT_SECS = 24 * 60 * 60

// isHttpURL mirrors the server's checks on webhook and healthcheck URLs: an
// absolute http(s) URL with a host.
export function isHttpURL(v: string): boolean {
  try {
    const u = new URL(v)
    return (u.protocol === 'http:' || u.protocol === 'https:') && u.host !== ''
  } catch {
    return false
  }
}

// MAX_RATE_LIMIT_KIB mirrors maxRateLimitKiB on the server: the largest
// transfer rate limit of a policy, in KiB/s (10 GiB/s). 0 means the agent's
// default limit.
export const MAX_RATE_LIMIT_KIB = 10 * 1024 * 1024

// RATE_UNITS are the units a transfer rate limit is typed in, with their size
// in KiB/s, which is what the server stores.
export const RATE_UNITS = { KiB: 1, MiB: 1024 } as const
export type RateUnit = keyof typeof RATE_UNITS

// splitRateKiB shows a stored rate in the largest unit that keeps it a whole
// number: 10240 KiB/s is 10 MiB/s, 1536 KiB/s stays in KiB/s.
export function splitRateKiB(kib: number): { amount: number; unit: RateUnit } {
  if (kib > 0 && kib % RATE_UNITS.MiB === 0) return { amount: kib / RATE_UNITS.MiB, unit: 'MiB' }
  return { amount: kib, unit: 'KiB' }
}

// MAX_RETENTION_KEEP mirrors maxRetentionKeep on the server: the largest
// keep-last/hourly/daily/weekly/monthly/yearly value of a retention.
export const MAX_RETENTION_KEEP = 1000

// passwordSchema is the rule for every new local account password. Its
// message is translated when the rule fails, so it follows the language
// selected at that moment.
export function passwordSchema() {
  return z
    .string()
    .min(MIN_PASSWORD_LENGTH, {
      error: () => i18n.global.t('validation.passwordMin', { min: MIN_PASSWORD_LENGTH }),
    })
}

// integerInRange validates a number input holding a whole number between min
// and max. An empty input is an error rather than 0: on the settings pages 0
// disables a feature, so it must be typed on purpose.
export function integerInRange(min: number, max: number) {
  const { t } = i18n.global
  // Translated when the rule fails, so it follows the selected language.
  const message = () => t('validation.wholeNumberBetween', { min, max })
  return z.preprocess(
    (v) => (v === '' || v === null || v === undefined ? undefined : Number(v)),
    z
      .number({
        error: (issue) =>
          issue.input === undefined ? t('validation.valueRequired') : message(),
      })
      .int({ error: message })
      .min(min, { error: message })
      .max(max, { error: message }),
  )
}

// Repository repair parameters (ADR 0026), mirroring shared/repair: at most
// REPAIR_MAX_IDS snapshot or pack IDs and REPAIR_MAX_FILTERS hosts or tags
// per request, each matching its pattern.
export const REPAIR_MAX_IDS = 100
export const REPAIR_MAX_FILTERS = 20
export const REPAIR_SNAPSHOT_ID_RE = /^[0-9a-f]{8,64}$/
export const REPAIR_PACK_ID_RE = /^[0-9a-f]{64}$/
export const REPAIR_HOST_RE = /^[A-Za-z0-9][A-Za-z0-9._-]{0,252}$/
export const REPAIR_TAG_RE = /^[A-Za-z0-9][A-Za-z0-9._:@+=-]{0,254}$/
