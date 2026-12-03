import table from './s3Providers.json'

// S3 provider presets of the destination form. s3Providers.json is generated
// from shared/s3provider (go test ./s3provider -update), which the server
// validates destinations against: the server stays the authority, these
// helpers only give the form the same answers earlier.

export type S3ProviderGroup = 'cloud' | 'self_hosted' | 'other'
export type ObjectLockSupport = 's3' | 'provider' | 'none' | 'unknown'
export type BucketLookup = 'auto' | 'path' | 'dns'
export type BucketNameRule = 'dns' | 'no_dots' | 'b2' | 'compatible' | ''

export interface S3Provider {
  id: string
  name: string
  group: S3ProviderGroup
  endpoints: string[]
  endpoint_patterns: string[]
  regions: string[]
  default_region: string
  bucket_lookup: BucketLookup
  bucket_names: BucketNameRule
  object_lock: ObjectLockSupport
  object_lock_at_creation: boolean
  min_storage_days: number
  storage_classes: string[]
  docs_url: string
  keys_url: string
  verified_on: string
}

export const S3_PROVIDERS = table as S3Provider[]

export const OTHER_PROVIDER_ID = 'other'

// findProvider returns the preset with the given id. Destinations saved
// before presets existed have none and use "other".
export function findProvider(id: string | undefined): S3Provider {
  return S3_PROVIDERS.find((p) => p.id === (id || OTHER_PROVIDER_ID))
    ?? S3_PROVIDERS.find((p) => p.id === OTHER_PROVIDER_ID)!
}

// matchEndpoint reports whether endpoint has one of the provider's shapes
// and returns the region it carries, if any. A provider without shapes
// matches any endpoint.
export function matchEndpoint(provider: S3Provider, endpoint: string): { ok: boolean; region: string } {
  if (provider.endpoint_patterns.length === 0) return { ok: true, region: '' }
  const e = endpoint.trim().toLowerCase()
  for (const pattern of provider.endpoint_patterns) {
    const m = new RegExp(pattern).exec(e)
    if (m) return { ok: true, region: m[1] ?? '' }
  }
  return { ok: false, region: '' }
}

// fillEndpoint returns the provider's first endpoint shape with its region
// filled in, or '' when the shape still needs a value only the user knows
// (an account id, or a region not chosen yet).
export function fillEndpoint(provider: S3Provider, region: string): string {
  const shape = provider.endpoints[0]
  if (!shape) return ''
  const filled = region ? shape.replaceAll('{region}', region) : shape
  return filled.includes('{') ? '' : filled
}

// endpointShapes returns the provider's endpoint shapes as shown to the user,
// with <region> and <account> placeholders.
export function endpointShapes(provider: S3Provider): string {
  return provider.endpoints.map((e) => e.replaceAll('{', '<').replaceAll('}', '>')).join(', ')
}

const BUCKET_RULES: Record<Exclude<BucketNameRule, ''>, RegExp> = {
  dns: /^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$/,
  no_dots: /^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$/,
  b2: /^[A-Za-z0-9-]{6,63}$/,
  // Other S3-compatible: the DNS rule with upper-case letters allowed.
  compatible: /^[A-Za-z0-9][A-Za-z0-9.-]{1,61}[A-Za-z0-9]$/,
}

// A name formatted as an IPv4 address, which S3 refuses as a bucket name.
const IPV4 = /^[0-9]{1,3}(\.[0-9]{1,3}){3}$/

// validBucketName checks a bucket name against the provider's naming rule.
export function validBucketName(provider: S3Provider, bucket: string): boolean {
  if (!provider.bucket_names) return true
  if (!BUCKET_RULES[provider.bucket_names].test(bucket) || bucket.includes('..') || IPV4.test(bucket)) return false
  return !(provider.bucket_names === 'b2' && bucket.toLowerCase().startsWith('b2-'))
}

// The shape of every S3 endpoint, whatever the provider: an optional http(s)
// scheme, a host name, an IPv4 address or a bracketed IPv6 address, an
// optional port, and at most a trailing slash. The same pattern as
// s3provider.EndpointPattern, which the server checks.
const ENDPOINT = /^(?:https?:\/\/)?(?:\[[0-9a-f:.]+\]|[a-z0-9_](?:[a-z0-9_-]*[a-z0-9_])?(?:\.[a-z0-9_](?:[a-z0-9_-]*[a-z0-9_])?)*)(?::([0-9]{1,5}))?\/?$/

// validEndpoint reports whether endpoint is a host[:port], or an http(s) URL
// of one, with a port between 1 and 65535.
export function validEndpoint(endpoint: string): boolean {
  const m = ENDPOINT.exec(endpoint.trim().toLowerCase())
  if (!m) return false
  return m[1] === undefined || (Number(m[1]) >= 1 && Number(m[1]) <= 65535)
}

const STORAGE_CLASS = /^[A-Z][A-Z0-9_]{0,63}$/
const ARCHIVE_CLASSES = ['GLACIER', 'DEEP_ARCHIVE']

// storageClassProblem returns what is wrong with a storage class, if
// anything: 'format' or 'archive' (a class restic cannot read back).
export function storageClassProblem(value: string): 'format' | 'archive' | null {
  if (!value) return null
  if (!STORAGE_CLASS.test(value)) return 'format'
  return ARCHIVE_CLASSES.includes(value) ? 'archive' : null
}

// looksLikeCACert is a light check of a PEM bundle; the server parses it.
export function looksLikeCACert(value: string): boolean {
  const v = value.trim()
  return !v || (v.startsWith('-----BEGIN CERTIFICATE-----') && v.endsWith('-----END CERTIFICATE-----'))
}

// noteKey returns the message key of a provider's note.
export function noteKey(id: string): string {
  return `destinationSheet.s3ProviderNotes.${id.replace(/-([a-z0-9])/g, (_, c: string) => c.toUpperCase())}`
}
