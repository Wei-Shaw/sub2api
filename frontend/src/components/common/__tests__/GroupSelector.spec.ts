import { mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import GroupSelector from '../GroupSelector.vue'

const authState = { isSimpleMode: false }

vi.mock('@/stores', () => ({ useAuthStore: () => authState }))
vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return { ...actual, useI18n: () => ({ t: (key: string) => key }) }
})

const groups = [
  { id: 1, name: 'Basic', platform: 'anthropic', status: 'active' },
  { id: 2, name: 'Composite', platform: 'composite', status: 'active' },
  { id: 3, name: 'OpenAI', platform: 'openai', status: 'active' },
  { id: 4, name: 'Gemini', platform: 'gemini', status: 'active' },
  { id: 5, name: 'Antigravity', platform: 'antigravity', status: 'active' }
] as any

const mountSelector = (props: Record<string, unknown> = {}) => mount(GroupSelector, {
  props: { modelValue: [], groups, ...props } as any,
  global: { stubs: { GroupBadge: { props: ['name'], template: '<span>{{ name }}</span>' }, Icon: true } }
})

describe('GroupSelector simple-mode binding policy', () => {
  beforeEach(() => { authState.isSimpleMode = false })

  it('hides composite groups in simple mode and preserves basic groups', () => {
    authState.isSimpleMode = true
    const wrapper = mountSelector()
    expect(wrapper.text()).toContain('Basic')
    expect(wrapper.text()).not.toContain('Composite')
  })

  it('keeps composite groups available in advanced mode', () => {
    const wrapper = mountSelector()
    expect(wrapper.text()).toContain('Composite')
  })

  it('cleans hidden historical composite IDs while preserving visible selections', () => {
    authState.isSimpleMode = true
    const wrapper = mountSelector({ modelValue: [1, 2] })
    expect(wrapper.emitted('update:modelValue')).toEqual([[[1]]])
  })
})

describe('GroupSelector platform compatibility', () => {
  beforeEach(() => { authState.isSimpleMode = false })

  it('filters by single platform and keeps composite groups', () => {
    const wrapper = mountSelector({ platforms: ['openai', 'openai'] })
    expect(wrapper.text()).toContain('OpenAI')
    expect(wrapper.text()).toContain('Composite')
    expect(wrapper.text()).not.toContain('Basic')
    expect(wrapper.text()).not.toContain('Gemini')
  })

  it('keeps only composite groups when multiple platforms are selected', () => {
    const wrapper = mountSelector({ platforms: ['openai', 'anthropic'] })
    expect(wrapper.text()).toContain('Composite')
    expect(wrapper.text()).not.toContain('OpenAI')
    expect(wrapper.text()).not.toContain('Basic')

    authState.isSimpleMode = true
    const simpleWrapper = mountSelector({ platforms: ['openai', 'anthropic'] })
    expect(simpleWrapper.text()).toContain('common.noGroupsAvailable')
    expect(simpleWrapper.text()).not.toContain('Composite')
  })

  it('handles antigravity mixedScheduling and prunes incompatible IDs', async () => {
    const wrapper = mountSelector({ modelValue: [1, 4, 5, 99], platforms: ['antigravity'], mixedScheduling: true })
    expect(wrapper.text()).toContain('Antigravity')
    expect(wrapper.text()).toContain('Basic')
    expect(wrapper.text()).toContain('Gemini')
    expect(wrapper.emitted('update:modelValue')).toBeUndefined()

    await wrapper.setProps({ mixedScheduling: false })
    expect(wrapper.text()).not.toContain('Basic')
    expect(wrapper.text()).not.toContain('Gemini')
    expect(wrapper.emitted('update:modelValue')).toEqual([[[5, 99]]])
  })

  it('prunes known incompatible IDs when target platforms change', async () => {
    const wrapper = mountSelector({ modelValue: [1, 2, 3, 99], platform: 'openai' })
    expect(wrapper.emitted('update:modelValue')).toEqual([[[2, 3, 99]]])

    await wrapper.setProps({ modelValue: [2, 3, 99], platform: undefined, platforms: ['openai', 'anthropic'] })
    const emitted = wrapper.emitted('update:modelValue') ?? []
    expect(emitted[emitted.length - 1]).toEqual([[2, 99]])
  })
})
