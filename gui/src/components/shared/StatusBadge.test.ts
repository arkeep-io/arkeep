import { describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'
import { WifiOff } from '@lucide/vue'
import { i18n } from '@/i18n'
import StatusBadge from './StatusBadge.vue'

function render(props: InstanceType<typeof StatusBadge>['$props']) {
  return mount(StatusBadge, { props, global: { plugins: [i18n] } })
}

describe('StatusBadge', () => {
  it('shows the generic label, the status icon and the status colour', () => {
    const w = render({ status: 'failing' })
    expect(w.text()).toBe('Failing')
    expect(w.attributes('data-status')).toBe('failing')
    expect(w.classes()).toContain('text-status-failing')
    expect(w.classes()).toContain('bg-status-failing-soft')
    const icon = w.get('svg')
    expect(icon.attributes('aria-hidden')).toBe('true')
    expect(icon.classes()).toContain('lucide-circle-x')
  })

  it('takes a label and an icon from the caller', () => {
    const w = render({ status: 'idle', label: 'Offline', icon: WifiOff })
    expect(w.text()).toBe('Offline')
    expect(w.get('svg').classes()).toContain('lucide-wifi-off')
  })

  it('renders without an icon when asked', () => {
    const w = render({ status: 'healthy', icon: null })
    expect(w.find('svg').exists()).toBe(false)
  })

  it('spins the default running icon, only when motion is allowed', () => {
    const w = render({ status: 'running' })
    expect(w.get('svg').classes()).toContain('motion-safe:animate-spin')
    const still = render({ status: 'running', spin: false })
    expect(still.get('svg').classes()).not.toContain('motion-safe:animate-spin')
  })
})
