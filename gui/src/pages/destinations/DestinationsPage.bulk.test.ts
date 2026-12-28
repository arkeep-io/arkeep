import { beforeEach, describe, expect, it, vi } from 'vitest'
import { createPinia, setActivePinia } from 'pinia'
import { mountPage, settle } from '@/test/mount'
import { useAuthStore } from '@/stores/auth'
import { api } from '@/services/api'
import type { Destination, User } from '@/types'
import DestinationsPage from './DestinationsPage.vue'

vi.mock('@/services/api', () => ({
  api: vi.fn(),
  apiErrorMessage: (_e: unknown, fallback: string) => fallback,
}))

function destination(id: string, name: string): Destination {
  return {
    id, name, type: 'local', config: '{}', enabled: true, created_at: '2026-10-01T00:00:00Z',
    updated_at: '2026-10-01T00:00:00Z', repo_size_bytes: 0, retention_enabled: true, append_only: false,
    retention_needs_review: false, last_check_status: '', policy_count: 1, locks: [], maintenance: null,
  } as unknown as Destination
}

async function mountAs(role: 'admin' | 'user') {
  vi.mocked(api).mockResolvedValue({ data: { items: [destination('d1', 'nas'), destination('d2', 'usb')], total: 2 } })
  const pinia = createPinia()
  setActivePinia(pinia)
  useAuthStore().user = { id: 'u1', email: 'jane@example.com', display_name: 'Jane', role } as User
  const { wrapper } = await mountPage(DestinationsPage, {
    pinia,
    stubs: { DestinationSheet: true, ImportSnapshotsDialog: true, RouterLink: true },
  })
  return wrapper
}

describe('DestinationsPage bulk actions', () => {
  beforeEach(() => {
    vi.mocked(api).mockReset()
  })

  it('disables the checked destinations', async () => {
    const wrapper = await mountAs('admin')
    await wrapper.findAll('[data-testid="select-row"]')[1]!.trigger('click')
    await settle()
    await wrapper.get('[data-testid="bulk-disable"]').trigger('click')
    await settle()
    expect(api).toHaveBeenCalledWith('/api/v1/destinations/d2', { method: 'PATCH', body: { enabled: false } })
    expect(api).not.toHaveBeenCalledWith('/api/v1/destinations/d1', expect.anything())
    expect(wrapper.get('[data-testid="bulk-summary"]').text()).toContain('1 succeeded')
  })

  it('shows no checkboxes to the read-only user role', async () => {
    const wrapper = await mountAs('user')
    expect(wrapper.find('[data-testid="select-row"]').exists()).toBe(false)
  })
})
