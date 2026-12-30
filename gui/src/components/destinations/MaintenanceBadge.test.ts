import { describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'
import { i18n } from '@/i18n'
import type { DestinationMaintenance } from '@/types'
import MaintenanceBadge from './MaintenanceBadge.vue'

function badge(maintenance: DestinationMaintenance) {
  return mount(MaintenanceBadge, { props: { maintenance }, global: { plugins: [i18n] } })
}

describe('MaintenanceBadge', () => {
  it('shows an effective maintenance in orange, with since when and by whom', () => {
    const b = badge({ since: '2026-11-21T10:00:00Z', by: 'jane@example.com', repair_job_id: '', effective: true })
    expect(b.text()).toBe('In maintenance')
    expect(b.classes()).toContain('text-status-warning')
    expect(b.attributes('title')).toContain('jane@example.com')
  })

  it('shows a maintenance waiting for the jobs that hold the destination as entering', () => {
    const b = badge({ since: '2026-11-21T10:00:00Z', by: '', repair_job_id: '', effective: false })
    expect(b.text()).toBe('Entering maintenance')
    expect(b.attributes('title')).toContain('In maintenance since')
  })
})
