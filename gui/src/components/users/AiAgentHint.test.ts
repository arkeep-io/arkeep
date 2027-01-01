import { beforeEach, describe, expect, it, vi } from 'vitest'
import { mountPage, settle } from '@/test/mount'
import AiAgentHint from './AiAgentHint.vue'

describe('AiAgentHint', () => {
  const writeText = vi.fn<(text: string) => Promise<void>>()

  beforeEach(() => {
    writeText.mockReset()
    writeText.mockResolvedValue(undefined)
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true })
  })

  it('links /llms.txt on this server and copies a starter prompt that points at it', async () => {
    const { wrapper } = await mountPage(AiAgentHint)
    const llms = `${window.location.origin}/llms.txt`

    expect(wrapper.text()).toContain('Use with an AI agent')
    expect(wrapper.get('a').attributes('href')).toBe(llms)
    const prompt = wrapper.get('[data-testid="ai-agent-prompt"]').text()
    expect(prompt).toContain(llms)
    expect(prompt).toContain('API token')

    await wrapper.findAll('button').find((b) => b.text() === 'Copy prompt')!.trigger('click')
    await settle()

    expect(writeText).toHaveBeenCalledWith(prompt)
    expect(wrapper.text()).toContain('Copied!')
  })

  it('says so when the clipboard refuses', async () => {
    writeText.mockRejectedValue(new Error('denied'))
    const { wrapper } = await mountPage(AiAgentHint)

    await wrapper.findAll('button').find((b) => b.text() === 'Copy prompt')!.trigger('click')
    await settle()

    expect(wrapper.text()).toContain('Could not copy')
  })
})
