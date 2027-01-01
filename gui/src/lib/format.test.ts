import { afterEach, describe, expect, it } from 'vitest'
import { i18n } from '@/i18n'
import {
  EMPTY_VALUE,
  formatBytes,
  formatCount,
  formatDateTime,
  formatDuration,
  formatElapsed,
  formatLongDate,
  formatRelative,
  formatShortDate,
  formatTime,
} from './format'

afterEach(() => {
  i18n.global.locale.value = 'en'
})

const NOW = new Date('2026-12-03T12:00:00Z').getTime()
const ago = (seconds: number) => new Date(NOW - seconds * 1000).toISOString()

describe('formatRelative', () => {
  it('picks the largest whole unit', () => {
    expect(formatRelative(ago(2), NOW)).toBe('now')
    expect(formatRelative(ago(12), NOW)).toBe('12s ago')
    expect(formatRelative(ago(4 * 60), NOW)).toBe('4m ago')
    expect(formatRelative(ago(3 * 3600), NOW)).toBe('3h ago')
    expect(formatRelative(ago(24 * 3600), NOW)).toBe('yesterday')
    expect(formatRelative(ago(5 * 86400), NOW)).toBe('5d ago')
  })

  it('moves to the next unit when rounding reaches it', () => {
    expect(formatRelative(ago(59.7), NOW)).toBe('1m ago')
    expect(formatRelative(ago(59 * 60 + 40), NOW)).toBe('1h ago')
    expect(formatRelative(ago(23 * 3600 + 50 * 60), NOW)).toBe('yesterday')
  })

  it('reads a future time forward', () => {
    expect(formatRelative(new Date(NOW + 2 * 3600 * 1000), NOW)).toBe('in 2h')
    expect(formatRelative(new Date(NOW + 90 * 1000), NOW)).toBe('in 2m')
  })

  it('reads a time just ahead of the clock as now', () => {
    // A heartbeat stamped by a server whose clock is a little ahead.
    expect(formatRelative(new Date(NOW + 6 * 1000), NOW)).toBe('now')
    expect(formatRelative(new Date(NOW + 59 * 1000), NOW)).toBe('now')
  })

  it('follows the UI language', () => {
    i18n.global.locale.value = 'zh-CN'
    expect(formatRelative(ago(3 * 3600), NOW)).toContain('3')
    expect(formatRelative(ago(3 * 3600), NOW)).not.toContain('ago')
  })

  it('shows the placeholder for a missing or invalid time', () => {
    expect(formatRelative(null, NOW)).toBe(EMPTY_VALUE)
    expect(formatRelative('not a date', NOW)).toBe(EMPTY_VALUE)
  })
})

describe('absolute dates', () => {
  const at = '2026-12-03T14:41:35Z'

  it('formats date and time, a long date and time with seconds', () => {
    expect(formatDateTime(at)).toMatch(/Dec 3, 2026/)
    expect(formatLongDate(at)).toBe('December 3, 2026')
    expect(formatTime(at, { seconds: true })).toMatch(/:\d\d:35/)
  })

  it('uses the same short day on chart axes, without shifting a bare day', () => {
    expect(formatShortDate('2026-12-03')).toBe('Dec 3')
    i18n.global.locale.value = 'zh-CN'
    expect(formatShortDate('2026-12-03')).toBe('12月3日')
  })

  it('shows the placeholder for a missing date', () => {
    expect(formatDateTime(undefined)).toBe(EMPTY_VALUE)
    expect(formatLongDate('')).toBe(EMPTY_VALUE)
  })
})

describe('durations', () => {
  it('formats seconds, minutes and hours', () => {
    expect(formatDuration(45)).toBe('45s')
    expect(formatDuration(200)).toBe('3m 20s')
    expect(formatDuration(7500)).toBe('2h 5m')
    expect(formatDuration(-1)).toBe(EMPTY_VALUE)
  })

  it('measures between two timestamps, or up to now while running', () => {
    expect(formatElapsed('2026-12-03T12:00:00Z', '2026-12-03T12:01:30Z')).toBe('1m 30s')
    expect(formatElapsed(ago(20), null, NOW)).toBe('20s')
    expect(formatElapsed(null, null)).toBe(EMPTY_VALUE)
  })
})

describe('sizes and counts', () => {
  it('formats sizes in base 1024 with at most one decimal', () => {
    expect(formatBytes(0)).toBe('0 B')
    expect(formatBytes(512)).toBe('512 B')
    expect(formatBytes(1536)).toBe('1.5 KB')
    expect(formatBytes(5 * 1024 ** 3)).toBe('5 GB')
    expect(formatBytes(undefined)).toBe(EMPTY_VALUE)
  })

  it('groups digits for the UI language', () => {
    expect(formatCount(12345)).toBe('12,345')
    expect(formatBytes(1234.5 * 1024 ** 2)).toBe('1.2 GB')
    expect(formatCount(null)).toBe(EMPTY_VALUE)
  })
})
