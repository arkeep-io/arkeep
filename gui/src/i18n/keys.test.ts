import { describe, expect, it } from 'vitest'
import { i18n } from '@/i18n'

// Every literal message key in the GUI must exist in the source locale: a
// missing one renders the key itself (as 'API Tokens' did in a breadcrumb).
// Keys built at run time (t(item.labelKey)) are not covered here.
const sources = import.meta.glob<string>(['/src/**/*.{vue,ts}', '!/src/**/*.test.ts', '!/src/i18n/locales/**'], {
  query: '?raw',
  import: 'default',
  eager: true,
})

const KEY_PATTERNS = [
  /\$?\bt\(\s*'([^'$]+)'/g, // t('a.b'), $t('a.b'), i18n.global.t('a.b')
  /\bte\(\s*'([^'$]+)'/g,
  /keypath="([^"]+)"/g, // <i18n-t keypath="a.b">
  /breadcrumb:\s*'([^']+)'/g, // router meta, translated by AppLayout and App
]

function literalKeys(): Map<string, string> {
  const keys = new Map<string, string>()
  for (const [file, source] of Object.entries(sources)) {
    for (const pattern of KEY_PATTERNS) {
      for (const match of source.matchAll(pattern)) keys.set(match[1]!, file)
    }
  }
  return keys
}

describe('message keys', () => {
  it('finds the keys it checks', () => {
    expect(literalKeys().size).toBeGreaterThan(1000)
  })

  it('defines every literal key in English', () => {
    const missing = [...literalKeys()]
      .filter(([key]) => !i18n.global.te(key, 'en'))
      .map(([key, file]) => `${key} (${file})`)
    expect(missing).toEqual([])
  })
})
