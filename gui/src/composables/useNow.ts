import { computed, onScopeDispose, ref, watch, type Ref } from 'vue'

// One clock for the whole page: every component showing a running duration
// reads the same now, which a single timer advances every second while at
// least one of them is active. Nothing is asked of the server.
const now = ref(Date.now())
let users = 0
let timer: ReturnType<typeof setInterval> | undefined

function acquire() {
  if (users++ === 0) {
    now.value = Date.now()
    timer = setInterval(() => { now.value = Date.now() }, 1000)
  }
}

function release() {
  if (--users === 0) {
    clearInterval(timer)
    timer = undefined
  }
}

// useNow returns the current time in milliseconds, advancing every second
// while active is true (a finished job needs no clock).
export function useNow(active: Ref<boolean>): Readonly<Ref<number>> {
  let holding = false
  const sync = (on: boolean) => {
    if (on && !holding) acquire()
    if (!on && holding) release()
    holding = on
  }
  watch(active, sync, { immediate: true })
  onScopeDispose(() => sync(false))
  return computed(() => now.value)
}
