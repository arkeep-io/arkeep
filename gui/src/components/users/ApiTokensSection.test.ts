import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createPinia, setActivePinia } from 'pinia'
import { mountPage, settle } from '@/test/mount'
import { api } from '@/services/api'
import { useAuthStore } from '@/stores/auth'
import type { ApiToken, User } from '@/types'
import ApiTokensSection from './ApiTokensSection.vue'

vi.mock('@/services/api', async (importActual) => ({
  ...(await importActual<typeof import('@/services/api')>()),
  api: vi.fn(),
}))

const existing: ApiToken = {
  id: 't1',
  name: 'Home Assistant',
  hint: 'ark_Ab3x',
  scope: 'read',
  expires_at: null,
  last_used_at: null,
  created_at: '2026-11-23T10:00:00Z',
}

// openSection mounts the section with the given tokens, signed in with role;
// creating a token answers with a new one.
async function openSection(tokens: ApiToken[], role: 'admin' | 'user' = 'user') {
  vi.mocked(api).mockImplementation((url: string, opts?: any) => {
    if (url === '/api/v1/users/me/api-tokens' && opts?.method === 'POST') {
      return Promise.resolve({ data: { ...existing, id: 't2', name: opts.body.name, scope: opts.body.scope, token: 'ark_secret-token-value' } })
    }
    if (url === '/api/v1/users/me/api-tokens') return Promise.resolve({ data: tokens })
    return Promise.resolve(undefined)
  })
  const pinia = createPinia()
  setActivePinia(pinia)
  useAuthStore().user = { id: 'u1', email: 'jane@example.com', display_name: 'Jane', role } as User
  const { wrapper } = await mountPage(ApiTokensSection, { attachTo: document.body, pinia })
  return wrapper
}

// choose picks value in the select whose trigger has the given id.
async function choose(wrapper: Awaited<ReturnType<typeof openSection>>, triggerId: string, value: string) {
  const select = wrapper.findAllComponents({ name: 'Select' }).find((s) => s.find(`#${triggerId}`).exists())!
  select.vm.$emit('update:modelValue', value)
  await settle()
}

// postBody returns the body of the token creation, if any.
function postBody() {
  return vi.mocked(api).mock.calls.find(([, o]) => (o as any)?.method === 'POST')?.[1]?.body
}

const click = async (wrapper: Awaited<ReturnType<typeof openSection>>, label: string) => {
  await wrapper.findAll('button').filter((b) => b.text() === label).at(-1)!.trigger('click')
  await settle()
}

describe('ApiTokensSection', () => {
  beforeEach(() => {
    vi.mocked(api).mockReset()
  })

  it('lists the tokens without their value', async () => {
    const wrapper = await openSection([existing])

    expect(wrapper.text()).toContain('Home Assistant')
    expect(wrapper.text()).toContain('ark_Ab3x…')
    expect(wrapper.text()).toContain('No expiry')
    expect(wrapper.text()).toContain('Last used never')
  })

  it('requires a name', async () => {
    const wrapper = await openSection([])
    await click(wrapper, 'Create token')
    await click(wrapper, 'Create')

    expect(wrapper.text()).toContain('Name is required')
    expect(vi.mocked(api).mock.calls.some(([, o]) => (o as any)?.method === 'POST')).toBe(false)
  })

  it('creates a token expiring in a year and shows it once', async () => {
    const wrapper = await openSection([])
    await click(wrapper, 'Create token')
    await wrapper.find('#api-token-name').setValue('  HA  ')
    await click(wrapper, 'Create')

    expect(api).toHaveBeenCalledWith('/api/v1/users/me/api-tokens', {
      method: 'POST',
      body: { name: 'HA', scope: 'read', expires_in_days: 365 },
    })
    expect(wrapper.find('[data-testid="created-api-token"]').text()).toBe('ark_secret-token-value')

    await click(wrapper, 'Done')
    expect(wrapper.find('[data-testid="created-api-token"]').exists()).toBe(false)
    expect(wrapper.text()).not.toContain('ark_secret-token-value')
  })

  describe('expiry', () => {
    // A fixed "now", so the calendar shows a known month. Only Date is faked:
    // the page's timers and promises run as usual.
    beforeEach(() => {
      vi.useFakeTimers({ toFake: ['Date'] })
      vi.setSystemTime(new Date(2026, 10, 10, 9, 0))
    })
    afterEach(() => {
      vi.useRealTimers()
    })

    it('offers 7 days first and says when the token expires', async () => {
      const wrapper = await openSection([])
      await click(wrapper, 'Create token')
      await choose(wrapper, 'api-token-expiry', '7')
      await wrapper.find('#api-token-name').setValue('HA')

      const expected = new Date(2026, 10, 17).toLocaleDateString(undefined, { dateStyle: 'long' })
      expect(document.body.textContent).toContain(`The token will expire on ${expected}.`)
      await click(wrapper, 'Create')
      expect(postBody()).toEqual({ name: 'HA', scope: 'read', expires_in_days: 7 })
    })

    it('says a token without expiry never expires', async () => {
      const wrapper = await openSection([])
      await click(wrapper, 'Create token')
      await choose(wrapper, 'api-token-expiry', 'never')
      await wrapper.find('#api-token-name').setValue('HA')

      expect(document.body.textContent).toContain('The token will never expire.')
      await click(wrapper, 'Create')
      expect(postBody()).toEqual({ name: 'HA', scope: 'read', expires_in_days: null })
    })

    it('requires a date for a custom expiry', async () => {
      const wrapper = await openSection([])
      await click(wrapper, 'Create token')
      await choose(wrapper, 'api-token-expiry', 'custom')
      await wrapper.find('#api-token-name').setValue('HA')
      await click(wrapper, 'Create')

      expect(document.querySelector('[data-slot="field-error"]')?.textContent).toContain('Pick a date')
      expect(postBody()).toBeUndefined()
    })

    it('sends the end of the day picked in the calendar', async () => {
      const wrapper = await openSection([])
      await click(wrapper, 'Create token')
      await choose(wrapper, 'api-token-expiry', 'custom')
      await wrapper.find('#api-token-name').setValue('HA')

      await wrapper.find('#api-token-expiry-date').trigger('click')
      await settle()
      // Today and earlier days cannot be picked.
      expect(document.querySelector('[data-value="2026-11-10"]')?.hasAttribute('data-disabled')).toBe(true)
      const day = document.querySelector<HTMLElement>('[data-value="2026-11-20"]')!
      day.click()
      await settle()

      const expected = new Date(2026, 10, 20).toLocaleDateString(undefined, { dateStyle: 'long' })
      expect(wrapper.find('#api-token-expiry-date').text()).toContain(expected)
      await click(wrapper, 'Create')
      expect(postBody()).toEqual({ name: 'HA', scope: 'read', expires_at: new Date(2026, 10, 20, 23, 59, 59).toISOString() })
    })
  })

  describe('scope', () => {
    it('shows the scope of each token', async () => {
      const wrapper = await openSection([existing, { ...existing, id: 't3', name: 'Ansible', scope: 'write' }], 'admin')

      expect(wrapper.findAll('[data-testid="api-token-scope"]').map((b) => b.text())).toEqual(['Read', 'Write'])
    })

    it('tells a user that their role creates read tokens only', async () => {
      const wrapper = await openSection([])
      await click(wrapper, 'Create token')

      const help = wrapper.find('[data-testid="api-token-scope-help"]').text()
      expect(help).toContain('It cannot change anything or start a job.')
      expect(help).toContain('Your role can create read tokens only.')
    })

    it('lets an admin create a write token and says what it may do', async () => {
      const wrapper = await openSection([], 'admin')
      await click(wrapper, 'Create token')
      await choose(wrapper, 'api-token-scope', 'write')
      await wrapper.find('#api-token-name').setValue('Ansible')

      const help = wrapper.find('[data-testid="api-token-scope-help"]').text()
      expect(help).toContain('Keep it as safe as an admin password.')
      expect(help).toContain('No token can manage users, passwords, two-factor authentication, API tokens, OIDC or SMTP.')
      await click(wrapper, 'Create')
      expect(postBody()).toEqual({ name: 'Ansible', scope: 'write', expires_in_days: 365 })
    })

    it('lets an admin create an operate token', async () => {
      const wrapper = await openSection([], 'admin')
      await click(wrapper, 'Create token')
      await choose(wrapper, 'api-token-scope', 'operate')
      await wrapper.find('#api-token-name').setValue('CI')

      expect(wrapper.find('[data-testid="api-token-scope-help"]').text()).toContain('It cannot change the configuration.')
      await click(wrapper, 'Create')
      expect(postBody()).toEqual({ name: 'CI', scope: 'operate', expires_in_days: 365 })
    })
  })

  it('revokes a token after confirmation', async () => {
    const wrapper = await openSection([existing])
    await click(wrapper, 'Revoke')
    expect(wrapper.text()).toContain('Revoke API token?')
    await click(wrapper, 'Revoke')

    expect(api).toHaveBeenCalledWith('/api/v1/users/me/api-tokens/t1', { method: 'DELETE' })
  })
})
