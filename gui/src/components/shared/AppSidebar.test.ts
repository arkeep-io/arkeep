import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createPinia, setActivePinia } from 'pinia'
import { defineComponent, h } from 'vue'
import { flushPromises, mount } from '@vue/test-utils'
import { createMemoryHistory, createRouter } from 'vue-router'
import { i18n } from '@/i18n'
import { SidebarProvider, SidebarTrigger, useSidebar } from '@/components/ui/sidebar'
import { useAuthStore } from '@/stores/auth'
import type { User } from '@/types'
import AppSidebar from './AppSidebar.vue'

vi.mock('@/services/api', () => ({ api: vi.fn().mockResolvedValue({ data: {} }) }))

// mountSidebar mounts the real sidebar on /agents, on a phone or a desktop.
async function mountSidebar(mobile: boolean) {
  const original = window.matchMedia
  vi.stubGlobal('matchMedia', (query: string) => ({ ...original(query), matches: mobile && query.includes('max-width') }))
  const pinia = createPinia()
  setActivePinia(pinia)
  useAuthStore().user = { id: 'u1', email: 'jane@example.com', display_name: 'Jane', role: 'admin' } as User
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [{ path: '/:pathMatch(.*)*', component: { render: () => null } }],
  })
  await router.push('/agents')
  let sidebar!: NonNullable<ReturnType<typeof useSidebar>>
  const Probe = defineComponent({ setup: () => { sidebar = useSidebar()!; return () => null } })
  const wrapper = mount(SidebarProvider, {
    attachTo: document.body,
    slots: { default: () => [h(AppSidebar), h(SidebarTrigger), h(Probe)] },
    global: { plugins: [router, i18n, pinia], stubs: { UpgradeIndicator: true } },
  })
  await flushPromises()
  return { wrapper, router, sidebar }
}

function link(url: string): HTMLAnchorElement {
  return document.querySelector<HTMLAnchorElement>(`[data-sidebar="menu"] a[href="${url}"]`)!
}

describe('AppSidebar', () => {
  const matchMedia = window.matchMedia
  beforeEach(() => { document.body.innerHTML = '' })
  afterEach(() => { vi.stubGlobal('matchMedia', matchMedia) })

  it.each([
    ['another page', '/policies'],
    ['the current page', '/agents'],
  ])('closes on a phone after a link to %s', async (_, url) => {
    const { wrapper, router, sidebar } = await mountSidebar(true)
    await wrapper.get('[data-sidebar="trigger"]').trigger('click')
    await flushPromises()
    expect(sidebar.openMobile.value).toBe(true)

    link(url).click()
    await flushPromises()
    expect(router.currentRoute.value.path).toBe(url)
    expect(sidebar.openMobile.value).toBe(false)
    wrapper.unmount()
  })

  it('stays open on a desktop', async () => {
    const { wrapper, router, sidebar } = await mountSidebar(false)
    link('/policies').click()
    await flushPromises()
    expect(router.currentRoute.value.path).toBe('/policies')
    expect(sidebar.open.value).toBe(true)
    wrapper.unmount()
  })
})
