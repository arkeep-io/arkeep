import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import { i18n } from '@/i18n'
import LiveDuration from './LiveDuration.vue'

const start = '2026-12-15T10:00:00Z'

function mountAt(props: { endedAt: string | null; live?: boolean }) {
  return mount(LiveDuration, { props: { startedAt: start, ...props }, global: { plugins: [i18n] } })
}

describe('LiveDuration', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-12-15T10:00:05Z'))
  })
  afterEach(() => {
    vi.useRealTimers()
  })

  it('counts up every second while the job runs, without asking the server', async () => {
    const d = mountAt({ endedAt: null })
    expect(d.text()).toBe('5s')
    vi.advanceTimersByTime(3000)
    await nextTick()
    expect(d.text()).toBe('8s')
    vi.advanceTimersByTime(60_000)
    await nextTick()
    expect(d.text()).toBe('1m 8s')
    d.unmount()
  })

  it('stays fixed once the job ended', async () => {
    const d = mountAt({ endedAt: '2026-12-15T10:00:02Z' })
    vi.advanceTimersByTime(5000)
    await nextTick()
    expect(d.text()).toBe('2s')
    expect(vi.getTimerCount()).toBe(0)
  })

  it('does not count up for a step of a job that is no longer running', async () => {
    const d = mountAt({ endedAt: null, live: false })
    const shown = d.text()
    vi.advanceTimersByTime(5000)
    await nextTick()
    expect(d.text()).toBe(shown)
    expect(vi.getTimerCount()).toBe(0)
  })

  it('shares one timer between rows, stopped once none runs', () => {
    const a = mountAt({ endedAt: null })
    const b = mountAt({ endedAt: null })
    expect(vi.getTimerCount()).toBe(1)
    a.unmount()
    expect(vi.getTimerCount()).toBe(1)
    b.unmount()
    expect(vi.getTimerCount()).toBe(0)
  })

  it('stops ticking when the job ends', async () => {
    const d = mountAt({ endedAt: null })
    expect(vi.getTimerCount()).toBe(1)
    await d.setProps({ endedAt: '2026-12-15T10:00:06Z' })
    expect(d.text()).toBe('6s')
    expect(vi.getTimerCount()).toBe(0)
  })
})
