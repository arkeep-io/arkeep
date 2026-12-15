import { beforeEach, describe, expect, it, vi } from 'vitest'
import { createPinia, setActivePinia } from 'pinia'
import { mountPage, settle } from '@/test/mount'
import { useAuthStore } from '@/stores/auth'
import { api } from '@/services/api'
import type { User } from '@/types'
import SnapshotsPage from './SnapshotsPage.vue'

vi.mock('@/services/api', () => ({
  api: vi.fn(),
  apiErrorMessage: (_e: unknown, fallback: string) => fallback,
}))

function snapshot(id: string) {
  return {
    id, restic_snapshot_id: `${id}abcdef0123456789`, policy_id: 'p1', policy_name: 'home', destination_id: 'd1',
    destination_name: 'nas', size_bytes: 1024, snapshot_at: '2026-10-01T00:00:00Z', created_at: '2026-10-01T00:00:00Z',
  }
}

describe('SnapshotsPage', () => {
  beforeEach(() => {
    vi.mocked(api).mockReset()
  })

  it('removes the checked snapshots from the list after confirming', async () => {
    vi.mocked(api).mockResolvedValue({ data: { items: [snapshot('s1'), snapshot('s2'), snapshot('s3')], total: 3 } })
    const pinia = createPinia()
    setActivePinia(pinia)
    useAuthStore().user = { id: 'u1', email: 'jane@example.com', display_name: 'Jane', role: 'admin' } as User
    const { wrapper } = await mountPage(SnapshotsPage, {
      pinia,
      stubs: { RestoreSheet: true, SnapshotDetailsSheet: true, RouterLink: true },
    })

    const boxes = wrapper.findAll('[data-testid="select-row"]')
    await boxes[0]!.trigger('click')
    await boxes[2]!.trigger('click')
    await settle()
    await wrapper.get('[data-testid="bulk-delete"]').trigger('click')
    await settle()
    // The dialog says the data stays in the repository.
    expect(wrapper.text()).toContain('Delete 2 snapshots?')
    expect(wrapper.text()).toContain('Their data stays in the repository')

    await wrapper.get('[data-testid="confirm-bulk-delete"]').trigger('click')
    await settle()
    expect(api).toHaveBeenCalledWith('/api/v1/snapshots/s1', { method: 'DELETE' })
    expect(api).toHaveBeenCalledWith('/api/v1/snapshots/s3', { method: 'DELETE' })
    expect(api).not.toHaveBeenCalledWith('/api/v1/snapshots/s2', expect.anything())
  })
})
