import { computed, ref, watch, type Ref } from 'vue'

// useSelection tracks the rows checked in a list for a bulk action. It holds
// ids, so a live refresh keeps the rows still listed checked; a row that
// leaves the list (another page, a filter, a deletion) leaves the selection.
// selectable, when given, excludes rows no bulk action applies to (a job
// that already ended cannot be cancelled).
export function useSelection<T extends { id: string }>(items: Ref<T[]>, selectable: (item: T) => boolean = () => true) {
  const ids = ref<Set<string>>(new Set())

  watch(items, (list) => {
    const kept = new Set(list.filter(selectable).map((i) => i.id))
    const next = new Set([...ids.value].filter((id) => kept.has(id)))
    if (next.size !== ids.value.size) ids.value = next
  })

  const candidates = computed(() => items.value.filter(selectable))
  const selected = computed(() => items.value.filter((i) => ids.value.has(i.id)))
  const count = computed(() => selected.value.length)

  // allState drives the header checkbox: checked, unchecked or indeterminate.
  const allState = computed<boolean | 'indeterminate'>(() => {
    if (count.value === 0) return false
    return count.value === candidates.value.length ? true : 'indeterminate'
  })

  function isSelected(item: T): boolean {
    return ids.value.has(item.id)
  }

  function toggle(item: T, on: boolean) {
    if (!selectable(item)) return
    const next = new Set(ids.value)
    if (on) next.add(item.id)
    else next.delete(item.id)
    ids.value = next
  }

  // toggleAll checks every selectable row of the list, or none when they are
  // all checked already.
  function toggleAll() {
    ids.value = allState.value === true ? new Set() : new Set(candidates.value.map((i) => i.id))
  }

  // keep leaves only the given rows checked: after a bulk action, the ones
  // it failed on, to retry or look at.
  function keep(rows: T[]) {
    ids.value = new Set(rows.map((r) => r.id))
  }

  function clear() {
    ids.value = new Set()
  }

  return { selected, count, allState, isSelected, toggle, toggleAll, keep, clear }
}
