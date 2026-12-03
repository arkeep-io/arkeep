import { describe, expect, it } from 'vitest'
import { STALE_AUTO, STALE_OFF, staleAfterHours, staleHours, staleMode } from './staleness'

describe('staleness settings', () => {
  it.each([
    [STALE_AUTO, 'auto'],
    [STALE_OFF, 'off'],
    [undefined, 'off'],
    [36, 'custom'],
  ] as const)('reads %s as %s', (stored, mode) => {
    expect(staleMode(stored)).toBe(mode)
  })

  it('suggests one day unless a number of hours is stored', () => {
    expect(staleHours(36)).toBe(36)
    expect(staleHours(STALE_AUTO)).toBe(24)
    expect(staleHours(undefined)).toBe(24)
  })

  it('round-trips each mode to the API value', () => {
    expect(staleAfterHours('auto', 12)).toBe(STALE_AUTO)
    expect(staleAfterHours('off', 12)).toBe(STALE_OFF)
    expect(staleAfterHours('custom', '12')).toBe(12)
  })
})
