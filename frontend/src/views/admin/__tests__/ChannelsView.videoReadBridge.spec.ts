import { defineComponent } from 'vue'
import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { Channel, CreateChannelRequest, UpdateChannelRequest } from '@/api/admin/channels'
import ChannelsView from '@/views/admin/ChannelsView.vue'

const { listChannels, createChannel, updateChannel, getGroups, showSuccess, showError } = vi.hoisted(() => ({
  listChannels: vi.fn(),
  createChannel: vi.fn(),
  updateChannel: vi.fn(),
  getGroups: vi.fn(),
  showSuccess: vi.fn(),
  showError: vi.fn()
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    channels: { list: listChannels, create: createChannel, update: updateChannel },
    groups: { getAll: getGroups },
    settings: { getWebSearchEmulationConfig: vi.fn().mockResolvedValue({ enabled: false }) }
  }
}))

vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showSuccess, showError }) }))

vi.mock('vue-i18n', async () => ({
  ...await vi.importActual<typeof import('vue-i18n')>('vue-i18n'),
  useI18n: () => ({ t: (key: string) => key })
}))

function mountView() {
  return mount(ChannelsView, {
    global: {
      stubs: {
        AppLayout: defineComponent({ template: '<main><slot /></main>' }),
        TablePageLayout: defineComponent({
          template: '<section><slot name="filters" /><slot name="table" /><slot name="pagination" /></section>'
        }),
        BaseDialog: defineComponent({
          props: ['show'],
          template: '<section v-if="show"><slot /><slot name="footer" /></section>'
        }),
        DataTable: defineComponent({
          props: ['data'],
          template: '<div v-for="row in data" :key="row.id"><slot name="cell-actions" :row="row" /></div>'
        }),
        Select: defineComponent({
          props: ['modelValue', 'options'],
          emits: ['update:modelValue'],
          template: '<select :value="modelValue" @change="$emit(\'update:modelValue\', $event.target.value)"><option v-for="o in options" :key="o.value" :value="o.value">{{ o.label }}</option></select>'
        }),
        Pagination: true,
        ConfirmDialog: true,
        EmptyState: true,
        Icon: true,
        PlatformIcon: true,
        PricingEntryCard: true
      }
    }
  })
}

type View = ReturnType<typeof mountView>

async function clickButton(wrapper: View, text: string) {
  const button = wrapper.findAll('button').find(button => button.text() === text)
  expect(button).toBeDefined()
  await button!.trigger('click')
  await flushPromises()
}

function platformCheckbox(wrapper: View, platform: string) {
  return wrapper.findAll('label')
    .find(label => label.text() === `admin.groups.platforms.${platform}`)!
    .get('input[type="checkbox"]')
}

function makeChannel(features: Record<string, unknown>): Channel {
  return {
    id: 1, name: 'OpenAI channel', description: '', status: 'active',
    billing_model_source: 'channel_mapped', restrict_models: false,
    features_config: features, group_ids: [22], model_pricing: [], model_mapping: {},
    apply_pricing_to_account_stats: false, account_stats_pricing_rules: [],
    created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z'
  }
}

describe('ChannelsView Codex video_read bridge', () => {
  let stored: Channel[]

  beforeEach(() => {
    vi.clearAllMocks()
    localStorage.clear()
    stored = []
    listChannels.mockImplementation(async () => ({ items: stored, total: stored.length }))
    getGroups.mockResolvedValue([
      { id: 22, name: 'OpenAI group', platform: 'openai', rate_multiplier: 1 }
    ])
    createChannel.mockImplementation(async (request: CreateChannelRequest) => {
      const channel = makeChannel(request.features_config || {})
      channel.group_ids = request.group_ids || []
      stored = [channel]
      return channel
    })
    updateChannel.mockImplementation(async (_id: number, request: UpdateChannelRequest) => {
      stored = [{ ...stored[0], ...request } as Channel]
      return stored[0]
    })
  })

  it('omits codex_video_read_bridge when left as inherit and submits explicit true/false overrides', async () => {
    const wrapper = mountView()
    await flushPromises()
    await clickButton(wrapper, 'admin.channels.createChannel')
    await wrapper.get('input[required]').setValue('OpenAI video channel')
    await platformCheckbox(wrapper, 'openai').setValue(true)
    await clickButton(wrapper, 'admin.groups.platforms.openai')
    await wrapper.findAll('label').find(label => label.text().includes('OpenAI group'))!
      .get('input[type="checkbox"]').setValue(true)

    expect(
      (wrapper.get('[data-testid="channel-codex-video-read-bridge-select"]').element as HTMLSelectElement).value
    ).toBe('inherit')

    await wrapper.get('#channel-form').trigger('submit')
    await flushPromises()
    expect(showError).not.toHaveBeenCalled()
    expect(createChannel).toHaveBeenCalledOnce()
    expect(createChannel.mock.calls[0][0].features_config).not.toHaveProperty('codex_video_read_bridge')

    await clickButton(wrapper, 'common.edit')
    await clickButton(wrapper, 'admin.groups.platforms.openai')
    await wrapper.get('[data-testid="channel-codex-video-read-bridge-select"]').setValue('enabled')
    await wrapper.get('#channel-form').trigger('submit')
    await flushPromises()
    expect(updateChannel).toHaveBeenCalledOnce()
    expect(updateChannel.mock.calls[0][1].features_config?.codex_video_read_bridge).toEqual({ openai: true })

    updateChannel.mockClear()
    await clickButton(wrapper, 'common.edit')
    await clickButton(wrapper, 'admin.groups.platforms.openai')
    expect(
      (wrapper.get('[data-testid="channel-codex-video-read-bridge-select"]').element as HTMLSelectElement).value
    ).toBe('enabled')
    await wrapper.get('[data-testid="channel-codex-video-read-bridge-select"]').setValue('disabled')
    await wrapper.get('#channel-form').trigger('submit')
    await flushPromises()
    expect(updateChannel.mock.calls[0][1].features_config?.codex_video_read_bridge).toEqual({ openai: false })

    updateChannel.mockClear()
    await clickButton(wrapper, 'common.edit')
    await clickButton(wrapper, 'admin.groups.platforms.openai')
    await wrapper.get('[data-testid="channel-codex-video-read-bridge-select"]').setValue('inherit')
    await wrapper.get('#channel-form').trigger('submit')
    await flushPromises()
    expect(updateChannel.mock.calls[0][1].features_config).not.toHaveProperty('codex_video_read_bridge')
    wrapper.unmount()
  })

  it('hydrates boolean shorthand codex_video_read_bridge from existing channel config', async () => {
    stored = [makeChannel({ codex_video_read_bridge: true })]
    const wrapper = mountView()
    await flushPromises()
    await clickButton(wrapper, 'common.edit')
    await clickButton(wrapper, 'admin.groups.platforms.openai')
    expect(
      (wrapper.get('[data-testid="channel-codex-video-read-bridge-select"]').element as HTMLSelectElement).value
    ).toBe('enabled')
    wrapper.unmount()
  })
})
