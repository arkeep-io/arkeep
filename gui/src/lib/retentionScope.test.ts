import { describe, expect, it } from 'vitest'
import type { Destination } from '@/types'
import {
  buildEnableRequest,
  buildPreviewRequest,
  describeScope,
  formFromDestination,
  previewKey,
  retentionScopeFormSchema,
  sameAsStored,
} from './retentionScope'

const policies = {
  retention_scope: 'policies',
  retention_group_by: 'host,paths,tags',
  retention_hosts: [],
  retention_tags: [],
} as unknown as Destination

const repository = {
  retention_scope: 'repository',
  retention_group_by: 'host,paths',
  retention_hosts: ['helios'],
  retention_tags: ['legacy', 'nightly'],
} as unknown as Destination

describe('formFromDestination', () => {
  it('starts from the stored settings', () => {
    expect(formFromDestination(repository)).toEqual({ groupBy: 'host,paths', hosts: 'helios', tags: 'legacy nightly' })
  })

  it('defaults to host,paths,tags when nothing is stored', () => {
    expect(formFromDestination({} as Destination)).toEqual({ groupBy: 'host,paths,tags', hosts: '', tags: '' })
  })
})

describe('buildPreviewRequest', () => {
  it('leaves out empty filters', () => {
    expect(buildPreviewRequest({ groupBy: 'host,paths,tags', hosts: ' ', tags: '' })).toEqual({ group_by: 'host,paths,tags' })
  })

  it('splits the filters', () => {
    expect(buildPreviewRequest({ groupBy: 'host,paths', hosts: 'helios, selene', tags: 'legacy' })).toEqual({
      group_by: 'host,paths', hosts: ['helios', 'selene'], tags: ['legacy'],
    })
  })
})

describe('buildEnableRequest', () => {
  it('switches to the repository scope with the confirmation', () => {
    expect(buildEnableRequest({ groupBy: 'host,paths', hosts: 'helios', tags: '' }, 'garage')).toEqual({
      scope: 'repository', group_by: 'host,paths', hosts: ['helios'], confirm: 'garage',
    })
  })
})

describe('previewKey and sameAsStored', () => {
  const dest = { config: '{}', retention_daily: 7 } as Destination
  it('ignores how the filters are written', () => {
    expect(previewKey({ groupBy: 'host,paths', hosts: 'a,b', tags: '' }, dest)).toBe(previewKey({ groupBy: 'host,paths', hosts: ' a  b ', tags: '' }, dest))
    expect(previewKey({ groupBy: 'host,paths', hosts: 'a', tags: '' }, dest)).not.toBe(previewKey({ groupBy: 'host,paths,tags', hosts: 'a', tags: '' }, dest))
  })

  it('compares the form with the stored settings', () => {
    expect(sameAsStored({ groupBy: 'host,paths', hosts: 'helios', tags: 'legacy,nightly' }, repository)).toBe(true)
    expect(sameAsStored({ groupBy: 'host,paths', hosts: '', tags: 'legacy,nightly' }, repository)).toBe(false)
  })
})

describe('retentionScopeFormSchema', () => {
  const parse = (hosts: string, tags = '') => retentionScopeFormSchema.safeParse({ groupBy: 'host,paths,tags', hosts, tags })

  it('accepts valid filters', () => {
    expect(parse('helios selene.local', 'legacy policy:abc user@example').success).toBe(true)
  })

  it('rejects an invalid host or tag', () => {
    const host = parse('-bad')
    expect(host.success).toBe(false)
    expect(host.error?.issues[0].message).toContain('Invalid host "-bad"')
    expect(parse('', 'a b,c/d').success).toBe(false)
  })

  it('rejects duplicates and too many values', () => {
    expect(parse('a a').error?.issues[0].message).toContain('Duplicate host "a"')
    const many = Array.from({ length: 21 }, (_, i) => `h${i}`).join(' ')
    expect(parse(many).error?.issues[0].message).toContain('At most 20 host filters')
  })

  it('rejects an unknown grouping', () => {
    expect(retentionScopeFormSchema.safeParse({ groupBy: 'paths', hosts: '', tags: '' }).success).toBe(false)
  })
})

describe('describeScope', () => {
  it('describes the policies scope', () => {
    expect(describeScope(policies)).toContain('only the snapshots of the policies')
  })

  it('describes the repository scope with its filters', () => {
    const text = describeScope(repository)
    expect(text).toContain('grouped by Host and paths')
    expect(text).toContain('Only hosts: helios.')
    expect(text).toContain('Only tags: legacy, nightly.')
  })
})
