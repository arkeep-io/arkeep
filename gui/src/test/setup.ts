import { afterEach, beforeEach, vi } from 'vitest'
import { enableAutoUnmount } from '@vue/test-utils'
import { setLocale } from '@/i18n'

// Vue drops an event whose Date.now() is not later than the one at which its
// handler was attached, so a system clock that steps back between mount and
// click (WSL2 with two time sync services does, by seconds) loses the click
// and fails a test at random. Tests read a clock that only moves forward.
const monotonicNow = performance.now.bind(performance)
const clockOrigin = Date.now() - monotonicNow()
Date.now = () => Math.floor(clockOrigin + monotonicNow())

// Tests assert the English copy; pin the locale so a machine set to Chinese
// does not change which strings the suite sees.
beforeEach(() => setLocale('en'))

// jsdom has no matchMedia; pages read it for the theme and reduced motion.
// Every query answers "no match", as in a browser without the preference.
vi.stubGlobal('matchMedia', (query: string) => ({
  matches: false,
  media: query,
  onchange: null,
  addEventListener: () => {},
  removeEventListener: () => {},
  addListener: () => {},
  removeListener: () => {},
  dispatchEvent: () => false,
}))

// Unmount every component after each test, so pages attached to the
// document do not leak into the next one.
enableAutoUnmount(afterEach)
