import { describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'
import { i18n } from '@/i18n'
import StatusDot from './StatusDot.vue'

function render(props: InstanceType<typeof StatusDot>['$props']) {
  return mount(StatusDot, { props, global: { plugins: [i18n] } })
}

describe('StatusDot', () => {
  it('carries its label for screen readers and as a tooltip', () => {
    const w = render({ status: 'healthy', label: 'Succeeded, Dec 3' })
    expect(w.get('.sr-only').text()).toBe('Succeeded, Dec 3')
    expect(w.attributes('title')).toBe('Succeeded, Dec 3')
    expect(w.find('.bg-status-healthy-solid').exists()).toBe(true)
  })

  it('falls back to the generic status name', () => {
    expect(render({ status: 'stale' }).get('.sr-only').text()).toBe('Overdue')
  })

  it('pulses while running unless told not to', () => {
    expect(render({ status: 'running' }).find('.motion-safe\\:animate-ping').exists()).toBe(true)
    expect(render({ status: 'running', pulse: false }).find('.motion-safe\\:animate-ping').exists()).toBe(false)
    expect(render({ status: 'failing' }).find('.motion-safe\\:animate-ping').exists()).toBe(false)
  })

  it('hides itself from assistive technology when decorative', () => {
    const w = render({ status: 'failing', decorative: true })
    expect(w.attributes('aria-hidden')).toBe('true')
    expect(w.find('.sr-only').exists()).toBe(false)
    expect(w.attributes('title')).toBeUndefined()
  })
})
