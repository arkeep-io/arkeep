import { describe, expect, it } from 'vitest'
import type { Job } from '@/types'
import { checkParams, checkParamsLabel } from './check'

describe('checkParamsLabel', () => {
  it.each([
    ['structure', { mode: 'structure' }, 'Structure only'],
    ['subset', { mode: 'subset', subset_percent: 5 }, '5% of the data'],
    ['full', { mode: 'full' }, 'All data'],
    ['rolling', { mode: 'rolling', part: 3, parts: 30 }, 'Part 3 of 30 of the data'],
  ])('describes a %s check', (_, params, want) => {
    expect(checkParamsLabel({ type: 'check', params } as Pick<Job, 'type' | 'params'>)).toBe(want)
  })

  it('ignores jobs without check params', () => {
    expect(checkParamsLabel({ type: 'check', params: null })).toBe('')
    expect(checkParams({ type: 'repair', params: { action: 'repair-index' } } as Pick<Job, 'type' | 'params'>)).toBeNull()
  })
})
