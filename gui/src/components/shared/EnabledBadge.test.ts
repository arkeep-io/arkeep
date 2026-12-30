import { describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'
import { i18n } from '@/i18n'
import EnabledBadge from './EnabledBadge.vue'

describe('EnabledBadge', () => {
  it('shows an enabled item in green, like the other healthy states', () => {
    const badge = mount(EnabledBadge, { props: { enabled: true }, global: { plugins: [i18n] } })
    expect(badge.text()).toBe('Enabled')
    expect(badge.classes()).toContain('text-status-healthy')
  })

  it('shows a disabled item muted', () => {
    const badge = mount(EnabledBadge, { props: { enabled: false }, global: { plugins: [i18n] } })
    expect(badge.text()).toBe('Disabled')
    expect(badge.classes().some((c) => c.includes('green'))).toBe(false)
  })
})
