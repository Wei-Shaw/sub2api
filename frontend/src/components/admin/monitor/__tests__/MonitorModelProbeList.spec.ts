import { mount, flushPromises, type VueWrapper } from '@vue/test-utils'
import { nextTick } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import type { ChannelMonitor } from '@/api/admin/channelMonitor'
import MonitorModelProbeList from '../MonitorModelProbeList.vue'
import {
  buildModelProbesFromDrafts,
  changedProbeDrafts,
  collectGroupModelRows,
  type ModelProbeGroupState,
} from '../modelProbePayload'

// 这个组件最容易被改坏的两件事，单测就盯这两件：
// 1) 「展开某一行改一改」只能影响这一行 —— 别的模型已配好的专属探针不能被顺手抹掉；
// 2) 「跟随渠道」的行绝不上行 key / 平台 / 网址（半成品探针写进库比不写更糟）。

const { monitorList } = vi.hoisted(() => ({ monitorList: vi.fn() }))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    channelMonitor: {
      list: (...args: unknown[]) => monitorList(...args),
    },
  },
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    // 用 key 当文案：断言不依赖任何一手翻译。
    useI18n: () => ({ t: (key: string) => key }),
  }
})

const GROUP_ID = 55
const OWN_CHANNEL_ID = 7

function makeMonitor(overrides: Partial<ChannelMonitor> = {}): ChannelMonitor {
  return {
    id: OWN_CHANNEL_ID,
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
    group_id: GROUP_ID,
    // gpt-5 已经有专属探针：它是最容易被「改别的模型」顺手抹掉的那一条。
    model_probes: [
      {
        model: 'gpt-5',
        provider: 'openai',
        endpoint: 'https://relay.example.com/v1',
        api_key_masked: 'sk-dedicated-****',
        follow_channel: false,
      },
    ],
    ...overrides,
  }
}

/** 同分组的另一个渠道：它的模型只能看，不能在这个弹窗里改。 */
function makeForeignChannel(): ChannelMonitor {
  return makeMonitor({
    id: 8,
    name: 'relay-b',
    primary_model: 'claude-sonnet-4-5',
    extra_models: [],
    model_probes: [],
  })
}

function mountList(props: Partial<InstanceType<typeof MonitorModelProbeList>['$props']> = {}) {
  return mount(MonitorModelProbeList, {
    props: {
      monitor: makeMonitor(),
      groupId: GROUP_ID,
      ownModels: [],
      ownChannelName: 'relay-a',
      defaultProvider: 'openai',
      ...props,
    },
  })
}

function lastState(wrapper: VueWrapper): ModelProbeGroupState {
  const events = wrapper.emitted('probe-state')
  if (!events || events.length === 0) throw new Error('probe-state was never emitted')
  return events[events.length - 1][0] as ModelProbeGroupState
}

/** 等渠道列表回来 + 草稿建好（两件事各跨一个 tick）。 */
async function settle() {
  await flushPromises()
  await nextTick()
  await nextTick()
}

let wrapper: VueWrapper | undefined

afterEach(() => {
  wrapper?.unmount()
  wrapper = undefined
})

beforeEach(() => {
  monitorList.mockReset().mockResolvedValue({
    items: [makeMonitor(), makeForeignChannel()],
    total: 2,
    page: 1,
    page_size: 200,
    pages: 1,
  })
})

describe('MonitorModelProbeList', () => {
  it('lists every model of the group and only lets the current channel be edited', async () => {
    wrapper = mountList()
    await settle()

    expect(monitorList).toHaveBeenCalledWith({ page: 1, page_size: 200 })
    // 本渠道的三个模型：每行一个，都能展开
    expect(wrapper.find('[data-test="group-model-gpt-5"]').exists()).toBe(true)
    expect(wrapper.find('[data-test="expand-gpt-5-mini"]').exists()).toBe(true)
    // 同分组别的渠道的模型：只列出来并写清楚归属，没有展开按钮（改了也保存不到那个渠道上）
    expect(wrapper.find('[data-test="group-model-claude-sonnet-4-5"]').exists()).toBe(true)
    expect(wrapper.find('[data-test="expand-claude-sonnet-4-5"]').exists()).toBe(false)
    expect(wrapper.get('[data-test="other-channel-claude-sonnet-4-5"]').text())
      .toBe('channelMonitorV2.modelProbeGroup.otherChannel')
  })

  it('emits nothing while every row still follows the channel', async () => {
    wrapper = mountList()
    await settle()

    // 没动过 = 别碰 model_probes：后端整份覆盖，乱发一份会把已配好的探针清光。
    expect(lastState(wrapper)).toEqual({ payload: null, invalidModels: [] })
  })

  it('sends only the expanded row and keeps the other dedicated probes', async () => {
    wrapper = mountList()
    await settle()

    await wrapper.get('[data-test="expand-kimi-k2"]').trigger('click')
    await wrapper.get('[data-test="follow-channel-kimi-k2"]').setValue(false)
    await wrapper.get('[data-test="provider-kimi-k2"]').setValue('kimi')
    await wrapper.get('[data-test="endpoint-kimi-k2"]').setValue(' https://api.moonshot.cn ')
    await wrapper.get('[data-test="api-key-kimi-k2"]').setValue(' sk-live-kimi ')
    await nextTick()

    const payload = lastState(wrapper).payload
    expect(payload).not.toBeNull()
    // 只多 kimi-k2 这一条；gpt-5 的专属配置原样保留，但 key 发空串（列表接口只回打码 key）
    expect(payload).toEqual([
      {
        model: 'gpt-5',
        provider: 'openai',
        endpoint: 'https://relay.example.com/v1',
        api_key: '',
        follow_channel: false,
      },
      {
        model: 'kimi-k2',
        provider: 'kimi',
        endpoint: 'https://api.moonshot.cn',
        api_key: 'sk-live-kimi',
        follow_channel: false,
      },
    ])
    // 没展开、没动过的行一条都不发
    expect(payload!.map((item) => item.model)).toEqual(['gpt-5', 'kimi-k2'])
  })

  it('never sends the key when a row goes back to following the channel', async () => {
    wrapper = mountList()
    await settle()

    await wrapper.get('[data-test="expand-gpt-5-mini"]').trigger('click')
    await wrapper.get('[data-test="follow-channel-gpt-5-mini"]').setValue(false)
    await wrapper.get('[data-test="api-key-gpt-5-mini"]').setValue('sk-typed-then-abandoned')
    // 又切回「跟随渠道」：这条就得回到最朴素的形状，一个专属值都不许带上行
    await wrapper.get('[data-test="follow-channel-gpt-5-mini"]').setValue(true)
    await nextTick()

    const self = lastState(wrapper).payload!.find((item) => item.model === 'gpt-5-mini')
    expect(self).toEqual({ model: 'gpt-5-mini', follow_channel: true, api_key: '' })
    expect(Object.keys(self!)).not.toContain('provider')
    expect(Object.keys(self!)).not.toContain('endpoint')
  })

  it('flags a half-filled row so the form can block saving', async () => {
    wrapper = mountList()
    await settle()

    await wrapper.get('[data-test="expand-kimi-k2"]').trigger('click')
    await wrapper.get('[data-test="follow-channel-kimi-k2"]').setValue(false)
    await nextTick()

    expect(lastState(wrapper).invalidModels).toEqual(['kimi-k2'])
    expect(wrapper.get('[data-test="row-error-kimi-k2"]').text())
      .toBe('channelMonitorV2.modelProbe.endpointRequired')

    // 补上网址 + key 以后就不再拦了
    await wrapper.get('[data-test="endpoint-kimi-k2"]').setValue('https://api.moonshot.cn')
    await wrapper.get('[data-test="api-key-kimi-k2"]').setValue('sk-live-kimi')
    await nextTick()
    expect(lastState(wrapper).invalidModels).toEqual([])
  })

  it('prefills the official endpoint only when the user asks for it', async () => {
    wrapper = mountList()
    await settle()

    await wrapper.get('[data-test="expand-kimi-k2"]').trigger('click')
    await wrapper.get('[data-test="follow-channel-kimi-k2"]').setValue(false)
    await wrapper.get('[data-test="provider-kimi-k2"]').setValue('deepseek')
    await nextTick()
    // 切平台不偷偷改已有网址（与「设置探针」弹窗同一条规则）
    expect((wrapper.get('[data-test="endpoint-kimi-k2"]').element as HTMLInputElement).value).toBe('')

    await wrapper.get('[data-test="use-official-kimi-k2"]').trigger('click')
    await nextTick()
    expect((wrapper.get('[data-test="endpoint-kimi-k2"]').element as HTMLInputElement).value)
      .toBe('https://api.deepseek.com')
  })

  it('shows the hint instead of rows while no group is bound', async () => {
    wrapper = mountList({ monitor: null, groupId: null, ownModels: ['gpt-5-mini'] })
    await settle()

    expect(wrapper.find('[data-test="group-model-pick"]').exists()).toBe(true)
    expect(monitorList).not.toHaveBeenCalled()
    expect(lastState(wrapper)).toEqual({ payload: null, invalidModels: [] })
  })
})

describe('collectGroupModelRows', () => {
  it('merges the models of the group and prefers the editable owner', () => {
    const rows = collectGroupModelRows(
      [makeMonitor(), makeForeignChannel()],
      OWN_CHANNEL_ID,
      ['gpt-5-mini', 'o3-mini'],
      'relay-a',
    )

    expect(rows.map((row) => row.model)).toEqual([
      'gpt-5',
      'gpt-5-mini',
      'kimi-k2',
      'claude-sonnet-4-5',
      'o3-mini',
    ])
    // 表单里刚填的模型（新建态还没有渠道记录）也要能设探针
    expect(rows.find((row) => row.model === 'o3-mini')).toEqual({
      model: 'o3-mini',
      channelId: OWN_CHANNEL_ID,
      channelName: 'relay-a',
      editable: true,
    })
    expect(rows.find((row) => row.model === 'claude-sonnet-4-5')?.editable).toBe(false)
  })

  it('drops the quota placeholder and duplicate models', () => {
    const rows = collectGroupModelRows(
      [makeMonitor({ primary_model: 'quota', extra_models: ['gpt-5', 'gpt-5'] })],
      OWN_CHANNEL_ID,
      [],
    )
    expect(rows.map((row) => row.model)).toEqual(['gpt-5'])
  })
})

describe('changedProbeDrafts / buildModelProbesFromDrafts', () => {
  const follow = { followChannel: true, provider: 'openai' as const, endpoint: '', apiKey: '' }

  it('treats blank-only differences as no change', () => {
    const changed = changedProbeDrafts([
      {
        model: 'gpt-5-mini',
        initial: { ...follow, endpoint: ' https://a.example.com ' },
        draft: { ...follow, endpoint: 'https://a.example.com' },
      },
    ])
    expect(changed).toEqual([])
  })

  it('keeps untouched dedicated probes and strips their plaintext key', () => {
    const payload = buildModelProbesFromDrafts(makeMonitor(), [
      { model: 'kimi-k2', followChannel: true, provider: 'openai', endpoint: '', apiKey: '' },
    ])
    expect(payload).toEqual([
      {
        model: 'gpt-5',
        provider: 'openai',
        endpoint: 'https://relay.example.com/v1',
        api_key: '',
        follow_channel: false,
      },
      { model: 'kimi-k2', follow_channel: true, api_key: '' },
    ])
  })
})
