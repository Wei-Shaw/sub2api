import { describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import OpsConcurrencyCard from '../OpsConcurrencyCard.vue'

const mockGetConcurrencyStats = vi.fn()
const mockGetAccountAvailability = vi.fn()

vi.mock('@/api/admin/ops', () => ({
  opsAPI: {
    getConcurrencyStats: (...args: unknown[]) => mockGetConcurrencyStats(...args),
    getAccountAvailabilityStats: (...args: unknown[]) => mockGetAccountAvailability(...args),
    getUserConcurrencyStats: vi.fn().mockResolvedValue({ enabled: true, user: {} })
  }
}))

vi.mock('vue-i18n', () => ({
  useI18n: () => ({ t: (key: string) => key })
}))

describe('OpsConcurrencyCard composite group visibility', () => {
  it('shows composite groups alongside matching concrete platform groups when platformFilter is set', async () => {
    mockGetConcurrencyStats.mockResolvedValueOnce({
      enabled: true,
      platform: {},
      group: {
        '10': { group_id: 10, group_name: 'Composite Pool', platform: 'composite', current_in_use: 3, max_capacity: 10, waiting_in_queue: 0 },
        '11': { group_id: 11, group_name: 'DeepSeek Direct', platform: 'deepseek', current_in_use: 1, max_capacity: 5, waiting_in_queue: 0 },
        '12': { group_id: 12, group_name: 'OpenAI Only', platform: 'openai', current_in_use: 2, max_capacity: 5, waiting_in_queue: 0 }
      },
      account: {}
    })
    mockGetAccountAvailability.mockResolvedValueOnce({
      enabled: true,
      platform: {},
      group: {
        '10': { group_id: 10, group_name: 'Composite Pool', platform: 'composite', total_accounts: 4, available_count: 4, rate_limit_count: 0, error_count: 0 },
        '11': { group_id: 11, group_name: 'DeepSeek Direct', platform: 'deepseek', total_accounts: 2, available_count: 2, rate_limit_count: 0, error_count: 0 },
        '12': { group_id: 12, group_name: 'OpenAI Only', platform: 'openai', total_accounts: 2, available_count: 2, rate_limit_count: 0, error_count: 0 }
      },
      account: {}
    })

    const wrapper = mount(OpsConcurrencyCard, {
      props: { platformFilter: 'deepseek', groupIdFilter: null, refreshToken: 0 }
    })
    await flushPromises()

    const text = wrapper.text()
    expect(text).toContain('Composite Pool')
    expect(text).toContain('DeepSeek Direct')
    expect(text).not.toContain('OpenAI Only')
    wrapper.unmount()
  })
})
