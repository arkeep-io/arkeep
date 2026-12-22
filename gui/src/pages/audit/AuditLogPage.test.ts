import { describe, expect, it, vi } from 'vitest'
import { mountPage } from '@/test/mount'
import type { AuditLog } from '@/types'
import AuditLogPage from './AuditLogPage.vue'

const { api } = vi.hoisted(() => ({ api: vi.fn() }))
vi.mock('@/services/api', () => ({
  api,
  apiErrorMessage: (_e: unknown, fallback: string) => fallback,
}))
vi.mock('@/composables/useLiveRefresh', () => ({ useLiveRefresh: () => {} }))

function entry(id: string, tokenName: string): AuditLog {
  return {
    id,
    user_id: 'u1',
    user_email: 'jane@example.com',
    action: 'agent.update',
    resource_type: 'agent',
    resource_id: 'a1',
    details: {},
    ip_address: '192.0.2.1',
    created_at: '2026-11-23T10:00:00Z',
    api_token_id: tokenName ? 't1' : null,
    api_token_name: tokenName,
  }
}

describe('AuditLogPage', () => {
  it('says which API token an action was made with', async () => {
    api.mockResolvedValue({ data: { items: [entry('e1', 'Ansible'), entry('e2', '')], total: 2 } })
    const { wrapper } = await mountPage(AuditLogPage, { path: '/audit' })

    const tokens = wrapper.findAll('[data-testid="audit-api-token"]')
    expect(tokens).toHaveLength(1)
    expect(tokens[0]!.text()).toBe('via API token Ansible')
  })
})
