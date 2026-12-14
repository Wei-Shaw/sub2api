import { describe, expect, it, vi, beforeEach, afterEach } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import { nextTick } from 'vue'

import UsageFilters from '../UsageFilters.vue'

const messages: Record<string, string> = {
  'admin.usage.accountTypeFilter': 'Account Type',
  'admin.usage.accountTypeAll': 'All accounts',
  'admin.usage.accountTypeReal': 'Real users',
  'admin.usage.accountTypeDetection': 'Detection accounts',
  'admin.usage.accountTypeAdmin': 'Admin accounts',
  'admin.usage.group': 'Group',
  'admin.usage.allGroups': 'All Groups',
}

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({ t: (key: string) => messages[key] ?? key }),
  }
})

vi.mock('@/api/admin', () => ({
  adminAPI: {
    usage: { searchUsers: vi.fn().mockResolvedValue([]), searchApiKeys: vi.fn().mockResolvedValue([]) },
    groups: { list: vi.fn().mockResolvedValue({ items: [] }) },
    dashboard: { getModelStats: vi.fn().mockResolvedValue({ models: [] }) },
    accounts: { list: vi.fn().mockResolvedValue({ items: [] }) },
  },
}))

const defaultFilters = () => ({
  user_id: undefined,
  api_key_id: undefined,
  account_id: undefined,
  model: null,
  request_type: null,
  native_compaction_v2: null,
  billing_type: null,
  billing_mode: null,
  upstream_model_mismatch: null,
  account_type: null,
  group_id: null,
  start_date: '',
  end_date: '',
})

const mountFilters = (mode: 'usage' | 'errors' = 'usage', filters = defaultFilters()) =>
  mount(UsageFilters, {
    attachTo: document.body,
    props: {
      modelValue: filters,
      exporting: false,
      startDate: '2026-11-01',
      endDate: '2026-11-19',
      showActions: false,
      modelOptions: [],
      mode,
    },
  })

// 下拉是 Teleport 到 body 的：触发器按钮显示**当前选中项**，选项在 body 上。
async function openTrigger(wrapper: ReturnType<typeof mountFilters>, currentLabel: string) {
  const trigger = wrapper
    .findAll('button.select-trigger')
    .find((button) => button.text().includes(currentLabel))
  expect(trigger, `找不到当前显示「${currentLabel}」的下拉`).toBeTruthy()
  await trigger!.trigger('click')
  await nextTick()
}

function optionLabels(): string[] {
  return Array.from(document.querySelectorAll('.select-option')).map((el) => el.textContent ?? '')
}

async function chooseOption(
  wrapper: ReturnType<typeof mountFilters>,
  currentLabel: string,
  optionLabel: string,
) {
  await openTrigger(wrapper, currentLabel)
  const option = Array.from(document.querySelectorAll('.select-option')).find((el) =>
    el.textContent?.includes(optionLabel),
  )
  expect(option, `找不到选项「${optionLabel}」，当前选项：${optionLabels().join(' / ')}`).toBeTruthy()
  ;(option as HTMLElement).click()
  await nextTick()
  await flushPromises()
}

describe('UsageFilters — account type filter', () => {
  let wrapper: ReturnType<typeof mountFilters> | null = null

  beforeEach(() => {
    wrapper = null
  })

  afterEach(() => {
    wrapper?.unmount()
    wrapper = null
    document.body.innerHTML = ''
  })

  it('offers all three account types plus "all accounts" on the usage tab', async () => {
    wrapper = mountFilters()
    await flushPromises()

    expect(wrapper.text()).toContain('Account Type')
    await openTrigger(wrapper, 'All accounts')
    const labels = optionLabels()
    expect(labels.some((label) => label.includes('All accounts'))).toBe(true)
    expect(labels.some((label) => label.includes('Real users'))).toBe(true)
    expect(labels.some((label) => label.includes('Detection accounts'))).toBe(true)
    expect(labels.some((label) => label.includes('Admin accounts'))).toBe(true)
  })

  it('writes the picked account type into the shared filters and emits change', async () => {
    wrapper = mountFilters()
    await flushPromises()

    await chooseOption(wrapper, 'All accounts', 'Real users')

    expect(wrapper.props('modelValue').account_type).toBe('real')
    expect(wrapper.emitted('change')).toBeTruthy()
  })

  it('is not rendered on the errors tab', async () => {
    wrapper = mountFilters('errors')
    await flushPromises()

    expect(wrapper.text()).not.toContain('Account Type')
  })
})
