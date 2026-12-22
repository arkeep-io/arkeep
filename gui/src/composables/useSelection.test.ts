import { describe, expect, it } from 'vitest'
import { nextTick, ref } from 'vue'
import { useSelection } from './useSelection'

const rows = (...ids: string[]) => ids.map((id) => ({ id, open: id !== 'done' }))

describe('useSelection', () => {
  it('checks rows one by one, then all, then none', () => {
    const items = ref(rows('a', 'b'))
    const s = useSelection(items)
    expect(s.allState.value).toBe(false)
    s.toggle(items.value[0]!, true)
    expect(s.allState.value).toBe('indeterminate')
    s.toggleAll()
    expect(s.allState.value).toBe(true)
    expect(s.count.value).toBe(2)
    s.toggleAll()
    expect(s.count.value).toBe(0)
  })

  it('leaves out rows no action applies to', () => {
    const items = ref(rows('a', 'done'))
    const s = useSelection(items, (r) => r.open)
    s.toggle(items.value[1]!, true)
    expect(s.count.value).toBe(0)
    s.toggleAll()
    expect(s.selected.value.map((r) => r.id)).toEqual(['a'])
    expect(s.allState.value).toBe(true)
  })

  it('keeps the rows still listed after a refresh, and drops the others', async () => {
    const items = ref(rows('a', 'b'))
    const s = useSelection(items)
    s.toggleAll()
    items.value = rows('b', 'c')
    await nextTick()
    expect(s.selected.value.map((r) => r.id)).toEqual(['b'])
  })

  it('keeps only the given rows', () => {
    const items = ref(rows('a', 'b', 'c'))
    const s = useSelection(items)
    s.toggleAll()
    s.keep([items.value[2]!])
    expect(s.selected.value.map((r) => r.id)).toEqual(['c'])
  })
})
