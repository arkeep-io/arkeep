import { integerInRange } from '@/lib/validation'

// Staleness alerts (server internal/staleness): a policy, or a destination's
// retention sweeps or integrity checks, that has not succeeded for longer
// than its limit is reported once to the admins. The API stores the setting
// as a number, mirroring db.StaleAuto, db.StaleOff and db.StaleMaxHours.
export const STALE_AUTO = -1
export const STALE_OFF = 0
export const STALE_MAX_HOURS = 8760

// The form shows the setting as a mode and, for 'custom', a number of hours.
export type StaleMode = 'auto' | 'custom' | 'off'

export const staleHoursRule = integerInRange(1, STALE_MAX_HOURS)

// staleMode returns the form mode of a stored setting. A missing one (an
// older server) reads as off, which is what that server does.
export function staleMode(v: number | undefined): StaleMode {
  if (v === STALE_AUTO) return 'auto'
  if (v === undefined || v === STALE_OFF) return 'off'
  return 'custom'
}

// staleHours returns the hours field of a stored setting: its value when it
// is a number of hours, otherwise a suggestion of one day.
export function staleHours(v: number | undefined): number {
  return v !== undefined && v > 0 ? v : 24
}

// staleAfterHours returns the setting sent to the API for a mode and hours.
export function staleAfterHours(mode: StaleMode, hours: number | string): number {
  if (mode === 'auto') return STALE_AUTO
  if (mode === 'off') return STALE_OFF
  return Number(hours)
}
