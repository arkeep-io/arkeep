import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import { i18n } from '@/i18n'
import TimeAgo from './TimeAgo.vue'

const NOW = new Date('2026-12-03T12:00:00Z')

function render(props: InstanceType<typeof TimeAgo>['$props']) {
  return mount(TimeAgo, { props, global: { plugins: [i18n] } })
}

describe('TimeAgo', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    vi.setSystemTime(NOW)
  })
  afterEach(() => {
    vi.useRealTimers()
  })

  it('shows relative time with the absolute time as tooltip, in a <time>', () => {
    const w = render({ value: '2026-12-03T09:00:00Z' })
    const time = w.get('time')
    expect(time.text()).toBe('3h ago')
    expect(time.attributes('datetime')).toBe('2026-12-03T09:00:00.000Z')
    expect(time.attributes('title')).toMatch(/Dec 3, 2026/)
  })

  it('swaps them in absolute mode', () => {
    const w = render({ value: '2026-12-03T09:00:00Z', mode: 'absolute' })
    expect(w.get('time').text()).toMatch(/Dec 3, 2026/)
    expect(w.get('time').attributes('title')).toBe('3h ago')
  })

  it('keeps a short relative time on one line but lets a full date wrap in a narrow card', () => {
    expect(render({ value: '2026-12-03T09:00:00Z' }).get('time').classes()).toContain('whitespace-nowrap')
    expect(render({ value: '2026-12-03T09:00:00Z', mode: 'absolute' }).get('time').classes()).not.toContain('whitespace-nowrap')
  })

  it('keeps counting on the shared clock', async () => {
    const w = render({ value: '2026-12-03T11:59:30Z' })
    expect(w.text()).toBe('30s ago')
    vi.advanceTimersByTime(30_000)
    await nextTick()
    expect(w.text()).toBe('1m ago')
  })

  it('shows a fallback for a missing time', () => {
    expect(render({ value: null, fallback: 'Never' }).text()).toBe('Never')
    expect(render({ value: null }).find('time').exists()).toBe(false)
  })
})
