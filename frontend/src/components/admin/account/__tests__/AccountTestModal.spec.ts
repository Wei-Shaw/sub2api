import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import AccountTestModal from '../AccountTestModal.vue'

const { getAvailableModels, copyToClipboard } = vi.hoisted(() => ({
  getAvailableModels: vi.fn(),
  copyToClipboard: vi.fn()
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: {
      getAvailableModels
    }
  }
}))

vi.mock('@/composables/useClipboard', () => ({
  useClipboard: () => ({
    copyToClipboard
  })
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  const messages: Record<string, string> = {
    'admin.accounts.imagePromptDefault': 'Generate a cute orange cat astronaut sticker on a clean pastel background.'
  }
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string, params?: Record<string, string | number>) => {
        if (key === 'admin.accounts.imageReceived' && params?.count) {
          return `received-${params.count}`
        }
        if (key === 'admin.accounts.imagePreviewAlt' && params?.index) {
          return `test-image-${params.index}`
        }
        return messages[key] || key
      }
    })
  }
})

function createStreamResponse(lines: string[]) {
  const encoder = new TextEncoder()
  const chunks = lines.map((line) => encoder.encode(line))
  let index = 0

  return {
    ok: true,
    body: {
      getReader: () => ({
        read: vi.fn().mockImplementation(async () => {
          if (index < chunks.length) {
            return { done: false, value: chunks[index++] }
          }
          return { done: true, value: undefined }
        })
      })
    }
  } as Response
}

function mountModal(account: Record<string, unknown> = {
  id: 42,
  name: 'Gemini Image Test',
  platform: 'gemini',
  type: 'apikey',
  status: 'active'
}) {
  return mount(AccountTestModal, {
    props: {
      show: false,
      account
    } as any,
    global: {
      stubs: {
        BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' },
        Select: { template: '<div class="select-stub"></div>' },
        TextArea: {
          props: ['modelValue'],
          emits: ['update:modelValue'],
          template: '<textarea class="textarea-stub" :value="modelValue" @input="$emit(\'update:modelValue\', $event.target.value)" />'
        },
        Icon: true
      }
    }
  })
}

describe('AccountTestModal', () => {
  beforeEach(() => {
    getAvailableModels.mockResolvedValue([
      { id: 'gemini-2.0-flash', display_name: 'Gemini 2.0 Flash' },
      { id: 'gemini-2.5-flash-image', display_name: 'Gemini 2.5 Flash Image' },
      { id: 'gemini-3.1-flash-image', display_name: 'Gemini 3.1 Flash Image' }
    ])
    copyToClipboard.mockReset()
    Object.defineProperty(globalThis, 'localStorage', {
      value: {
        getItem: vi.fn((key: string) => (key === 'auth_token' ? 'test-token' : null)),
        setItem: vi.fn(),
        removeItem: vi.fn(),
        clear: vi.fn()
      },
      configurable: true
    })
    global.fetch = vi.fn().mockResolvedValue(
      createStreamResponse([
        'data: {"type":"test_start","model":"gemini-2.5-flash-image"}\n',
        'data: {"type":"image","image_url":"data:image/png;base64,QUJD","mime_type":"image/png"}\n',
        'data: {"type":"test_complete","success":true}\n'
      ])
    ) as any
  })

  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('gemini 图片模型测试会携带提示词并渲染图片预览', async () => {
    const wrapper = mountModal()
    await wrapper.setProps({ show: true })
    await flushPromises()

    const promptInput = wrapper.find('textarea.textarea-stub')
    expect(promptInput.exists()).toBe(true)
    await promptInput.setValue('draw a tiny orange cat astronaut')

    const buttons = wrapper.findAll('button')
    const startButton = buttons.find((button) => button.text().includes('admin.accounts.batchTest.runSelected'))
    expect(startButton).toBeTruthy()

    await startButton!.trigger('click')
    await flushPromises()
    await flushPromises()

    expect(global.fetch).toHaveBeenCalledTimes(1)
    const [, request] = (global.fetch as any).mock.calls[0]
    expect(JSON.parse(request.body)).toEqual({
      model_id: 'gemini-3.1-flash-image',
      prompt: 'draw a tiny orange cat astronaut'
    })

    const preview = wrapper.find('img[alt="test-image-1"]')
    expect(preview.exists()).toBe(true)
    expect(preview.attributes('src')).toBe('data:image/png;base64,QUJD')
  })

  it('grok 账号测试默认选择 Grok 模型', async () => {
    getAvailableModels.mockResolvedValue([
      { id: 'grok-4.3', display_name: 'Grok 4.3' },
      { id: 'grok-build-0.1', display_name: 'Grok Build 0.1' }
    ])
    global.fetch = vi.fn().mockResolvedValue(
      createStreamResponse([
        'data: {"type":"test_start","model":"grok-4.3"}\n',
        'data: {"type":"content","text":"ok"}\n',
        'data: {"type":"test_complete","success":true}\n'
      ])
    ) as any

    const wrapper = mountModal({
      id: 13,
      name: 'Grok Account',
      platform: 'grok',
      type: 'oauth',
      status: 'active'
    })
    await wrapper.setProps({ show: true })
    await flushPromises()

    const buttons = wrapper.findAll('button')
    const startButton = buttons.find((button) => button.text().includes('admin.accounts.batchTest.runSelected'))
    expect(startButton).toBeTruthy()

    await startButton!.trigger('click')
    await flushPromises()

    expect(global.fetch).toHaveBeenCalledTimes(1)
    const [, request] = (global.fetch as any).mock.calls[0]
    expect(JSON.parse(request.body)).toEqual({
      model_id: 'grok-4.3',
      prompt: '',
      mode: 'text'
    })
  })

  it('OpenAI Compact 探测会携带 compact 测试模式', async () => {
    getAvailableModels.mockResolvedValue([
      { id: 'gpt-5.4', display_name: 'GPT-5.4' }
    ])
    global.fetch = vi.fn().mockResolvedValue(
      createStreamResponse([
        'data: {"type":"test_complete","success":true}\n'
      ])
    ) as any

    const wrapper = mountModal({
      id: 42,
      name: 'OpenAI OAuth',
      platform: 'openai',
      type: 'oauth',
      status: 'active'
    })
    await wrapper.setProps({ show: true })
    await flushPromises()

    ;(wrapper.vm as any).selectedModelId = 'gpt-5.4'
    ;(wrapper.vm as any).testMode = 'compact'
    await (wrapper.vm as any).startTest()
    await flushPromises()

    expect(global.fetch).toHaveBeenCalledTimes(1)
    const [, request] = (global.fetch as any).mock.calls[0]
    expect(JSON.parse(request.body)).toMatchObject({
      model_id: 'gpt-5.4',
      prompt: '',
      mode: 'compact'
    })
  })

  it('runs selected models sequentially, isolates image prompts and can select successes', async () => {
    const wrapper = mountModal()
    await wrapper.setProps({ show: true })
    await flushPromises()
    const rows = wrapper.findAll('tbody tr')
    await rows[2].get('input').setValue(true)
    await wrapper.get('textarea').setValue('image only')
    let finish!: (response: Response) => void
    const request = vi.fn()
      .mockImplementationOnce(() => new Promise<Response>(resolve => { finish = resolve }))
      .mockResolvedValueOnce(createStreamResponse(['data: {"type":"test_complete","success":true}']))
    global.fetch = request
    await wrapper.findAll('button').find(b => b.text().includes('batchTest.runSelected'))!.trigger('click')
    await flushPromises()
    expect(request).toHaveBeenCalledTimes(1)
    finish(createStreamResponse(['data: {"type":"error","error":"model unavailable"}\n']))
    await flushPromises()
    expect(request.mock.calls.map(([url, init]) => [url, JSON.parse(init.body)])).toEqual([
      [expect.stringContaining('/admin/accounts/42/test'), { model_id: 'gemini-3.1-flash-image', prompt: 'image only' }],
      [expect.stringContaining('/admin/accounts/42/test'), { model_id: 'gemini-2.0-flash', prompt: '' }]
    ])
    expect(rows[0].text()).toContain('model unavailable')
    expect(rows[2].text()).toContain('common.success')
    await wrapper.findAll('button').find(b => b.text().includes('batchTest.selectSuccessful'))!.trigger('click')
    expect(rows.map(row => row.get<HTMLInputElement>('input').element.checked)).toEqual([false, false, true])
  })

  it('limits a filtered run to visible rows and reports truncated responses', async () => {
    const wrapper = mountModal()
    await wrapper.setProps({ show: true })
    await flushPromises()
    await wrapper.get('input[type="search"]').setValue('2.0')
    await wrapper.get('thead input').setValue(true)
    expect(global.fetch).not.toHaveBeenCalled()
    vi.mocked(global.fetch).mockResolvedValueOnce(createStreamResponse([]))
    await wrapper.findAll('button').find(b => b.text().includes('batchTest.filtered'))!.trigger('click')
    await flushPromises()
    expect(global.fetch).toHaveBeenCalledTimes(1)
    expect(wrapper.get('tbody').text()).toContain('admin.accounts.testFailed')
    await wrapper.get('input[type="search"]').setValue('')
    expect(wrapper.findAll<HTMLInputElement>('tbody input').map(el => el.element.checked)).toEqual([true, false, true])
    await wrapper.findAll('tbody button')[1].trigger('click')
    await flushPromises()
    expect(global.fetch).toHaveBeenCalledTimes(2)
    expect(wrapper.findAll('tbody tr')[1].text()).toContain('common.success')
  })

  it('aborts on close and ignores late responses after reopening', async () => {
    const wrapper = mountModal()
    await wrapper.setProps({ show: true })
    await flushPromises()
    let finish!: (response: Response) => void
    const request = vi.fn(() => new Promise<Response>(resolve => { finish = resolve }))
    global.fetch = request
    await wrapper.findAll('button').find(b => b.text().includes('batchTest.all'))!.trigger('click')
    await flushPromises()
    const signal = vi.mocked(global.fetch).mock.calls[0][1]?.signal
    await wrapper.setProps({ show: false })
    expect(signal?.aborted).toBe(true)
    await wrapper.setProps({ show: true })
    finish(createStreamResponse(['data: {"type":"test_complete","success":true}\n']))
    await flushPromises()
    expect(request).toHaveBeenCalledTimes(1)
    expect(wrapper.get('tbody').text()).not.toContain('common.success')
  })

  it('moves on after a per-model timeout', async () => {
    const wrapper = mountModal()
    await wrapper.setProps({ show: true })
    await flushPromises()
    vi.mocked(global.fetch).mockImplementationOnce((_, init) => new Promise((_, reject) => {
      init?.signal?.addEventListener('abort', () => reject(new DOMException('Timeout', 'AbortError')))
    }))
    vi.useFakeTimers()
    try {
      await wrapper.findAll('button').find(b => b.text().includes('batchTest.all'))!.trigger('click')
      await vi.advanceTimersByTimeAsync(180_000)
      expect(global.fetch).toHaveBeenCalledTimes(3)
      const rows = wrapper.findAll('tbody tr')
      expect(rows[0].text()).toContain('batchTest.timeout')
      expect(rows[1].text()).toContain('common.success')
    } finally {
      vi.useRealTimers()
    }
  })
})
