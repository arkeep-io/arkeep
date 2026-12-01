import { describe, expect, it } from 'vitest'
import { i18n } from '@/i18n'

const t = i18n.global.t

describe('English messages', () => {
  it('keeps a literal pipe in the command placeholder', () => {
    expect(t('policySheet.commandPlaceholder')).toBe('pg_dump -U postgres mydb | gzip')
  })

  it('shows the preset time it is given', () => {
    expect(t('policySheet.schedulePresets.dailyAt', { time: '03:00' })).toBe('Daily at 03:00')
  })

  it.each([
    [1, 1, '1 of 1 destination with integrity checks failed its last check.'],
    [1, 3, '1 of 3 destinations with integrity checks failed its last check.'],
    [2, 3, '2 of 3 destinations with integrity checks failed their last check.'],
  ])('words %i failed of %i checked', (failed, total, want) => {
    const destinations = t('dashboard.checksFailedDestinations', total)
    expect(t('dashboard.checksFailed', failed, { named: { failed, destinations } })).toBe(want)
  })
})
