/**
 * One status language for the whole GUI. Every backend state (a job, an
 * agent, an integrity check, a destination in maintenance) maps to one of six
 * statuses, and each status has one colour (the --status-* tokens in
 * style.css), one icon and one label. StatusBadge and StatusDot draw them, so
 * a status is never shown by colour alone.
 */

import type { Component } from 'vue'
import {
    CircleCheck,
    CircleDashed,
    CircleHelp,
    CircleX,
    ClockAlert,
    LoaderCircle,
    TriangleAlert,
    Wifi,
    WifiOff,
} from '@lucide/vue'
import { i18n } from '@/i18n'
import type { AgentStatus } from '@/types'

export const STATUSES = ['healthy', 'warning', 'failing', 'stale', 'running', 'idle'] as const

/**
 * healthy: the last run worked; warning: it worked but needs a look;
 * failing: it failed or cannot work; stale: expected activity did not happen;
 * running: in progress or queued; idle: inactive by choice, or no data.
 */
export type Status = (typeof STATUSES)[number]

const ICONS: Record<Status, Component> = {
    healthy: CircleCheck,
    warning: TriangleAlert,
    failing: CircleX,
    stale: ClockAlert,
    running: LoaderCircle,
    idle: CircleDashed,
}

/** The default icon of a status. */
export function statusIcon(status: Status): Component {
    return ICONS[status]
}

/** The translated generic label of a status ("Healthy", "Failing", ...). */
export function statusName(status: Status): string {
    return i18n.global.t(`statusTone.${status}`)
}

/**
 * Status of a job, or of one destination, hook or tag of a job, from its
 * backend status. Interrupted is a warning, not a failure: the run was cut
 * off and is normally picked up again when the agent reconnects. Cancelled
 * and skipped are idle: someone chose it, or another operation held the
 * repository (issue #130).
 */
export function jobStatus(status: string): Status {
    switch (status) {
        case 'succeeded':
        case 'completed':
            return 'healthy'
        case 'failed':
            return 'failing'
        case 'interrupted':
            return 'warning'
        case 'running':
        case 'pending':
        case 'waiting':
            return 'running'
        default:
            return 'idle'
    }
}

/** Status of an agent's connection. */
export function agentStatus(status: AgentStatus | string): Status {
    switch (status) {
        case 'online': return 'healthy'
        case 'unknown': return 'warning'
        default: return 'idle'
    }
}

/** Props for a StatusBadge showing an agent's connection. */
export function agentBadge(status: AgentStatus | string): { status: Status; label: string; icon: Component } {
    const { t, te } = i18n.global
    const key = `agents.status.${status}`
    const icon = status === 'online' ? Wifi : status === 'offline' ? WifiOff : CircleHelp
    return { status: agentStatus(status), label: te(key) ? t(key) : status, icon }
}

/** Status of a destination's last integrity check. */
export function checkStatus(status: string | null | undefined): Status {
    if (!status) return 'idle'
    return status === 'succeeded' ? 'healthy' : 'failing'
}
