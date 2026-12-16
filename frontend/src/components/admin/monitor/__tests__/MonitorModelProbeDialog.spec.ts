import { mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import { afterEach, describe, expect, it, vi } from 'vitest'

import type { ChannelMonitor, ModelProbePayload } from '@/api/admin/channelMonitor'
import MonitorModelProbeDialog from '../MonitorModelProbeDialog.vue'
import { buildModelProbesPayload } from '../modelProbePayload'

// 这两件事最容易在没人注意时坏掉，所以单独盯：
// 1) 打开「跟随渠道」时，平台/网址/Key 三个输入必须真的禁用（而不是只变灰还能改）；
// 2) 保存时上行的 payload 结构必须对，尤其「别的模型的专属探针不能被我顺手抹掉」。

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    // 用 key 当文案，断言就不用依赖任何一手翻译。
    useI18n: () => ({ t: (key: string) => key }),
  }
})

function makeMonitor(overrides: Partial<ChannelMonitor> = {}): ChannelMonitor {
  return {
    id: 7,
    name: 'relay-a',
    provider: 'openai',
    api_mode: 'chat_completions',
    endpoint: 'https://relay.example.com/v1',
    api_key_masked: 'sk-chan-****',
    primary_model: 'gpt-5',
    extra_models: ['gpt-5-mini', 'kimi-k2'],
    group_name: '',
    sort_order: 0,
    enabled: true,
    interval_seconds: 60,
    jitter_seconds: 0,
    last_checked_at: null,
    created_by: 1,
    created_at: '2026-09-01T00:00:00Z',
    updated_at: '2026-09-01T00:00:00Z',
    primary_status: 'operational',
    primary_latency_ms: 500,
    availability_7d: 99,
    extra_models_status: [],
    template_id: null,
    extra_headers: {},
    body_override_mode: 'off',
    body_override: null,
    check_mode: 'probe',
    account_id: null,
    group_id: null,
    ...overrides,
  }
}

// BaseDialog 内部用 <Teleport to="body">，所以内容不在 wrapper 里，得挂在 document.body 上找。
function mountDialog(props: Partial<InstanceType<typeof MonitorModelProbeDialog>['$props']> = {}) {
  return mount(MonitorModelProbeDialog, {
    attachTo: document.body,
    props: {
      show: true,
      monitor: makeMonitor(),
      model: 'gpt-5-mini',
      saving: false,
      ...props,
    },
  })
}

/** 从挂在 body 上的真实 DOM 里取元素（wrapper.get 只看组件自己的子树）。 */
function q(selector: string): HTMLElement {
  const el = document.body.querySelector<HTMLElement>(selector)
  if (!el) throw new Error(`element not found: ${selector}`)
  return el
}

describe('MonitorModelProbeDialog', () => {
  afterEach(() => {
    // teleport 到 body 的内容不会随 wrapper.unmount 一起清掉，手动收尾免得串测试。
    document.body.innerHTML = ''
  })

  it('follows the channel by default and disables the three fields', async () => {
    mountDialog()

    // 默认就是「跟随渠道」
    expect((q('[data-test="follow-channel"]') as HTMLInputElement).checked).toBe(true)

    // 三个字段都必须 disabled —— 这是「跟随渠道」的核心视觉与行为约定
    expect(q('[data-test="provider"]').hasAttribute('disabled')).toBe(true)
    expect(q('[data-test="endpoint"]').hasAttribute('disabled')).toBe(true)
    expect(q('[data-test="api-key"]').hasAttribute('disabled')).toBe(true)

    // 点开关 = 真的切换组件内部状态（不是改 DOM 属性骗过断言）
    q('[data-test="follow-channel"]').click()
    await nextTick()

    expect(q('[data-test="provider"]').hasAttribute('disabled')).toBe(false)
    expect(q('[data-test="endpoint"]').hasAttribute('disabled')).toBe(false)
    expect(q('[data-test="api-key"]').hasAttribute('disabled')).toBe(false)
  })

  it('emits a follow_channel payload with no key when following the channel', async () => {
    const wrapper = mountDialog()
    q('[data-test="save"]').click()
    await nextTick()

    const events = wrapper.emitted('save')
    expect(events).toBeTruthy()
    // 2026-11-26 起 save 的入参是「探针 + 这个模型的新名字」（改名和改探针一次提交）。
    const payload = events![0][0] as { probes: ModelProbePayload[]; nextModel: string }
    expect(payload.probes).toEqual([{ model: 'gpt-5-mini', follow_channel: true, api_key: '' }])
    // 没改名时 nextModel 就是当前名字，父组件据此判断「不用改」
    expect(payload.nextModel).toBe('gpt-5-mini')
  })

  it('改名：把模型名输入框里的值一起带出去（父组件据此一次 PUT 提交改名 + 探针）', async () => {
    const wrapper = mountDialog()
    const input = q('[data-test="model-name"]') as HTMLInputElement
    expect(input.value).toBe('gpt-5-mini')
    input.value = 'gpt-5-mini-astro'
    input.dispatchEvent(new Event('input'))
    await nextTick()

    q('[data-test="save"]').click()
    await nextTick()

    const payload = wrapper.emitted('save')![0][0] as { probes: ModelProbePayload[]; nextModel: string }
    expect(payload.nextModel).toBe('gpt-5-mini-astro')
  })

  it('删除：主模型点了没反应（按钮禁用并写明原因），扩展模型点两下才真的发 remove', async () => {
    // 主模型：按钮 disabled + 文案就是原因，点也不发事件
    const primary = mountDialog({ model: 'gpt-5' })
    const primaryBtn = q('[data-test="delete-model"]') as HTMLButtonElement
    expect(primaryBtn.disabled).toBe(true)
    expect(primaryBtn.textContent?.trim()).toBe('channelMonitorV2.modelProbe.deletePrimaryBlocked')
    primaryBtn.click()
    await nextTick()
    expect(primary.emitted('remove')).toBeFalsy()
    primary.unmount()
    document.body.innerHTML = ''

    // 扩展模型：第一下只是「确认删除」，第二下才发
    const wrapper = mountDialog()
    const btn = q('[data-test="delete-model"]') as HTMLButtonElement
    expect(btn.disabled).toBe(false)
    btn.click()
    await nextTick()
    expect(wrapper.emitted('remove')).toBeFalsy()
    expect(q('[data-test="delete-model"]').textContent?.trim())
      .toBe('channelMonitorV2.modelProbe.deleteConfirm')
    q('[data-test="delete-model"]').click()
    await nextTick()
    expect(wrapper.emitted('remove')![0][0]).toBe('gpt-5-mini')
  })

  it('关掉「跟随渠道」后不再强制填写：渠道的网址自动带过来，Key 留空=继续用渠道的', async () => {
    // 2026-12-10 主人：「关掉后渠道的还在，只是可以自己修改」
    // 以前关掉只是解锁输入框、里面是空的，逼用户手抄渠道的网址和 Key；
    // 现在网址直接带过来（可改可清空），Key 留空就沿用渠道的（后端按字段兜底）。
    const wrapper = mountDialog()
    q('[data-test="follow-channel"]').click()
    await nextTick()

    // 渠道的上游网址已经填进输入框
    expect((q('[data-test="endpoint"]') as HTMLInputElement).value).toBe('https://relay.example.com/v1')
    // 下面还摆一句「渠道当前：…」，让人知道自己在覆盖什么
    // i18n 在测试里只返回 key，所以这里断言「那行提示确实渲染了」即可（真实文案由 i18n 完整性用例保证）
    expect(q('[data-test="endpoint-inherit-hint"]').textContent).toContain('channelMonitorV2.modelProbe.endpointInherit')
    // 不填任何东西也能保存（留空 = 沿用渠道）
    q('[data-test="save"]').click()
    await nextTick()
    expect(wrapper.emitted('save')).toBeTruthy()
  })

  it('fills the official endpoint for a provider that has one', async () => {
    mountDialog()
    q('[data-test="follow-channel"]').click()
    await nextTick()

    const select = q('[data-test="provider"]') as HTMLSelectElement
    select.value = 'deepseek'
    select.dispatchEvent(new Event('change'))
    await nextTick()

    q('[data-test="use-official"]').click()
    await nextTick()

    expect((q('[data-test="endpoint"]') as HTMLInputElement).value).toBe('https://api.deepseek.com')
  })
})

describe('buildModelProbesPayload', () => {
  const customOther = {
    model: 'kimi-k2',
    provider: 'kimi' as const,
    endpoint: 'https://api.moonshot.cn',
    api_key_masked: 'sk-****-other',
    follow_channel: false,
  }
  const followOther = { model: 'gpt-5', provider: 'openai' as const, follow_channel: true }

  it('keeps other dedicated probes but never resends their plaintext key', () => {
    const payload = buildModelProbesPayload(
      makeMonitor({ model_probes: [customOther, followOther] }),
      'gpt-5-mini',
      { followChannel: true, provider: 'openai', endpoint: '', apiKey: '' },
    )

    expect(payload).toHaveLength(2)
    // 别的模型的专属配置原样保留，但 key 必须置空 = 「不改动已存的那个」
    expect(payload[0]).toEqual({
      model: 'kimi-k2',
      provider: 'kimi',
      endpoint: 'https://api.moonshot.cn',
      api_key: '',
      follow_channel: false,
    })
    // 跟随渠道的那条不进 payload（只存专属的，和真实后端的约定一致）
    expect(payload.some((p) => p.model === 'gpt-5')).toBe(false)
    expect(payload[1]).toEqual({ model: 'gpt-5-mini', follow_channel: true, api_key: '' })
  })

  it('sends platform / endpoint / trimmed key for a dedicated probe', () => {
    const payload = buildModelProbesPayload(makeMonitor(), 'gpt-5-mini', {
      followChannel: false,
      provider: 'deepseek',
      endpoint: '  https://api.deepseek.com  ',
      apiKey: ' sk-abc ',
    })

    expect(payload).toEqual([{
      model: 'gpt-5-mini',
      provider: 'deepseek',
      endpoint: 'https://api.deepseek.com',
      api_key: 'sk-abc',
      follow_channel: false,
    }])
  })
})
