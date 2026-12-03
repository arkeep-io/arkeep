import { describe, expect, it } from 'vitest'
import { i18n } from '@/i18n'
import {
  S3_PROVIDERS,
  endpointShapes,
  fillEndpoint,
  findProvider,
  looksLikeCACert,
  matchEndpoint,
  noteKey,
  storageClassProblem,
  validBucketName,
} from './s3Providers'

describe('S3 provider presets', () => {
  it('falls back to Other S3-compatible', () => {
    expect(findProvider(undefined).id).toBe('other')
    expect(findProvider('').id).toBe('other')
    expect(findProvider('nope').id).toBe('other')
    expect(findProvider('backblaze-b2').name).toBe('Backblaze B2')
  })

  // The same cases as TestMatchEndpoint in shared/s3provider: the patterns
  // are written for both regexp engines.
  it.each([
    ['aws', 's3.amazonaws.com', true, ''],
    ['aws', 's3.eu-west-3.amazonaws.com', true, 'eu-west-3'],
    ['aws', 'https://S3.EU-WEST-3.amazonaws.com', true, 'eu-west-3'],
    ['aws', 's3.eu-west-3.amazonaws.com.evil.example', false, ''],
    ['backblaze-b2', 's3.us-west-004.backblazeb2.com', true, 'us-west-004'],
    ['backblaze-b2', 'api.backblazeb2.com', false, ''],
    ['cloudflare-r2', '0123abcd.eu.r2.cloudflarestorage.com', true, ''],
    ['hetzner', 'fsn1.your-objectstorage.com', true, 'fsn1'],
    ['hetzner', 'ash1.your-objectstorage.com', false, ''],
    ['minio', 'http://10.0.0.5:9000', true, ''],
  ])('matches %s endpoint %s', (id, endpoint, ok, region) => {
    expect(matchEndpoint(findProvider(id), endpoint)).toEqual({ ok, region })
  })

  it('fills an endpoint only when nothing is left to guess', () => {
    expect(fillEndpoint(findProvider('backblaze-b2'), 'us-west-004')).toBe('s3.us-west-004.backblazeb2.com')
    expect(fillEndpoint(findProvider('backblaze-b2'), '')).toBe('')
    expect(fillEndpoint(findProvider('storj'), '')).toBe('gateway.storjshare.io')
    expect(fillEndpoint(findProvider('cloudflare-r2'), 'auto')).toBe('')
    expect(fillEndpoint(findProvider('minio'), '')).toBe('')
    expect(endpointShapes(findProvider('cloudflare-r2'))).toContain('<account>.r2.cloudflarestorage.com')
  })

  it('checks bucket names per provider', () => {
    expect(validBucketName(findProvider('aws'), 'my-backups')).toBe(true)
    expect(validBucketName(findProvider('aws'), 'MyBackups')).toBe(false)
    expect(validBucketName(findProvider('backblaze-b2'), 'MyBackups')).toBe(true)
    expect(validBucketName(findProvider('backblaze-b2'), 'b2-backups')).toBe(false)
    expect(validBucketName(findProvider('cloudflare-r2'), 'my.backups')).toBe(false)
    expect(validBucketName(findProvider('other'), 'Any_Thing')).toBe(true)
  })

  it('checks storage classes and CA bundles', () => {
    expect(storageClassProblem('')).toBeNull()
    expect(storageClassProblem('STANDARD_IA')).toBeNull()
    expect(storageClassProblem('standard')).toBe('format')
    expect(storageClassProblem('GLACIER')).toBe('archive')
    expect(looksLikeCACert('')).toBe(true)
    expect(looksLikeCACert('-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n')).toBe(true)
    expect(looksLikeCACert('hello')).toBe(false)
  })

  it('has a translated note key for every note it defines', () => {
    for (const p of S3_PROVIDERS) {
      const key = noteKey(p.id)
      if (i18n.global.te(key, 'en')) expect(i18n.global.te(key, 'zh-CN')).toBe(true)
    }
    expect(i18n.global.te(noteKey('cloudflare-r2'), 'en')).toBe(true)
  })
})
