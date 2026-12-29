import { beforeEach, describe, expect, it, vi } from 'vitest'
import { mountPage, settle, submitForm } from '@/test/mount'
import { api } from '@/services/api'
import NotificationsPage from './NotificationsPage.vue'

vi.mock('@/services/api', async (importActual) => ({
  ...(await importActual<typeof import('@/services/api')>()),
  api: vi.fn(),
}))

// The stored settings as the page saves them; GET adds server_timezone.
const events = {
  job_success: false, job_failure: true, agent_offline: true, agent_online: false, email_enabled: true,
  report_frequency: 'off', report_time: '07:00', report_minute: 0, report_weekday: 1, report_day: 1,
}

// openPage mounts the page with the stored settings and webhook (null = none).
async function openPage(webhook: { url: string; enabled: boolean } | null, stored: Partial<typeof events> = {}) {
  vi.mocked(api).mockImplementation((url: string, opts?: { method?: string }) => {
    if (opts?.method === 'PUT') return Promise.resolve({ data: {} })
    if (url === '/api/v1/settings/notifications') {
      return Promise.resolve({ data: { ...events, ...stored, server_timezone: 'CET' } })
    }
    if (url === '/api/v1/settings/notification-providers') return Promise.resolve({ data: [] })
    return Promise.resolve({
      data: webhook
        ? { configured: true, ...webhook, secret: '***' }
        : { configured: false, url: '', secret: '', enabled: false },
    })
  })
  const { wrapper } = await mountPage(NotificationsPage)
  return wrapper
}

// putBody returns the body saved to url, if any.
function putBody(url: string) {
  return vi.mocked(api).mock.calls.find(([u, opts]) => u === url && opts?.method === 'PUT')?.[1]?.body
}

// chooseIn picks value in the select whose trigger has the given id.
async function chooseIn(wrapper: Awaited<ReturnType<typeof openPage>>, triggerId: string, value: string) {
  const select = wrapper.findAllComponents({ name: 'Select' }).find((s) => s.find(`#${triggerId}`).exists())!
  select.vm.$emit('update:modelValue', value)
  await settle()
}

// enableWebhook switches the webhook on, as its toggle does.
async function enableWebhook(wrapper: Awaited<ReturnType<typeof openPage>>) {
  const toggle = wrapper.findAllComponents({ name: 'Switch' }).at(-1)!
  toggle.vm.$emit('update:modelValue', true)
  await wrapper.vm.$nextTick()
}

describe('NotificationsPage', () => {
  beforeEach(() => {
    vi.mocked(api).mockReset()
  })

  it('saves the events with the webhook disabled and no URL', async () => {
    const wrapper = await openPage(null)
    await submitForm(wrapper)

    expect(putBody('/api/v1/settings/notifications')).toEqual(events)
    expect(putBody('/api/v1/settings/webhook')).toEqual({ url: '', secret: '', enabled: false })
  })

  it('turns email notifications off and keeps the webhook on', async () => {
    const wrapper = await openPage({ url: 'https://hooks.example.com/arkeep', enabled: true })
    // The email switch comes right before the webhook one, the last.
    const toggle = wrapper.findAllComponents({ name: 'Switch' }).at(-2)!
    toggle.vm.$emit('update:modelValue', false)
    await wrapper.vm.$nextTick()
    await submitForm(wrapper)

    expect(putBody('/api/v1/settings/notifications')).toEqual({ ...events, email_enabled: false })
    expect(putBody('/api/v1/settings/webhook')).toEqual({
      url: 'https://hooks.example.com/arkeep', secret: '', enabled: true,
    })
  })

  it.each([
    ['empty', ''],
    ['not http(s)', 'ftp://hooks.example.com'],
  ])('rejects an %s URL on an enabled webhook', async (_, url) => {
    const wrapper = await openPage(null)
    await enableWebhook(wrapper)
    await wrapper.find('#webhook-url').setValue(url)
    await submitForm(wrapper)

    expect(wrapper.text()).toContain('Must be an http(s) URL')
    expect(putBody('/api/v1/settings/webhook')).toBeUndefined()
  })

  it('saves an enabled webhook', async () => {
    const wrapper = await openPage({ url: 'https://hooks.example.com/arkeep', enabled: true })
    await wrapper.find('#webhook-secret').setValue('s3cret')
    await submitForm(wrapper)

    expect(putBody('/api/v1/settings/webhook')).toEqual({
      url: 'https://hooks.example.com/arkeep', secret: 's3cret', enabled: true,
    })
  })

  describe('job report', () => {
    it('shows the time with the server time zone only for the daily report', async () => {
      const wrapper = await openPage(null, { report_frequency: 'hourly' })
      expect(wrapper.find('#report-time').exists()).toBe(false)

      const select = wrapper.findAllComponents({ name: 'Select' }).at(0)!
      select.vm.$emit('update:modelValue', 'daily')
      await wrapper.vm.$nextTick()

      expect(wrapper.find('#report-time').exists()).toBe(true)
      expect(wrapper.text()).toContain('Server time (CET).')
    })

    it('saves the minute of the hourly report', async () => {
      const wrapper = await openPage(null, { report_frequency: 'hourly' })
      expect(wrapper.find('#report-time').exists()).toBe(false)
      await wrapper.find('#report-minute').setValue('30')
      await submitForm(wrapper)

      expect(putBody('/api/v1/settings/notifications')).toEqual({
        ...events, report_frequency: 'hourly', report_minute: 30,
      })
    })

    it('rejects a minute out of range', async () => {
      const wrapper = await openPage(null, { report_frequency: 'hourly' })
      await wrapper.find('#report-minute').setValue('60')
      await submitForm(wrapper)

      expect(wrapper.text()).toContain('Must be a whole number between 0 and 59')
      expect(putBody('/api/v1/settings/notifications')).toBeUndefined()
    })

    it('saves the frequency and the time', async () => {
      const wrapper = await openPage(null, { report_frequency: 'daily' })
      await wrapper.find('#report-time').setValue('18:30')
      await submitForm(wrapper)

      expect(putBody('/api/v1/settings/notifications')).toEqual({
        ...events, report_frequency: 'daily', report_time: '18:30',
      })
    })

    it('drops an unsaved minute when the daily report is chosen', async () => {
      const wrapper = await openPage(null, { report_frequency: 'hourly' })
      await wrapper.find('#report-minute').setValue('60')
      wrapper.findAllComponents({ name: 'Select' }).at(0)!.vm.$emit('update:modelValue', 'daily')
      await settle()
      await submitForm(wrapper)

      expect(putBody('/api/v1/settings/notifications')).toEqual({ ...events, report_frequency: 'daily' })
    })

    it('saves the day and the time of the weekly report', async () => {
      const wrapper = await openPage(null, { report_frequency: 'weekly' })
      expect(wrapper.find('#report-day').exists()).toBe(false)
      await chooseIn(wrapper, 'report-weekday', '0')
      await wrapper.find('#report-time').setValue('18:30')
      await submitForm(wrapper)

      expect(putBody('/api/v1/settings/notifications')).toEqual({
        ...events, report_frequency: 'weekly', report_weekday: 0, report_time: '18:30',
      })
    })

    it('saves the day of the month and the time of the monthly report', async () => {
      const wrapper = await openPage(null, { report_frequency: 'monthly' })
      expect(wrapper.find('#report-weekday').exists()).toBe(false)
      await chooseIn(wrapper, 'report-day', '28')
      await wrapper.find('#report-time').setValue('18:30')
      await submitForm(wrapper)

      expect(putBody('/api/v1/settings/notifications')).toEqual({
        ...events, report_frequency: 'monthly', report_day: 28, report_time: '18:30',
      })
    })

    it('drops an unsaved weekday when the monthly report is chosen', async () => {
      const wrapper = await openPage(null, { report_frequency: 'weekly' })
      await chooseIn(wrapper, 'report-weekday', '5')
      await chooseIn(wrapper, 'report-frequency', 'monthly')
      await submitForm(wrapper)

      expect(putBody('/api/v1/settings/notifications')).toEqual({ ...events, report_frequency: 'monthly' })
    })
  })

  describe('send test webhook', () => {
    async function clickTest(wrapper: Awaited<ReturnType<typeof openPage>>, answer: unknown) {
      const base = vi.mocked(api).getMockImplementation()!
      vi.mocked(api).mockImplementation((url: string, opts?: { method?: string }) => {
        if (url === '/api/v1/settings/webhook/test') return answer instanceof Error ? Promise.reject(answer) : Promise.resolve(answer)
        return base(url, opts)
      })
      await wrapper.findAll('button').find((b) => b.text() === 'Send test webhook')!.trigger('click')
      await settle()
    }
    const testBody = () => vi.mocked(api).mock.calls.find(([u]) => u === '/api/v1/settings/webhook/test')?.[1]?.body

    it('posts the URL and secret of the form', async () => {
      const wrapper = await openPage({ url: 'https://hooks.example.com/saved', enabled: true })
      await wrapper.find('#webhook-url').setValue(' https://hooks.example.com/new ')
      await clickTest(wrapper, { data: { ok: true } })

      expect(testBody()).toEqual({ url: 'https://hooks.example.com/new', secret: '' })
      expect(wrapper.find('[data-testid="webhook-test-result"]').text()).toBe('Test webhook delivered.')
    })

    it('shows why the test failed', async () => {
      const wrapper = await openPage({ url: 'https://hooks.example.com/saved', enabled: true })
      const refusal = Object.assign(new Error('422'), { data: { error: { message: 'webhook returned non-2xx status 500' } } })
      await clickTest(wrapper, refusal)

      expect(wrapper.find('[data-testid="webhook-test-result"]').text()).toBe('webhook returned non-2xx status 500')
    })

    it('does not test an invalid URL', async () => {
      const wrapper = await openPage(null)
      await enableWebhook(wrapper)
      await wrapper.find('#webhook-url').setValue('ftp://hooks.example.com')
      await clickTest(wrapper, { data: { ok: true } })

      expect(wrapper.text()).toContain('Must be an http(s) URL')
      expect(testBody()).toBeUndefined()
    })
  })
})
