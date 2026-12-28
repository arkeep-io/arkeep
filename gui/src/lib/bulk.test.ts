import { describe, expect, it, vi } from 'vitest'
import { runBulk, summarize } from './bulk'

vi.mock('@/services/api', () => ({
  apiErrorMessage: (e: unknown, fallback: string) => (e instanceof Error && e.message) || fallback,
}))

describe('runBulk', () => {
  it('runs the action on every item and reports each failure with its reason', async () => {
    const result = await runBulk(['a', 'b', 'c'], async (x) => {
      if (x === 'b') throw new Error('agent offline')
    }, 'Failed')
    expect(result.succeeded).toEqual(['a', 'c'])
    expect(result.failed).toEqual([{ item: 'b', error: 'agent offline' }])
  })

  it('runs a few at a time', async () => {
    let running = 0
    let peak = 0
    await runBulk(Array.from({ length: 10 }, (_, i) => i), async () => {
      running++
      peak = Math.max(peak, running)
      await new Promise((r) => setTimeout(r, 1))
      running--
    }, 'Failed', 3)
    expect(peak).toBe(3)
  })

  it('does nothing on an empty selection', async () => {
    const action = vi.fn()
    expect(await runBulk([], action, 'Failed')).toEqual({ succeeded: [], failed: [] })
    expect(action).not.toHaveBeenCalled()
  })
})

describe('summarize', () => {
  it('names the rows the action failed on', () => {
    const summary = summarize('Run Now', { succeeded: [{ n: 'a' }], failed: [{ item: { n: 'b' }, error: 'disabled' }] }, (x) => x.n)
    expect(summary).toEqual({ action: 'Run Now', succeeded: 1, failures: [{ name: 'b', error: 'disabled' }] })
  })
})
