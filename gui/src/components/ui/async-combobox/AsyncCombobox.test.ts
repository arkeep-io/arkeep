import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises } from '@vue/test-utils'
import { mountPage } from '@/test/mount'
import { api } from '@/services/api'
import AsyncCombobox from './AsyncCombobox.vue'

vi.mock('@/services/api', async (importActual) => ({
  ...(await importActual<typeof import('@/services/api')>()),
  api: vi.fn(),
}))

describe('AsyncCombobox', () => {
  beforeEach(() => {
    vi.mocked(api).mockReset().mockResolvedValue({ data: { items: [{ id: 'a1', name: 'Agent 1' }], total: 1 } })
  })
  afterEach(() => {
    vi.useRealTimers()
  })

  it('focuses the search box when it opens, without an error', async () => {
    const { wrapper } = await mountPage(AsyncCombobox, {
      props: { endpoint: '/api/v1/agents', modelValue: '' },
      attachTo: document.body,
    })
    vi.useFakeTimers()

    await wrapper.find('button').trigger('click')
    // The focus is deferred until the panel has rendered; a thrown error in
    // the timer fails this call.
    expect(() => vi.runAllTimers()).not.toThrow()
    vi.useRealTimers()
    await flushPromises()

    const input = wrapper.find('input')
    expect(input.exists()).toBe(true)
    expect(document.activeElement).toBe(input.element)
    expect(wrapper.text()).toContain('Agent 1')
    wrapper.unmount()
  })
})
