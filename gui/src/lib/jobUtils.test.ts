import { afterEach, describe, expect, it } from 'vitest'
import { i18n } from '@/i18n'
import { checkPercent, checkPhaseLabel, progressPercent } from './jobUtils'

describe('progressPercent', () => {
    it('converts restic fraction to a percentage', () => {
        expect(progressPercent(0)).toBe(0)
        expect(progressPercent(0.5)).toBe(50)
        expect(progressPercent(1)).toBe(100)
    })

    it('caps at 100 when restic reads more than it scanned (#494)', () => {
        expect(progressPercent(1.48)).toBe(100)
    })

    it('treats negative or non-finite values as 0', () => {
        expect(progressPercent(-0.1)).toBe(0)
        expect(progressPercent(Number.NaN)).toBe(0)
        expect(progressPercent(undefined)).toBe(0)
    })
})

describe('checkPhaseLabel', () => {
    it('names each phase of restic check (#550)', () => {
        expect(checkPhaseLabel('index')).toBe('Loading indexes')
        expect(checkPhaseLabel('packs')).toBe('Checking pack files')
        expect(checkPhaseLabel('structure')).toBe('Checking snapshots, trees and blobs')
        expect(checkPhaseLabel('data')).toBe('Reading pack data')
    })

    it('falls back to a generic label for an unknown phase', () => {
        expect(checkPhaseLabel('later')).toBe('Checking repository')
    })

    describe('in Chinese', () => {
        afterEach(() => {
            i18n.global.locale.value = 'en'
        })

        it('translates the phases', () => {
            i18n.global.locale.value = 'zh-CN'
            expect(checkPhaseLabel('data')).toBe('正在读取 pack 数据')
            expect(checkPhaseLabel('later')).toBe('正在检查仓库')
        })
    })
})

describe('checkPercent', () => {
    it('is the share of the counted items done', () => {
        expect(checkPercent(17, 49)).toBeCloseTo(34.69, 2)
        expect(checkPercent(49, 49)).toBe(100)
    })

    it('is 0 when restic does not know the total', () => {
        expect(checkPercent(12, 0)).toBe(0)
    })

    it('caps at 100', () => {
        expect(checkPercent(50, 49)).toBe(100)
    })
})
