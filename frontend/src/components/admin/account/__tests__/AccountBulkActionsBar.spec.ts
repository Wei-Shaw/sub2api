import { describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'

import AccountBulkActionsBar from '../AccountBulkActionsBar.vue'

vi.mock('vue-i18n', () => ({
  useI18n: () => ({
    t: (key: string) => key
  })
}))

describe('AccountBulkActionsBar', () => {
  it('allows selecting all results before any row is selected', async () => {
    const wrapper = mount(AccountBulkActionsBar, {
      props: {
        selectedIds: [],
        totalResults: 45,
        selectingAll: false,
        allResultsSelected: false
      }
    })

    const button = wrapper.findAll('button').find(item =>
      item.text().includes('admin.accounts.bulkActions.selectAllResults')
    )

    expect(button).toBeDefined()
    await button!.trigger('click')
    expect(wrapper.emitted('select-all-results')).toHaveLength(1)
  })

  it('preserves the upstream billing probe action from v0.1.166', async () => {
    const wrapper = mount(AccountBulkActionsBar, {
      props: {
        selectedIds: [1],
        totalResults: 45,
        selectingAll: false,
        allResultsSelected: false
      }
    })

    const button = wrapper.findAll('button').find(item =>
      item.text().includes('admin.accounts.bulkActions.probeUpstreamBilling')
    )

    expect(button).toBeDefined()
    await button!.trigger('click')
    expect(wrapper.emitted('probe-upstream-billing')).toHaveLength(1)
  })

  it('shows eligible count and mixed-selection tooltip for OpenAI Fast bulk buttons', async () => {
    const wrapper = mount(AccountBulkActionsBar, {
      props: {
        selectedIds: [1, 2, 3, 4],
        totalResults: 10,
        selectingAll: false,
        allResultsSelected: false,
        canToggleOpenAIFast: true,
        openAIFastEligibleCount: 2,
        openAIFastSkippedCount: 2
      }
    })

    const enableBtn = wrapper.get('[data-testid="bulk-enable-openai-fast"]')
    const disableBtn = wrapper.get('[data-testid="bulk-disable-openai-fast"]')
    expect(enableBtn.text()).toContain('(2)')
    expect(disableBtn.text()).toContain('(2)')
    expect(enableBtn.attributes('title')).toBe('admin.accounts.bulkActions.openaiFastMixedHint')

    await enableBtn.trigger('click')
    await disableBtn.trigger('click')
    expect(wrapper.emitted('toggle-openai-fast')).toEqual([[true], [false]])
  })

  it('hides OpenAI Fast bulk buttons when no eligible accounts are selected', () => {
    const wrapper = mount(AccountBulkActionsBar, {
      props: {
        selectedIds: [1, 2],
        totalResults: 10,
        selectingAll: false,
        allResultsSelected: false,
        canToggleOpenAIFast: false,
        openAIFastEligibleCount: 0,
        openAIFastSkippedCount: 2
      }
    })

    expect(wrapper.find('[data-testid="bulk-enable-openai-fast"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="bulk-disable-openai-fast"]').exists()).toBe(false)
  })
})
