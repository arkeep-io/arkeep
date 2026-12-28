import { beforeEach, describe, expect, it, vi } from 'vitest'
import { mountPage, settle } from '@/test/mount'
import { api } from '@/services/api'
import { Select } from '@/components/ui/select'
import type { Destination, RetentionPreview } from '@/types'
import DestinationRetentionScopeSection from './DestinationRetentionScopeSection.vue'

vi.mock('@/services/api', () => ({
  api: vi.fn(),
  apiErrorMessage: (_e: unknown, fallback: string) => fallback,
}))

const destination = {
  id: 'd1',
  name: 'garage',
  type: 's3',
  retention_enabled: true,
  retention_agent_id: 'a1',
  retention_agent_name: 'icarus',
  repository_retention_available: true,
  retention_scope: 'policies',
  retention_group_by: 'host,paths,tags',
  retention_hosts: [],
  retention_tags: [],
} as unknown as Destination

const preview: RetentionPreview = {
  group_by: 'host,paths,tags',
  hosts: [],
  tags: [],
  keep_count: 3,
  remove_count: 2,
  remove_policy_count: 1,
  truncated: false,
  groups: [{
    host: 'helios',
    paths: ['/srv'],
    tags: [],
    keep_count: 3,
    remove_count: 2,
    remove_policy_count: 1,
    remove: [
      { id: 'aaaaaaaa11111111', time: '2020-01-01T00:00:00Z', hostname: 'helios', paths: ['/srv'], tags: [], policy_snapshot: false },
      { id: 'bbbbbbbb22222222', time: '2021-01-01T00:00:00Z', hostname: 'helios', paths: ['/srv'], tags: ['policy:p1'], policy_snapshot: true },
    ],
  }],
}

function mockApi() {
  vi.mocked(api).mockImplementation(async (url: string) => {
    if (url.endsWith('/retention-scope/preview')) return { data: preview }
    return { data: {} }
  })
}

async function mount(dest: Destination = destination) {
  const { wrapper } = await mountPage(DestinationRetentionScopeSection, { props: { destination: dest } })
  return wrapper
}

function calls(suffix: string) {
  return vi.mocked(api).mock.calls
    .filter(([url]) => (url as string).endsWith(suffix))
    .map(([, opts]) => (opts as { method: string; body: unknown }))
}

describe('DestinationRetentionScopeSection', () => {
  beforeEach(() => {
    vi.mocked(api).mockReset()
    mockApi()
  })

  it('shows the policies scope and offers no switch before a preview', async () => {
    const wrapper = await mount()
    expect(wrapper.find('[data-testid="retention-scope-badge"]').text()).toBe('Policy snapshots')
    expect(wrapper.find('[data-testid="retention-scope-enable"]').attributes('disabled')).toBeDefined()
    expect(wrapper.find('[data-testid="retention-scope-policies"]').exists()).toBe(false)
  })

  it('previews, then needs the destination name to enable the repository scope', async () => {
    const wrapper = await mount()
    await wrapper.find('#retention-scope-hosts').setValue('helios')
    await wrapper.find('[data-testid="retention-scope-preview"]').trigger('click')
    await settle()
    expect(calls('/retention-scope/preview')).toEqual([
      { method: 'POST', body: { group_by: 'host,paths,tags', hosts: ['helios'] } },
    ])
    expect(wrapper.find('[data-testid="retention-scope-summary"]').text())
      .toContain('Would remove 2 snapshot(s) and keep 3, in 1 group(s).')
    expect(wrapper.find('[data-testid="retention-scope-summary"]').text()).toContain('1 of the snapshots to remove were made by an Arkeep policy')
    const rows = wrapper.findAll('[data-testid="retention-scope-snapshot"]')
    expect(rows).toHaveLength(2)
    expect(rows[0].text()).toContain('aaaaaaaa')
    expect(rows[1].text()).toContain('Policy')

    const enable = () => wrapper.find('[data-testid="retention-scope-enable"]')
    expect(enable().attributes('disabled')).toBeUndefined()
    await enable().trigger('click')
    await settle()

    const confirm = () => wrapper.find('[data-testid="retention-scope-confirm"]')
    await wrapper.find('[data-testid="retention-scope-confirm-name"]').setValue('Garage')
    await confirm().trigger('click')
    await settle()
    expect(wrapper.text()).toContain('Type the destination name exactly')
    expect(calls('/retention-scope')).toHaveLength(0)

    await wrapper.find('[data-testid="retention-scope-confirm-name"]').setValue('garage')
    await confirm().trigger('click')
    await settle()
    expect(calls('/retention-scope')).toEqual([
      { method: 'PUT', body: { scope: 'repository', group_by: 'host,paths,tags', hosts: ['helios'], confirm: 'garage' } },
    ])
    expect(wrapper.emitted('changed')).toBeTruthy()
  })

  it('asks for a new preview when the settings change after one', async () => {
    const wrapper = await mount()
    await wrapper.find('[data-testid="retention-scope-preview"]').trigger('click')
    await settle()
    const enable = () => wrapper.find('[data-testid="retention-scope-enable"]')
    expect(enable().attributes('disabled')).toBeUndefined()

    wrapper.findComponent(Select).vm.$emit('update:modelValue', 'host,paths')
    await settle()
    expect(enable().attributes('disabled')).toBeDefined()
    expect(wrapper.find('[data-testid="retention-scope-result"]').exists()).toBe(false)

    await wrapper.find('[data-testid="retention-scope-preview"]').trigger('click')
    await settle()
    expect(calls('/retention-scope/preview')[1].body).toEqual({ group_by: 'host,paths' })
    expect(enable().attributes('disabled')).toBeUndefined()
  })

  it('does not preview invalid filters', async () => {
    const wrapper = await mount()
    await wrapper.find('#retention-scope-tags').setValue('a/b')
    await wrapper.find('[data-testid="retention-scope-preview"]').trigger('click')
    await settle()
    expect(calls('/retention-scope/preview')).toHaveLength(0)
    expect(wrapper.text()).toContain('Invalid tag "a/b"')
  })

  it('needs a new preview after the keep rules changed', async () => {
    const wrapper = await mount({ ...destination, retention_daily: 30 })
    await wrapper.find('[data-testid="retention-scope-preview"]').trigger('click')
    await settle()
    expect(wrapper.find('[data-testid="retention-scope-enable"]').attributes('disabled')).toBeUndefined()

    await wrapper.setProps({ destination: { ...destination, retention_daily: 1 } })
    expect(wrapper.find('[data-testid="retention-scope-enable"]').attributes('disabled')).toBeDefined()
  })

  it('goes back to policy snapshots without a preview', async () => {
    const wrapper = await mount({ ...destination, retention_scope: 'repository', retention_hosts: ['helios'] })
    expect(wrapper.find('[data-testid="retention-scope-badge"]').text()).toBe('Whole repository')
    expect(wrapper.find('[data-testid="retention-scope-current"]').text()).toContain('Only hosts: helios.')
    // The stored settings are already on: nothing to save.
    expect(wrapper.find('[data-testid="retention-scope-enable"]').attributes('disabled')).toBeDefined()
    await wrapper.find('[data-testid="retention-scope-policies"]').trigger('click')
    await settle()
    expect(calls('/retention-scope')).toEqual([{ method: 'PUT', body: { scope: 'policies' } }])
    expect(wrapper.emitted('changed')).toBeTruthy()
  })

  it('blocks the preview when the maintenance agent is too old', async () => {
    const wrapper = await mount({ ...destination, repository_retention_available: false })
    expect(wrapper.find('[data-testid="retention-scope-blocked"]').text()).toContain('icarus does not support repository-wide retention')
    expect(wrapper.find('[data-testid="retention-scope-preview"]').attributes('disabled')).toBeDefined()
  })

  it('blocks the preview without a maintenance agent', async () => {
    const wrapper = await mount({ ...destination, retention_agent_id: '' })
    expect(wrapper.find('[data-testid="retention-scope-blocked"]').text()).toContain('Assign a maintenance agent')
  })

  it('shows a failed preview', async () => {
    vi.mocked(api).mockRejectedValue(new Error('boom'))
    const wrapper = await mount()
    await wrapper.find('[data-testid="retention-scope-preview"]').trigger('click')
    await settle()
    expect(wrapper.text()).toContain('The preview failed')
    expect(wrapper.find('[data-testid="retention-scope-enable"]').attributes('disabled')).toBeDefined()
  })
})
