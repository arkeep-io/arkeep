/**
 * One formatting layer for dates, times, durations, sizes and counts, so
 * every page writes them the same way. Everything follows the UI locale
 * (vue-i18n, ADR 0029) through Intl, so a date, a number or "3h ago" reads
 * naturally in Chinese as well as in English.
 *
 * Rules: tables show relative time with the absolute time on hover
 * (TimeAgo); detail pages show the absolute time; chart axes use
 * formatShortDate.
 */

import { i18n } from '@/i18n'

/** What the GUI shows for a missing value (the em dash it already used). */
export const EMPTY_VALUE = '—'

type DateInput = string | number | Date | null | undefined

function locale(): string {
    return i18n.global.locale.value
}

function toDate(value: DateInput): Date | null {
    if (value === null || value === undefined || value === '') return null
    const d = value instanceof Date ? value : new Date(value)
    return Number.isNaN(d.getTime()) ? null : d
}

// Intl formatters are costly to build and pages format hundreds of values:
// keep one per locale and option set.
const cache = new Map<string, Intl.DateTimeFormat | Intl.NumberFormat | Intl.RelativeTimeFormat>()

function cached<T extends Intl.DateTimeFormat | Intl.NumberFormat | Intl.RelativeTimeFormat>(
    kind: string,
    options: object,
    make: (loc: string) => T,
): T {
    const key = `${kind}|${locale()}|${JSON.stringify(options)}`
    let f = cache.get(key) as T | undefined
    if (!f) {
        f = make(locale())
        cache.set(key, f)
    }
    return f
}

function dateTimeFormat(options: Intl.DateTimeFormatOptions): Intl.DateTimeFormat {
    return cached('dt', options, (loc) => new Intl.DateTimeFormat(loc, options))
}

function numberFormat(options: Intl.NumberFormatOptions = {}): Intl.NumberFormat {
    return cached('n', options, (loc) => new Intl.NumberFormat(loc, options))
}

// ── Dates and times ───────────────────────────────────────────────────────────

/** Date and time, "Dec 3, 2026, 2:41 AM". */
export function formatDateTime(value: DateInput): string {
    const d = toDate(value)
    return d ? dateTimeFormat({ dateStyle: 'medium', timeStyle: 'short' }).format(d) : EMPTY_VALUE
}

/** Long date, "December 3, 2026". */
export function formatLongDate(value: DateInput): string {
    const d = toDate(value)
    return d ? dateTimeFormat({ dateStyle: 'long' }).format(d) : EMPTY_VALUE
}

/** Time of day, "2:41 AM", or "2:41:35 AM" with seconds (log lines). */
export function formatTime(value: DateInput, { seconds = false }: { seconds?: boolean } = {}): string {
    const d = toDate(value)
    return d ? dateTimeFormat({ timeStyle: seconds ? 'medium' : 'short' }).format(d) : EMPTY_VALUE
}

/**
 * Short day for chart axes, "Dec 3". A bare "YYYY-MM-DD" day is read as that
 * calendar day, not as midnight UTC, so it never shifts by a time zone.
 */
export function formatShortDate(value: DateInput): string {
    let d: Date | null
    if (typeof value === 'string' && /^\d{4}-\d{2}-\d{2}$/.test(value)) {
        const [y, m, day] = value.split('-').map(Number) as [number, number, number]
        d = new Date(y, m - 1, day)
    } else {
        d = toDate(value)
    }
    return d ? dateTimeFormat({ month: 'short', day: 'numeric' }).format(d) : EMPTY_VALUE
}

const RELATIVE_STEPS: [Intl.RelativeTimeFormatUnit, number][] = [
    ['second', 60],
    ['minute', 60],
    ['hour', 24],
    ['day', 30],
    ['month', 12],
    ['year', Number.POSITIVE_INFINITY],
]

// FUTURE_SLACK_S: a time less than this many seconds ahead reads "now". The
// server's clock can be a little ahead of the browser's, so a heartbeat that
// just arrived would otherwise read "in 6s".
const FUTURE_SLACK_S = 60

/**
 * Time relative to now, "12s ago", "3h ago", "yesterday", "in 2h". now is
 * a parameter so a component can pass a shared, ticking clock (useNow). A
 * time just ahead of now (less than a minute) reads "now", not "in 6s".
 */
export function formatRelative(value: DateInput, now: number | Date = Date.now()): string {
    const d = toDate(value)
    if (!d) return EMPTY_VALUE
    const nowMs = now instanceof Date ? now.getTime() : now
    let amount = (d.getTime() - nowMs) / 1000
    const rtf = cached('rt', { style: 'narrow' }, (loc) => new Intl.RelativeTimeFormat(loc, { style: 'narrow', numeric: 'auto' }))
    if (Math.abs(amount) < 5 || (amount > 0 && amount < FUTURE_SLACK_S)) return rtf.format(0, 'second')
    for (const [unit, size] of RELATIVE_STEPS) {
        // Rounded first, so 59m 40s reads "1h ago" and not "60m ago".
        const n = Math.round(amount)
        if (Math.abs(n) < size) return rtf.format(n, unit)
        amount /= size
    }
    return EMPTY_VALUE
}

// ── Durations ─────────────────────────────────────────────────────────────────

/** A duration in seconds, "45s", "3m 20s", "2h 5m". */
export function formatDuration(totalSeconds: number | null | undefined): string {
    if (totalSeconds === null || totalSeconds === undefined || !Number.isFinite(totalSeconds) || totalSeconds < 0) {
        return EMPTY_VALUE
    }
    const s = Math.floor(totalSeconds)
    const { t } = i18n.global
    if (s < 60) return t('time.seconds', { n: s })
    const m = Math.floor(s / 60)
    if (m < 60) return t('time.minutesSeconds', { m, s: s % 60 })
    const h = Math.floor(m / 60)
    return t('time.hoursMinutes', { h, m: m % 60 })
}

/**
 * Time between two timestamps, as formatDuration. Without an end (a job
 * still running) it counts up to now.
 */
export function formatElapsed(start: DateInput, end?: DateInput, now: number = Date.now()): string {
    const s = toDate(start)
    if (!s) return EMPTY_VALUE
    const e = toDate(end)
    return formatDuration(((e ? e.getTime() : now) - s.getTime()) / 1000)
}

// ── Sizes and numbers ─────────────────────────────────────────────────────────

const BYTE_UNITS = ['B', 'KB', 'MB', 'GB', 'TB', 'PB']

/** A size in bytes, base 1024: "0 B", "512 B", "1.5 GB", with locale digits. */
export function formatBytes(bytes: number | null | undefined): string {
    if (bytes === null || bytes === undefined || !Number.isFinite(bytes) || bytes < 0) return EMPTY_VALUE
    if (bytes < 1) return `${numberFormat().format(0)} B`
    const i = Math.min(Math.floor(Math.log(bytes) / Math.log(1024)), BYTE_UNITS.length - 1)
    const value = bytes / 1024 ** i
    return `${numberFormat({ maximumFractionDigits: i === 0 ? 0 : 1 }).format(value)} ${BYTE_UNITS[i]}`
}

/** A count with locale grouping, "12,345". */
export function formatCount(n: number | null | undefined): string {
    if (n === null || n === undefined || !Number.isFinite(n)) return EMPTY_VALUE
    return numberFormat().format(n)
}
