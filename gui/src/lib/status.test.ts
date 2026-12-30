import { afterEach, describe, expect, it } from 'vitest'
import { CircleHelp, CircleX, LoaderCircle, Wifi, WifiOff } from '@lucide/vue'
import { i18n } from '@/i18n'
import { agentBadge, agentStatus, checkStatus, jobStatus, statusIcon, statusName, STATUSES } from './status'
import { jobBadge } from './jobUtils'

describe('jobStatus', () => {
  it('maps every job status to one of the six statuses', () => {
    expect(jobStatus('succeeded')).toBe('healthy')
    expect(jobStatus('completed')).toBe('healthy')
    expect(jobStatus('failed')).toBe('failing')
    expect(jobStatus('interrupted')).toBe('warning')
    expect(jobStatus('running')).toBe('running')
    expect(jobStatus('pending')).toBe('running')
    expect(jobStatus('waiting')).toBe('running')
    expect(jobStatus('cancelled')).toBe('idle')
    expect(jobStatus('skipped')).toBe('idle')
  })

  it('treats an unknown status as idle', () => {
    expect(jobStatus('later')).toBe('idle')
  })
})

describe('agentStatus and agentBadge', () => {
  it('maps the connection states', () => {
    expect(agentStatus('online')).toBe('healthy')
    expect(agentStatus('offline')).toBe('idle')
    expect(agentStatus('unknown')).toBe('warning')
  })

  it('gives each connection state its own label and icon', () => {
    expect(agentBadge('online')).toEqual({ status: 'healthy', label: 'Online', icon: Wifi })
    expect(agentBadge('offline')).toEqual({ status: 'idle', label: 'Offline', icon: WifiOff })
    expect(agentBadge('unknown').icon).toBe(CircleHelp)
  })
})

describe('checkStatus', () => {
  it('maps the last integrity check', () => {
    expect(checkStatus('succeeded')).toBe('healthy')
    expect(checkStatus('failed')).toBe('failing')
    expect(checkStatus(null)).toBe('idle')
  })
})

describe('jobBadge', () => {
  it('keeps the job label and icon and spins only while running', () => {
    expect(jobBadge('failed')).toEqual({ status: 'failing', label: 'Failed', icon: CircleX, spin: false })
    expect(jobBadge('running')).toEqual({ status: 'running', label: 'Running', icon: LoaderCircle, spin: true })
    expect(jobBadge('pending').spin).toBe(false)
  })
})

describe('statusName and statusIcon', () => {
  afterEach(() => {
    i18n.global.locale.value = 'en'
  })

  it('names and draws every status', () => {
    for (const s of STATUSES) {
      expect(statusName(s)).not.toBe(`statusTone.${s}`)
      expect(statusIcon(s)).toBeTruthy()
    }
    expect(statusName('stale')).toBe('Overdue')
  })

  it('translates the names', () => {
    i18n.global.locale.value = 'zh-CN'
    expect(statusName('failing')).toBe('失败')
  })
})
