/**
 * Shared utilities for job status display, formatting, and icons.
 * Used by JobsPage, JobDetailPage, and DashboardPage.
 */

import {
    Ban,
    CheckCircle,
    Clock,
    Hourglass,
    Loader,
    PlugZap,
    SkipForward,
    XCircle,
} from '@lucide/vue'
import { i18n } from '@/i18n'

// ── Status helpers ────────────────────────────────────────────────────────────

export function statusVariant(status: string): 'default' | 'secondary' | 'destructive' | 'outline' {
    switch (status) {
        case 'succeeded': return 'outline'
        case 'running': return 'outline'
        case 'failed': return 'destructive'
        case 'pending': return 'outline'
        case 'waiting': return 'outline'
        case 'cancelled': return 'outline'
        case 'interrupted': return 'outline'
        case 'skipped': return 'outline'
        default: return 'secondary'
    }
}

export function statusClass(status: string): string {
    switch (status) {
        case 'succeeded': return 'bg-green-500/10 text-green-700 dark:text-green-400 border-green-500/20'
        case 'running': return 'bg-blue-500/10 text-blue-700 dark:text-blue-400 border-blue-500/20'
        case 'pending': return 'bg-amber-500/10 text-amber-700 dark:text-amber-400 border-amber-500/20'
        // Violet: queued behind another operation on the same destination
        // (issue #285) — it starts by itself, nothing is wrong.
        case 'waiting': return 'bg-violet-500/10 text-violet-700 dark:text-violet-400 border-violet-500/20'
        case 'cancelled': return 'bg-slate-500/10 text-slate-600 dark:text-slate-400 border-slate-500/20'
        // Amber rather than red: the backup was cut off, not broken, and it is
        // normally picked up again when the agent reconnects.
        case 'interrupted': return 'bg-amber-500/10 text-amber-700 dark:text-amber-400 border-amber-500/20'
        // Slate rather than red: a destination deferred because another
        // backup/retention sweep was already in progress against the same
        // repository (issue #130) — expected contention, not a failure.
        case 'skipped': return 'bg-slate-500/10 text-slate-600 dark:text-slate-400 border-slate-500/20'
        default: return ''
    }
}

/**
 * Solid dot colour for a job status, matching the hue of its chip
 * (statusClass) — used where a status is shown as a small dot rather than a
 * labelled chip, such as the run history on the policies list.
 */
export function statusDotClass(status: string): string {
    switch (status) {
        case 'succeeded': return 'bg-green-500'
        case 'running': return 'bg-blue-500'
        case 'pending': return 'bg-amber-500'
        case 'waiting': return 'bg-violet-500'
        case 'interrupted': return 'bg-amber-500'
        case 'failed': return 'bg-destructive'
        case 'cancelled': return 'bg-slate-400 dark:bg-slate-500'
        default: return 'bg-muted-foreground'
    }
}

export function statusLabel(status: string): string {
    const key = `status.${status}`
    const { t, te } = i18n.global
    if (te(key)) return t(key)
    return status.charAt(0).toUpperCase() + status.slice(1)
}

/** Returns the translated label of a job type, or the raw value if unknown. */
export function jobTypeLabel(type: string): string {
    const key = `jobType.${type}`
    const { t, te } = i18n.global
    return te(key) ? t(key) : type
}

/** Returns the Lucide icon component for a given job status. */
export function statusIcon(status: string) {
    switch (status) {
        case 'succeeded': return CheckCircle
        case 'running': return Loader
        case 'failed': return XCircle
        case 'cancelled': return Ban
        case 'interrupted': return PlugZap
        case 'skipped': return SkipForward
        case 'waiting': return Hourglass
        case 'pending':
        default: return Clock
    }
}

// ── Date / duration formatters ────────────────────────────────────────────────

/** Locale-formatted date+time string, or "—" if null. */
export function formatDate(iso: string | null | undefined): string {
    if (!iso) return '—'
    return new Date(iso).toLocaleString(i18n.global.locale.value, {
        dateStyle: 'medium',
        timeStyle: 'short',
    })
}

/**
 * Human-readable elapsed time between two ISO timestamps.
 * If finishedAt is absent (job still running), calculates from startedAt to
 * now (Date.now() unless given: LiveDuration passes its ticking clock).
 */
export function formatDuration(
    startedAt: string | null | undefined,
    finishedAt: string | null | undefined,
    now: number = Date.now(),
): string {
    if (!startedAt) return '—'
    const end = finishedAt ? new Date(finishedAt).getTime() : now
    const ms = end - new Date(startedAt).getTime()
    if (ms < 0) return '—'
    const s = Math.floor(ms / 1000)
    const { t } = i18n.global
    if (s < 60) return t('time.seconds', { n: s })
    const m = Math.floor(s / 60)
    if (m < 60) return t('time.minutesSeconds', { m, s: s % 60 })
    const h = Math.floor(m / 60)
    return t('time.hoursMinutes', { h, m: m % 60 })
}

/**
 * Restic's percent_done fraction as a 0–100 percentage. Restic divides the
 * bytes read by the bytes its initial scan counted, so files that grow during
 * the backup push it past 1: cap it so the bar never shows more than 100%.
 */
export function progressPercent(percentDone: number | undefined): number {
    if (!Number.isFinite(percentDone)) return 0
    return Math.min(Math.max(percentDone! * 100, 0), 100)
}

/** Translated label of a phase of restic check, from a CheckProgressEvent (#550). */
export function checkPhaseLabel(phase: string): string {
    const { t } = i18n.global
    switch (phase) {
        case 'index': return t('jobDetail.checkPhase.index')
        case 'packs': return t('jobDetail.checkPhase.packs')
        case 'structure': return t('jobDetail.checkPhase.structure')
        case 'data': return t('jobDetail.checkPhase.data')
        default: return t('jobDetail.checkPhase.unknown')
    }
}

/** Share of the items of a check phase done, as a 0-100 percentage; 0 when the total is unknown. */
export function checkPercent(done: number, total: number): number {
    if (total <= 0) return 0
    return Math.min((done / total) * 100, 100)
}

/** Human-readable byte size string. */
export function formatBytes(bytes: number): string {
    if (bytes === 0) return '0 B'
    const units = ['B', 'KB', 'MB', 'GB', 'TB']
    const i = Math.floor(Math.log(bytes) / Math.log(1024))
    return `${(bytes / Math.pow(1024, i)).toFixed(1)} ${units[i]}`
}
