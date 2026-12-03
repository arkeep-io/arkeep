import { beforeEach, describe, expect, it, vi } from 'vitest'
import { createPinia, setActivePinia } from 'pinia'
import { mountPage, settle } from '@/test/mount'
import { useAuthStore } from '@/stores/auth'
import { api } from '@/services/api'
import type { Destination, Job, User } from '@/types'
import DestinationDetailPage from './DestinationDetailPage.vue'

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
  repo_size_updated_at: '2026-11-01T03:00:00Z',
  repo_initialized_at: '2026-10-01T03:00:00Z',
  retention_enabled: false,
  append_only: false,
  retention_needs_review: false,
  retention_agent_id: '',
  policy_count: 1,
  locks: [],
} as unknown as Destination

// mountAs mounts the page for a signed-in user of the given role, with the
// destination the API returns.
async function mountAs(role: 'admin' | 'user', dest: Destination = destination, checkJobs: Job[] = []) {
  vi.mocked(api).mockImplementation(async (url: string) => {
    if (url.includes('/jobs') && url.includes('type=check')) return { data: { items: checkJobs, total: checkJobs.length } }
    if (url.includes('/jobs')) return { data: { items: [], total: 0 } }
    if (url.endsWith('/reset-repository')) return { data: { ...dest, repo_initialized_at: '' } }
    return { data: dest }
  })
  const pinia = createPinia()
  setActivePinia(pinia)
  useAuthStore().user = { id: 'u1', email: 'jane@example.com', display_name: 'Jane', role } as User
  const { wrapper } = await mountPage(DestinationDetailPage, { pinia, stubs: { DestinationSheet: true, RouterLink: true } })
  return wrapper
}

describe('DestinationDetailPage', () => {
  beforeEach(() => {
    vi.mocked(api).mockReset()
  })

  it('lets an admin start a new repository after confirming', async () => {
    const wrapper = await mountAs('admin')

    await wrapper.find('[data-testid="reset-repository"]').trigger('click')
    await settle()
    expect(wrapper.text()).toContain('Start a new repository?')

    await wrapper.find('[data-testid="confirm-reset-repository"]').trigger('click')
    await settle()

    expect(api).toHaveBeenCalledWith(expect.stringMatching(/\/reset-repository$/), { method: 'POST' })
    // The repository is no longer recorded, so the action has nothing left to do.
    expect(wrapper.find('[data-testid="reset-repository"]').exists()).toBe(false)
  })

  it('does not offer it before any backup reached the repository', async () => {
    const wrapper = await mountAs('admin', { ...destination, repo_initialized_at: '' })
    expect(wrapper.find('[data-testid="reset-repository"]').exists()).toBe(false)
  })

  it('shows a maintenance still waiting for running jobs as entering in its header', async () => {
    const wrapper = await mountAs('user', {
      ...destination,
      maintenance: { since: '2026-11-21T10:00:00Z', by: 'jane@example.com', repair_job_id: '', effective: false },
    } as Destination)
    const badges = wrapper.findAll('[data-testid="maintenance-badge"]')
    expect(badges.length).toBeGreaterThan(0)
    for (const b of badges) expect(b.text()).toBe('Entering maintenance')
  })

  it('does not offer it to the read-only user role', async () => {
    const wrapper = await mountAs('user')
    expect(wrapper.find('[data-testid="reset-repository"]').exists()).toBe(false)
  })

  describe('delete rights', () => {
    const s3 = { ...destination, type: 's3', config: '{"bucket":"b","endpoint":"s3.example.com"}' } as Destination

    it('warns when every backup host receives the only credentials', async () => {
      const wrapper = await mountAs('user', { ...s3, has_maintenance_credentials: false })
      expect(wrapper.find('[data-testid="delete-rights-shared"]').exists()).toBe(true)
    })

    it('names the maintenance agent when it alone has the maintenance credentials', async () => {
      const wrapper = await mountAs('user', { ...s3, has_maintenance_credentials: true, retention_agent_name: 'vault-host' })
      const section = wrapper.find('[data-testid="delete-rights"]')
      expect(section.text()).toContain('Only vault-host, the maintenance agent, receives the maintenance credentials.')
      expect(wrapper.find('[data-testid="delete-rights-shared"]').exists()).toBe(false)
    })

    it('says nobody deletes from an append-only destination', async () => {
      const wrapper = await mountAs('user', { ...s3, append_only: true })
      expect(wrapper.find('[data-testid="delete-rights"]').text()).toContain('Arkeep never deletes snapshots')
    })

    it('leaves it to the storage for a local destination', async () => {
      const wrapper = await mountAs('user')
      expect(wrapper.find('[data-testid="delete-rights"]').text()).toContain('the storage itself decides who can delete')
      expect(wrapper.find('[data-testid="delete-rights-shared"]').exists()).toBe(false)
    })
  })

  it('shows the rolling check cycle, when all data was last read, and the recent checks', async () => {
    const rolling = {
      ...destination, check_enabled: true, check_schedule: '0 3 * * *', check_mode: 'rolling', check_rolling_parts: 30, check_rolling_next: 4,
      last_full_coverage_at: '2026-11-20T03:00:00Z',
    } as unknown as Destination
    const check = {
      id: 'j1', type: 'check', status: 'succeeded', error: '', created_at: '2026-12-01T03:00:00Z',
      started_at: '2026-12-01T03:00:00Z', ended_at: '2026-12-01T03:02:05Z',
      params: { mode: 'rolling', part: 3, parts: 30 },
    } as unknown as Job
    const wrapper = await mountAs('user', rolling, [check])

    expect(wrapper.text()).toContain('All data over 30 runs (part 4 next)')
    expect(wrapper.find('[data-testid="full-coverage"]').text()).not.toContain('Not yet')
    const history = wrapper.find('[data-testid="check-history"]')
    expect(history.text()).toContain('Part 3 of 30 of the data')
    expect(history.text()).toContain('2m 5s')
    expect(vi.mocked(api).mock.calls.some(([url]) => String(url).includes('&type=check&limit=5'))).toBe(true)
  })

  it('says when a rolling cycle has not completed yet', async () => {
    const rolling = { ...destination, check_enabled: true, check_schedule: '0 3 * * *', check_mode: 'rolling', check_rolling_parts: 30, check_rolling_next: 1, last_full_coverage_at: '' } as unknown as Destination
    const wrapper = await mountAs('user', rolling)
    expect(wrapper.find('[data-testid="full-coverage"]').text()).toContain('Not yet')
    expect(wrapper.find('[data-testid="check-history"]').exists()).toBe(false)
  })
})
