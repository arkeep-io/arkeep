import { beforeEach, describe, expect, it, vi } from 'vitest'
import { createPinia, setActivePinia } from 'pinia'
import { mountPage } from '@/test/mount'
import { useAuthStore } from '@/stores/auth'
import { api } from '@/services/api'
import type { Destination, User } from '@/types'
import DestinationsPage from './DestinationsPage.vue'

vi.mock('@/services/api', () => ({
  api: vi.fn(),
  apiErrorMessage: (_e: unknown, fallback: string) => fallback,
}))

const destination = {
  id: 'd1',
  name: 'usb-disk',
  type: 'local',
  config: '{"path":"/mnt/usb"}',
  enabled: true,
  created_at: '2026-10-01T00:00:00Z',
  updated_at: '2026-10-01T00:00:00Z',
  repo_size_bytes: 1024,
  retention_enabled: true,
  append_only: false,
  retention_needs_review: false,
  last_check_status: '',
  policy_count: 1,
  locks: [],
  maintenance: null,
} as unknown as Destination

async function mountWith(dest: Destination) {
  vi.mocked(api).mockResolvedValue({ data: { items: [dest], total: 1 } })
  const pinia = createPinia()
  setActivePinia(pinia)
  useAuthStore().user = { id: 'u1', email: 'jane@example.com', display_name: 'Jane', role: 'admin' } as User
  const { wrapper } = await mountPage(DestinationsPage, {
    pinia,
    stubs: { DestinationSheet: true, ImportSnapshotsDialog: true, RouterLink: true },
  })
  return wrapper
}

describe('DestinationsPage', () => {
  beforeEach(() => {
    vi.mocked(api).mockReset()
  })

  it('shows no maintenance badge for a destination in use as usual', async () => {
    const wrapper = await mountWith(destination)
    expect(wrapper.text()).toContain('usb-disk')
    expect(wrapper.find('[data-testid="maintenance-badge"]').exists()).toBe(false)
  })

  it('shows a destination in maintenance next to its status', async () => {
    const wrapper = await mountWith({
      ...destination,
      maintenance: { since: '2026-11-21T10:00:00Z', by: 'jane@example.com', repair_job_id: '', effective: true },
    })
    const badge = wrapper.find('[data-testid="maintenance-badge"]')
    expect(badge.text()).toBe('In maintenance')
    expect(badge.attributes('title')).toContain('jane@example.com')
    // The destination stays enabled: maintenance only holds its jobs back.
    expect(wrapper.text()).toContain('Enabled')
  })

  it('shows a maintenance still waiting for running jobs as entering', async () => {
    const wrapper = await mountWith({
      ...destination,
      maintenance: { since: '2026-11-21T10:00:00Z', by: '', repair_job_id: '', effective: false },
    })
    expect(wrapper.find('[data-testid="maintenance-badge"]').text()).toBe('Entering maintenance')
  })
})
