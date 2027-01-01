/**
 * Shared utilities for job status display, formatting, and icons.
 * Used by JobsPage, JobDetailPage, and DashboardPage.
 */

import type { Component } from 'vue'
import {
    Ban,
    CircleCheck,
    CircleX,
    Clock,
    Hourglass,
    LoaderCircle,
    PlugZap,
    SkipForward,
} from '@lucide/vue'
import { i18n } from '@/i18n'
import { jobStatus, type Status } from '@/lib/status'

// ── Status helpers ────────────────────────────────────────────────────────────

/**
 * Props for a StatusBadge showing a job status (or that of one destination,
 * hook or tag of a job): the status colour from lib/status, the job's own
 * label and icon, and a spinning icon while it runs.
 */
export function jobBadge(status: string): { status: Status; label: string; icon: Component; spin: boolean } {
    return { status: jobStatus(status), label: statusLabel(status), icon: statusIcon(status), spin: status === 'running' }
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
export function statusIcon(status: string): Component {
    switch (status) {
        case 'succeeded': return CircleCheck
        case 'running': return LoaderCircle
        case 'failed': return CircleX
        case 'cancelled': return Ban
        case 'interrupted': return PlugZap
        case 'skipped': return SkipForward
        case 'waiting': return Hourglass
        case 'pending':
        default: return Clock
    }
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
