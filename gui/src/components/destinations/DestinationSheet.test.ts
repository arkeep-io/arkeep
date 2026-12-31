import { beforeEach, describe, expect, it, vi } from 'vitest'
import { mountPage, submitForm } from '@/test/mount'
import { api } from '@/services/api'
import type { Destination } from '@/types'
import DestinationSheet from './DestinationSheet.vue'

vi.mock('@/services/api', async (importActual) => ({
  ...(await importActual<typeof import('@/services/api')>()),
  api: vi.fn(),
}))

type Wrapper = Awaited<ReturnType<typeof mountPage>>['wrapper']

// openSheet mounts the sheet, for a new destination or to edit destination.
// The agent comboboxes, which load agents from the API, are stubbed, and so
// are the tooltips, which need the provider the app sets up at its root.
async function openSheet(destination: Destination | null = null) {
  const { wrapper } = await mountPage(DestinationSheet, {
    props: { open: true, destination },
    stubs: { AsyncCombobox: true, Tooltip: true, TooltipTrigger: true, TooltipContent: true },
  })
  return wrapper
}

// The toggles of a new destination, in template order.
const TOGGLES = ['Append-only', 'Enable retention', 'Integrity check', 'Import existing repository'] as const

// toggle switches a toggle of a new destination on or off.
async function toggle(wrapper: Wrapper, label: typeof TOGGLES[number], on: boolean) {
  wrapper.findAllComponents({ name: 'Switch' })[TOGGLES.indexOf(label)]!.vm.$emit('update:modelValue', on)
  await wrapper.vm.$nextTick()
}

// selectType picks a destination type, as the type selector does.
async function selectType(wrapper: Wrapper, type: string) {
  wrapper.findAllComponents({ name: 'Select' })[0]!.vm.$emit('update:modelValue', type)
  await wrapper.vm.$nextTick()
}

// pickMaintenanceAgent selects the agent that runs retention and checks.
async function pickMaintenanceAgent(wrapper: Wrapper) {
  wrapper.findAllComponents({ name: 'AsyncCombobox' })[0]!.vm.$emit('update:model-value', 'a1')
  await wrapper.vm.$nextTick()
}

// savedBody returns the body of the create or update request, if any.
function savedBody() {
  return vi.mocked(api).mock.calls.find(([, opts]) => opts?.method === 'POST' || opts?.method === 'PATCH')?.[1]
    ?.body as Record<string, unknown> | undefined
}

const s3Destination = {
  id: 'd1', name: 'Offsite', type: 's3', enabled: true,
  config: JSON.stringify({ bucket: 'backups', endpoint: 's3.example.com', region: '', prefix: '' }),
  append_only: false, retention_enabled: false, retention_agent_id: 'a1', retention_schedule: '0 2 * * *',
  retention_last: 0, retention_hourly: 0, retention_daily: 7, retention_weekly: 4, retention_monthly: 6, retention_yearly: 1,
  retention_needs_review: false,
  check_enabled: true, check_schedule: '0 3 * * 0', check_mode: 'subset', check_subset_percent: 5,
} as unknown as Destination

describe('DestinationSheet', () => {
  beforeEach(() => {
    vi.mocked(api).mockReset().mockResolvedValue({ data: { id: 'new' } })
  })

  it('shows every missing field of a new local destination and sends nothing', async () => {
    const wrapper = await openSheet()
    await submitForm(wrapper)

    expect(wrapper.text()).toContain('Name is required')
    expect(wrapper.text()).toContain('Path is required')
    expect(wrapper.text()).toContain('An agent is required to run retention sweeps and integrity checks.')
    expect(savedBody()).toBeUndefined()
  })

  it('checks the config and credentials of the selected type', async () => {
    const wrapper = await openSheet()
    await selectType(wrapper, 's3')
    await submitForm(wrapper)

    for (const message of ['Bucket is required', 'Endpoint is required', 'Access key is required', 'Secret key is required']) {
      expect(wrapper.text()).toContain(message)
    }
    expect(wrapper.text()).not.toContain('Path is required')
  })

  it('shows an invalid SFTP port', async () => {
    const wrapper = await openSheet()
    await selectType(wrapper, 'sftp')
    await wrapper.find('#sftp-port').setValue('70000')
    await submitForm(wrapper)

    expect(wrapper.text()).toContain('Port must be between 1 and 65535')
  })

  describe('SFTP', () => {
    // fillSFTP fills the connection fields of a new SFTP destination.
    async function fillSFTP(wrapper: Wrapper) {
      await selectType(wrapper, 'sftp')
      await wrapper.find('#dest-name').setValue('Box')
      await wrapper.find('#sftp-host').setValue('box.example.com')
      await wrapper.find('#sftp-user').setValue('backup')
      await wrapper.find('#sftp-path').setValue('/srv/restic')
      await pickMaintenanceAgent(wrapper)
    }

    it('requires a password or a private key', async () => {
      const wrapper = await openSheet()
      await fillSFTP(wrapper)
      await submitForm(wrapper)

      expect(wrapper.text()).toContain('Enter a password or a private key')
      expect(savedBody()).toBeUndefined()
    })

    it('warns while no host key is set and sends the one entered', async () => {
      const wrapper = await openSheet()
      await fillSFTP(wrapper)
      await wrapper.find('#sftp-password').setValue('secret')
      expect(wrapper.find('[data-testid="sftp-host-key-warning"]').exists()).toBe(true)

      await wrapper.find('#sftp-host-key').setValue('  box.example.com ssh-ed25519 AAAAkey  ')
      expect(wrapper.find('[data-testid="sftp-host-key-warning"]').exists()).toBe(false)
      await submitForm(wrapper)

      const config = JSON.parse(String(savedBody()?.config))
      expect(config).toMatchObject({ host: 'box.example.com', host_key: 'box.example.com ssh-ed25519 AAAAkey' })
      expect(JSON.parse(String(savedBody()?.credentials))).toMatchObject({ password: 'secret' })
    })

    it('loads the stored host key and keeps blank credentials on edit', async () => {
      const wrapper = await openSheet({
        ...s3Destination, type: 'sftp',
        config: JSON.stringify({ host: 'box.example.com', port: '', user: 'backup', path: '/srv/restic', host_key: 'box.example.com ssh-ed25519 AAAAkey' }),
      } as unknown as Destination)
      expect((wrapper.find('#sftp-host-key').element as HTMLTextAreaElement).value).toBe('box.example.com ssh-ed25519 AAAAkey')
      await submitForm(wrapper)

      expect(wrapper.text()).not.toContain('Enter a password or a private key')
      expect(savedBody()).not.toHaveProperty('credentials')
    })
  })

  describe('S3 provider presets', () => {
    // selectAt emits a choice from the index-th Select of the sheet: 0 is the
    // type, 1 the S3 provider, 2 the region of a provider with a fixed list.
    async function selectAt(wrapper: Wrapper, index: number, value: string) {
      wrapper.findAllComponents({ name: 'Select' })[index]!.vm.$emit('update:modelValue', value)
      await wrapper.vm.$nextTick()
    }

    // newS3 opens a new S3 destination with the given provider and the
    // fields every provider needs.
    async function newS3(provider: string) {
      const wrapper = await openSheet()
      await selectType(wrapper, 's3')
      await selectAt(wrapper, 1, provider)
      await wrapper.find('#dest-name').setValue('Offsite')
      await wrapper.find('#s3-access-key').setValue('key-id')
      await wrapper.find('#s3-secret-key').setValue('secret')
      await pickMaintenanceAgent(wrapper)
      return wrapper
    }

    it('takes the region from a Backblaze B2 endpoint and saves the preset', async () => {
      const wrapper = await newS3('backblaze-b2')
      await wrapper.find('#s3-bucket').setValue('Team-Backups')
      await wrapper.find('#s3-endpoint').setValue('s3.us-west-004.backblazeb2.com')
      expect((wrapper.find('#s3-region').element as HTMLInputElement).value).toBe('us-west-004')
      expect(wrapper.find('[data-testid="s3-provider-facts"]').text()).toContain('lifecycle rule')
      await submitForm(wrapper)

      expect(JSON.parse(String(savedBody()?.config))).toEqual({
        bucket: 'Team-Backups', endpoint: 's3.us-west-004.backblazeb2.com', region: 'us-west-004', prefix: '',
        provider: 'backblaze-b2', bucket_lookup: 'auto', storage_class: '', list_objects_v1: 'false', ca_cert: '',
      })
    })

    it('refuses an endpoint, region and bucket the provider does not accept', async () => {
      const wrapper = await newS3('backblaze-b2')
      await wrapper.find('#s3-bucket').setValue('b2-x')
      await wrapper.find('#s3-endpoint').setValue('s3.us-west-004.backblazeb2.com')
      await wrapper.find('#s3-region').setValue('eu-central-003')
      await submitForm(wrapper)
      expect(wrapper.text()).toContain('Use 6 to 63 letters, digits and hyphens, not starting with "b2-".')
      expect(wrapper.text()).toContain('The endpoint is in region us-west-004')

      await wrapper.find('#s3-endpoint').setValue('s3.example.com')
      await submitForm(wrapper)
      expect(wrapper.text()).toContain('This endpoint does not match Backblaze B2 (s3.<region>.backblazeb2.com)')
      expect(savedBody()).toBeUndefined()
    })

    it.each(['minio', 'garage', 'ceph', 'seaweedfs', 'other'])('checks the endpoint and bucket of %s', async (provider) => {
      const wrapper = await newS3(provider)
      await wrapper.find('#s3-bucket').setValue('Bad_Bucket')
      await wrapper.find('#s3-endpoint').setValue('not a url')
      await submitForm(wrapper)
      expect(wrapper.text()).toContain('Enter a host name or address with an optional port')
      expect(wrapper.text()).toMatch(/Use 3 to 63 (lowercase )?letters, digits, dots and hyphens/)
      expect(savedBody()).toBeUndefined()

      await wrapper.find('#s3-bucket').setValue('backups')
      await wrapper.find('#s3-endpoint').setValue('https://s3.example.com:9000')
      await submitForm(wrapper)
      expect(JSON.parse(String(savedBody()?.config))).toMatchObject({ provider, bucket: 'backups', endpoint: 'https://s3.example.com:9000' })
    })

    it('builds the endpoint from a region picked from a fixed list', async () => {
      const wrapper = await newS3('hetzner')
      await selectAt(wrapper, 2, 'nbg1')
      expect((wrapper.find('#s3-endpoint').element as HTMLInputElement).value).toBe('nbg1.your-objectstorage.com')
      await wrapper.find('#s3-bucket').setValue('backups')
      await submitForm(wrapper)

      expect(JSON.parse(String(savedBody()?.config))).toMatchObject({
        provider: 'hetzner', endpoint: 'nbg1.your-objectstorage.com', region: 'nbg1', bucket_lookup: 'dns',
      })
    })

    it('fills a fixed endpoint and region and shows what the provider lacks', async () => {
      const wrapper = await newS3('cloudflare-r2')
      expect(wrapper.find('[data-testid="s3-provider-facts"]').text()).toContain('R2 has no S3 Object Lock and no versioning')

      await selectAt(wrapper, 1, 'storj')
      expect((wrapper.find('#s3-endpoint').element as HTMLInputElement).value).toBe('gateway.storjshare.io')
      expect(wrapper.find('[data-testid="s3-provider-facts"]').text()).toContain('Minimum storage duration: 30 days')
    })

    it('checks and sends the advanced options', async () => {
      const wrapper = await newS3('minio')
      await wrapper.find('#s3-bucket').setValue('backups')
      await wrapper.find('#s3-endpoint').setValue('https://nas.example.com:9000')
      await wrapper.find('[data-testid="s3-advanced-toggle"]').trigger('click')
      await wrapper.find('#s3-storage-class').setValue('GLACIER')
      await wrapper.find('#s3-ca-cert').setValue('not a certificate')
      await submitForm(wrapper)
      expect(wrapper.text()).toContain('restic cannot read archive classes back')
      expect(wrapper.text()).toContain('Paste one or more PEM certificates')
      expect(savedBody()).toBeUndefined()

      const ca = '-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----'
      await wrapper.find('#s3-storage-class').setValue('STANDARD_IA')
      await wrapper.find('#s3-ca-cert').setValue(ca)
      // The first switch of the sheet, ahead of the append-only toggle.
      wrapper.findAllComponents({ name: 'Switch' })[0]!.vm.$emit('update:modelValue', true)
      await submitForm(wrapper)

      expect(JSON.parse(String(savedBody()?.config))).toMatchObject({
        provider: 'minio', region: 'us-east-1', bucket_lookup: 'path', storage_class: 'STANDARD_IA', list_objects_v1: 'true', ca_cert: ca,
      })
    })

    it('loads a stored preset and opens the advanced options it uses', async () => {
      const wrapper = await openSheet({
        ...s3Destination,
        config: JSON.stringify({
          bucket: 'backups', endpoint: 's3.eu-west-3.amazonaws.com', region: 'eu-west-3', prefix: '',
          provider: 'aws', bucket_lookup: 'auto', storage_class: 'STANDARD_IA', list_objects_v1: 'false', ca_cert: '',
        }),
      } as unknown as Destination)
      expect((wrapper.find('#s3-storage-class').element as HTMLInputElement).value).toBe('STANDARD_IA')
      await submitForm(wrapper)

      expect(JSON.parse(String(savedBody()?.config))).toMatchObject({ provider: 'aws', storage_class: 'STANDARD_IA' })
    })

    it('treats a destination saved before presets as Other S3-compatible', async () => {
      const wrapper = await openSheet(s3Destination)
      expect(wrapper.find('[data-testid="s3-provider-facts"]').exists()).toBe(false)
      expect(wrapper.find('#s3-storage-class').exists()).toBe(false)
      await submitForm(wrapper)

      expect(JSON.parse(String(savedBody()?.config))).toMatchObject({ endpoint: 's3.example.com', provider: 'other', bucket_lookup: 'auto' })
    })
  })

  it('creates a local destination with valid values', async () => {
    const wrapper = await openSheet()
    await wrapper.find('#dest-name').setValue('NAS')
    await wrapper.find('#local-path').setValue('/mnt/backups')
    await pickMaintenanceAgent(wrapper)
    await submitForm(wrapper)

    expect(savedBody()).toMatchObject({
      name: 'NAS', type: 'local', config: JSON.stringify({ path: '/mnt/backups' }), credentials: '{}',
      retention_agent_id: 'a1', check_enabled: true, check_subset_percent: 5, retention_daily: 7,
    })
  })

  describe('retention', () => {
    // withRetention opens a valid new local destination with retention on.
    async function withRetention() {
      const wrapper = await openSheet()
      await wrapper.find('#dest-name').setValue('NAS')
      await wrapper.find('#local-path').setValue('/mnt/backups')
      await pickMaintenanceAgent(wrapper)
      await toggle(wrapper, 'Enable retention', true)
      return wrapper
    }

    it('requires at least one keep value above 0', async () => {
      const wrapper = await withRetention()
      for (const id of ['ret-last', 'ret-hourly', 'ret-daily', 'ret-weekly', 'ret-monthly', 'ret-yearly']) {
        await wrapper.find(`#${id}`).setValue('0')
      }
      await submitForm(wrapper)

      expect(wrapper.text()).toContain('Set at least one keep value above 0.')
      expect(savedBody()).toBeUndefined()
    })

    it.each([
      ['empty', '', 'A value is required'],
      ['above the maximum', '1001', 'Must be a whole number between 0 and 1000'],
    ])('rejects an %s keep value', async (_, value, message) => {
      const wrapper = await withRetention()
      await wrapper.find('#ret-daily').setValue(value)
      await submitForm(wrapper)

      expect(wrapper.text()).toContain(message)
      expect(savedBody()).toBeUndefined()
    })
  })

  it('requires the agent and password of an import', async () => {
    const wrapper = await openSheet()
    await wrapper.find('#dest-name').setValue('NAS')
    await wrapper.find('#local-path').setValue('/mnt/backups')
    await pickMaintenanceAgent(wrapper)
    await toggle(wrapper, 'Import existing repository', true)
    await submitForm(wrapper)

    expect(wrapper.text()).toContain('Please select an agent.')
    expect(wrapper.text()).toContain('Repository password is required.')
    expect(savedBody()).toBeUndefined()
  })

  describe('maintenance alerts', () => {
    // setStaleMode picks the mode of the staleness alert with the given id.
    async function setStaleMode(wrapper: Wrapper, id: string, mode: string) {
      const field = wrapper.findAllComponents({ name: 'StaleAlertField' }).find((f) => f.props('id') === id)!
      field.findComponent({ name: 'Select' }).vm.$emit('update:modelValue', mode)
      await wrapper.vm.$nextTick()
    }

    it('creates a destination with automatic alerts and no ping URLs', async () => {
      const wrapper = await openSheet()
      await wrapper.find('#dest-name').setValue('NAS')
      await wrapper.find('#local-path').setValue('/mnt/backups')
      await pickMaintenanceAgent(wrapper)
      await submitForm(wrapper)

      expect(savedBody()).toMatchObject({
        retention_stale_after_hours: -1, check_stale_after_hours: -1,
        retention_healthcheck_url: '', check_healthcheck_url: '',
      })
    })

    it('shows the automatic limit in effect and loads the stored settings', async () => {
      const wrapper = await openSheet({
        ...s3Destination, retention_enabled: true,
        retention_stale_after_hours: 30, check_stale_after_hours: -1, check_stale_limit_hours: 336,
        check_healthcheck_url: 'https://hc-ping.com/abc',
      } as unknown as Destination)

      expect(wrapper.text()).toContain('Currently 336 hours, from the schedule.')
      expect((wrapper.find('#retention-stale-hours').element as HTMLInputElement).value).toBe('30')
      expect((wrapper.find('#check-healthcheck-url').element as HTMLInputElement).value).toBe('https://hc-ping.com/abc')
    })

    it('validates a custom limit and the ping URL, then sends them', async () => {
      const wrapper = await openSheet(s3Destination)
      await setStaleMode(wrapper, 'check-stale', 'custom')
      await wrapper.find('#check-stale-hours').setValue('0')
      await wrapper.find('#check-healthcheck-url').setValue('hc-ping.com/abc')
      await submitForm(wrapper)

      expect(wrapper.text()).toContain('Must be a whole number between 1 and 8760')
      expect(wrapper.text()).toContain('Must be an http or https URL')
      expect(savedBody()).toBeUndefined()

      await wrapper.find('#check-stale-hours').setValue('12')
      await wrapper.find('#check-healthcheck-url').setValue('https://hc-ping.com/abc')
      await submitForm(wrapper)

      expect(savedBody()).toMatchObject({
        check_stale_after_hours: 12, check_healthcheck_url: 'https://hc-ping.com/abc', retention_stale_after_hours: 0,
      })
    })

    it('sends an alert turned off', async () => {
      const wrapper = await openSheet({ ...s3Destination, check_stale_after_hours: -1 } as unknown as Destination)
      await setStaleMode(wrapper, 'check-stale', 'off')
      await submitForm(wrapper)

      expect(savedBody()).toMatchObject({ check_stale_after_hours: 0 })
    })
  })

  describe('maintenance credentials', () => {
    // fillS3 fills a valid new s3 destination with its backup credentials.
    async function fillS3(wrapper: Wrapper) {
      await selectType(wrapper, 's3')
      await wrapper.find('#dest-name').setValue('Offsite')
      await wrapper.find('#s3-bucket').setValue('backups')
      await wrapper.find('#s3-endpoint').setValue('s3.example.com')
      await wrapper.find('#s3-access-key').setValue('BACKUPKEY')
      await wrapper.find('#s3-secret-key').setValue('backup-secret')
      await pickMaintenanceAgent(wrapper)
    }

    it('warns while the backup credentials are the only ones, and sends the maintenance ones', async () => {
      const wrapper = await openSheet()
      await fillS3(wrapper)
      expect(wrapper.find('[data-testid="backup-can-delete-warning"]').exists()).toBe(true)

      await wrapper.find('#maint-s3-access-key').setValue('MAINTENANCEKEY')
      await wrapper.find('#maint-s3-secret-key').setValue('maintenance-secret')
      expect(wrapper.find('[data-testid="backup-can-delete-warning"]').exists()).toBe(false)
      await submitForm(wrapper)

      const body = savedBody()
      expect(JSON.parse(String(body?.credentials))).toEqual({ access_key: 'BACKUPKEY', secret_key: 'backup-secret' })
      expect(JSON.parse(String(body?.maintenance_credentials))).toEqual({ access_key: 'MAINTENANCEKEY', secret_key: 'maintenance-secret' })
    })

    it('sends none when left blank', async () => {
      const wrapper = await openSheet()
      await fillS3(wrapper)
      await submitForm(wrapper)

      expect(savedBody()).toBeDefined()
      expect(savedBody()).not.toHaveProperty('maintenance_credentials')
    })

    it('refuses the backup key and incomplete credentials', async () => {
      const wrapper = await openSheet()
      await fillS3(wrapper)
      await wrapper.find('#maint-s3-access-key').setValue('BACKUPKEY')
      await submitForm(wrapper)

      expect(wrapper.text()).toContain('Use another key or user than the backup credentials')
      expect(wrapper.text()).toContain('Secret key is required')
      expect(savedBody()).toBeUndefined()
    })

    it('takes a rest user and an optional maintenance server', async () => {
      const wrapper = await openSheet()
      await selectType(wrapper, 'rest')
      await wrapper.find('#dest-name').setValue('Rest')
      await wrapper.find('#rest-url').setValue('https://rest.example.com:8000/repo')
      await wrapper.find('#rest-user').setValue('backup')
      await pickMaintenanceAgent(wrapper)
      await wrapper.find('#maint-rest-user').setValue('admin')
      await wrapper.find('#maint-rest-password').setValue('admin-pass')
      await wrapper.find('#maint-rest-url').setValue('ftp://elsewhere')
      await submitForm(wrapper)
      expect(wrapper.text()).toContain('Must be an http or https URL')
      expect(savedBody()).toBeUndefined()

      await wrapper.find('#maint-rest-url').setValue('https://rest.example.com:8001/repo')
      await submitForm(wrapper)
      expect(JSON.parse(String(savedBody()?.maintenance_credentials))).toEqual({
        user: 'admin', password: 'admin-pass', url: 'https://rest.example.com:8001/repo',
      })
    })

    it('is not offered for types without maintenance credentials', async () => {
      const wrapper = await openSheet()
      for (const type of ['local', 'sftp', 'rclone']) {
        await selectType(wrapper, type)
        expect(wrapper.text()).not.toContain('Maintenance credentials')
        expect(wrapper.find('[data-testid="backup-can-delete-warning"]').exists()).toBe(false)
      }
    })

    it('keeps stored ones when left blank, and removes them on request', async () => {
      const stored = { ...s3Destination, has_maintenance_credentials: true } as Destination
      const wrapper = await openSheet(stored)
      expect(wrapper.find('[data-testid="maintenance-credentials-stored"]').exists()).toBe(true)
      expect(wrapper.find('[data-testid="backup-can-delete-warning"]').exists()).toBe(false)
      await submitForm(wrapper)
      expect(savedBody()).not.toHaveProperty('maintenance_credentials')
      expect(savedBody()).not.toHaveProperty('remove_maintenance_credentials')

      vi.mocked(api).mockClear()
      await wrapper.find('[data-testid="remove-maintenance-credentials"]').trigger('click')
      await wrapper.vm.$nextTick()
      expect(wrapper.find('#maint-s3-access-key').exists()).toBe(false)
      expect(wrapper.find('[data-testid="backup-can-delete-warning"]').exists()).toBe(true)
      await submitForm(wrapper)
      expect(savedBody()).toMatchObject({ remove_maintenance_credentials: true })
      expect(savedBody()).not.toHaveProperty('maintenance_credentials')
    })
  })

  it('clones a local destination as SFTP with its path and retention', async () => {
    const local = { ...s3Destination, name: 'NAS', type: 'local', config: JSON.stringify({ path: '/mnt/backup' }) } as Destination
    const { wrapper } = await mountPage(DestinationSheet, {
      props: { open: true, destination: null, cloneFrom: local },
      stubs: { AsyncCombobox: true, Tooltip: true, TooltipTrigger: true, TooltipContent: true },
    })
    await selectType(wrapper, 'sftp')
    expect((wrapper.find('#sftp-path').element as HTMLInputElement).value).toBe('/mnt/backup')

    await wrapper.find('#sftp-host').setValue('nas.example.com')
    await wrapper.find('#sftp-user').setValue('backup')
    await wrapper.find('#sftp-password').setValue('secret')
    await submitForm(wrapper)
    expect(savedBody()).toMatchObject({ type: 'sftp', retention_daily: 7, retention_agent_id: 'a1' })
    expect(JSON.parse(String(savedBody()?.config))).toMatchObject({ host: 'nas.example.com', path: '/mnt/backup' })
  })

  it('updates a destination keeping the stored credentials when left blank', async () => {
    const wrapper = await openSheet(s3Destination)
    await wrapper.find('#dest-name').setValue('Offsite 2')
    await submitForm(wrapper)

    const body = savedBody()
    expect(body).toMatchObject({ name: 'Offsite 2', retention_agent_id: 'a1' })
    expect(body).not.toHaveProperty('credentials')
  })

  describe('rolling integrity check', () => {
    const rolling = { ...s3Destination, check_mode: 'rolling', check_rolling_parts: 30, check_rolling_next: 4 } as unknown as Destination

    it('checks the number of parts', async () => {
      const wrapper = await openSheet(rolling)
      await wrapper.find('#check-rolling-parts').setValue('300')
      await submitForm(wrapper)

      expect(wrapper.text()).toContain('Must be a whole number between 2 and 256')
      expect(savedBody()).toBeUndefined()
    })

    it('sends the mode and the number of parts', async () => {
      const wrapper = await openSheet(rolling)
      expect((wrapper.find('#check-rolling-parts').element as HTMLInputElement).value).toBe('30')
      await wrapper.find('#check-rolling-parts').setValue('60')
      await submitForm(wrapper)

      expect(savedBody()).toMatchObject({ check_mode: 'rolling', check_rolling_parts: 60 })
    })

    it('asks for the parts only in rolling mode', async () => {
      const wrapper = await openSheet()
      expect(wrapper.find('#check-rolling-parts').exists()).toBe(false)
    })
  })
})
