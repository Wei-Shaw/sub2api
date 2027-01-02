import { describe, expect, it, vi, beforeEach } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'

import UserTokenRanking from '../UserTokenRanking.vue'

const getUserBreakdown = vi.fn()

vi.mock('@/api/admin/dashboard', () => ({
  getUserBreakdown: (...args: unknown[]) => getUserBreakdown(...args),
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string) => key,
    }),
  }
})

const item = (id: number, tokens: number) => ({
  user_id: id,
  username: `user${id}`,
  email: `u${id}@test.com`,
  requests: 1,
  input_tokens: tokens,
  output_tokens: 0,
  cache_tokens: 0,
  total_tokens: tokens,
  actual_cost: 0.5,
})

const mountRanking = (props: Record<string, unknown> = {}) =>
  mount(UserTokenRanking, {
    props: {
      startDate: '2026-07-01',
      endDate: '2026-07-08',
      filters: {},
      ...props,
    },
    global: { stubs: { Select: true, LoadingSpinner: true } },
  })

describe('UserTokenRanking', () => {
  beforeEach(() => {
    getUserBreakdown.mockReset()
    localStorage.removeItem('admin-usage-ranking-show-username')
    getUserBreakdown.mockResolvedValue({ users: [item(1, 100), item(2, 50)] })
  })

  it('loads on mount with shared filters and emits select-user with id + email on row click', async () => {
    const wrapper = mountRanking({ filters: { group_id: 3 }, model: 'claude-fable-5' })
    await flushPromises()

    expect(getUserBreakdown).toHaveBeenCalledWith(expect.objectContaining({
      group_id: 3,
      model: 'claude-fable-5',
      start_date: '2026-07-01',
      end_date: '2026-07-08',
      sort_by: 'total_tokens',
      limit: 50,
    }))

    const rows = wrapper.findAll('tbody tr')
    expect(rows).toHaveLength(2)

    await rows[0].trigger('click')
    expect(wrapper.emitted('select-user')![0]).toEqual([1, 'u1@test.com'])
  })

  it('reloads when shared filters change', async () => {
    const wrapper = mountRanking()
    await flushPromises()
    expect(getUserBreakdown).toHaveBeenCalledTimes(1)

    await wrapper.setProps({ filters: { user_id: 9 } })
    await flushPromises()

    expect(getUserBreakdown).toHaveBeenCalledTimes(2)
    expect(getUserBreakdown).toHaveBeenLastCalledWith(expect.objectContaining({ user_id: 9 }))
  })

  it('shows the username column only after it is enabled from column settings', async () => {
    const wrapper = mountRanking()
    await flushPromises()

    expect(wrapper.find('[data-testid="user-ranking-username-column"]').exists()).toBe(false)

    await wrapper.find('[data-testid="user-ranking-column-settings"]').trigger('click')
    await wrapper.find('[data-testid="user-ranking-column-toggle-username"]').trigger('click')

    expect(wrapper.find('[data-testid="user-ranking-username-column"]').exists()).toBe(true)
    expect(wrapper.find('tbody tr').text()).toContain('user1')
    expect(localStorage.getItem('admin-usage-ranking-show-username')).toBe('true')
    expect(getUserBreakdown).toHaveBeenCalledTimes(1)
    getUserBreakdown.mockResolvedValueOnce({ users: [item(3, 42)] })
    await wrapper.setProps({ filters: { user_id: 3 } })
    await flushPromises()
    expect(wrapper.get('tbody tr').text()).toContain('user3')
    await wrapper.get('tbody tr').trigger('click')
    expect(wrapper.emitted('select-user')![0]).toEqual([3, 'u3@test.com'])
  })

  it('dismisses column settings on Escape without changing visibility', async () => {
    const wrapper = mountRanking()
    await flushPromises()
    const settings = wrapper.get('[data-testid="user-ranking-column-settings"]')
    await settings.trigger('click')
    await settings.trigger('keydown', { key: 'Escape' })
    expect(settings.attributes('aria-expanded')).toBe('false')
  })

  it('restores visibility, handles blank names and allows hiding without reloading', async () => {
    localStorage.setItem('admin-usage-ranking-show-username', 'true')
    getUserBreakdown.mockResolvedValueOnce({ users: [{ ...item(1, 100), username: '' }] })
    const wrapper = mountRanking()
    await flushPromises()
    expect(wrapper.get('tbody tr td:nth-child(3)').text()).toBe('admin.usage.tokenRanking.usernameUnset')
    await wrapper.get('[data-testid="user-ranking-column-settings"]').trigger('click')
    await wrapper.get('[data-testid="user-ranking-column-toggle-username"]').trigger('click')
    expect(wrapper.find('[data-testid="user-ranking-username-column"]').exists()).toBe(false)
    expect(localStorage.getItem('admin-usage-ranking-show-username')).toBe('false')
    expect(getUserBreakdown).toHaveBeenCalledTimes(1)
  })
})
