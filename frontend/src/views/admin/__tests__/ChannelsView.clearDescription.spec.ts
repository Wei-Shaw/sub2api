import { defineComponent } from 'vue'
import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { Channel, UpdateChannelRequest } from '@/api/admin/channels'
import ChannelsView from '@/views/admin/ChannelsView.vue'

const { listChannels, updateChannel, getGroups, showError } = vi.hoisted(() => ({
  listChannels: vi.fn(),
  updateChannel: vi.fn(),
  getGroups: vi.fn(),
  showError: vi.fn()
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    channels: { list: listChannels, create: vi.fn(), update: updateChannel },
    groups: { getAll: getGroups },
    settings: { getWebSearchEmulationConfig: vi.fn().mockResolvedValue({ enabled: false }) }
  }
}))

vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showSuccess: vi.fn(), showError }) }))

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
        Pagination: true,
        ConfirmDialog: true,
        EmptyState: true,
        Select: true,
        Icon: true,
        PlatformIcon: true,
        PricingEntryCard: true
      }
    }
  })
}

function makeChannel(): Channel {
  return {
    id: 1, name: 'Relay', description: 'Old description', status: 'active',
    billing_model_source: 'channel_mapped', restrict_models: false,
    features_config: {}, group_ids: [11], model_pricing: [], model_mapping: {},
    apply_pricing_to_account_stats: false, account_stats_pricing_rules: [],
    created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z'
  }
}

async function editAndSubmitDescription(value: string) {
  const wrapper = mountView()
  await flushPromises()
  const edit = wrapper.findAll('button').find(button => button.text() === 'common.edit')
  expect(edit).toBeDefined()
  await edit!.trigger('click')
  await flushPromises()
  const textarea = wrapper.get('textarea[placeholder="admin.channels.form.descriptionPlaceholder"]')
  expect((textarea.element as HTMLTextAreaElement).value).toBe('Old description')
  await textarea.setValue(value)
  await wrapper.get('#channel-form').trigger('submit')
  await flushPromises()
  expect(showError).not.toHaveBeenCalled()
  expect(updateChannel).toHaveBeenCalledOnce()
  wrapper.unmount()
  return updateChannel.mock.calls[0][1] as UpdateChannelRequest
}

describe('ChannelsView edit description', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    localStorage.clear()
    listChannels.mockResolvedValue({ items: [makeChannel()], total: 1 })
    getGroups.mockResolvedValue([{ id: 11, name: 'Anthropic group', platform: 'anthropic', rate_multiplier: 1 }])
    updateChannel.mockImplementation(async (_id: number, request: UpdateChannelRequest) => ({ ...makeChannel(), ...request }))
  })

  it.each(['', '   '])('sends an empty description when the existing one is cleared (%j)', async value => {
    const request = await editAndSubmitDescription(value)
    expect(request).toHaveProperty('description', '')
  })

  it('sends the trimmed description when it is changed', async () => {
    const request = await editAndSubmitDescription('  New description  ')
    expect(request.description).toBe('New description')
  })
})
