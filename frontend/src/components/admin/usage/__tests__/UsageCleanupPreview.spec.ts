import { afterEach, expect, it, vi } from 'vitest'
import { enableAutoUnmount, mount } from '@vue/test-utils'
import UsageCleanupDialog from '../UsageCleanupDialog.vue'

const { createCleanupTask } = vi.hoisted(() => ({ createCleanupTask: vi.fn() }))
vi.mock('@/api/admin', () => ({ adminAPI: { groups: { list: async () => ({ items: [] }) } } }))
vi.mock('@/api/admin/usage', () => ({
  adminUsageAPI: { listCleanupTasks: async () => ({ items: [] }), createCleanupTask }
}))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showSuccess: vi.fn() }) }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))
enableAutoUnmount(afterEach)
afterEach(() => { vi.restoreAllMocks() })

it('shows the active cleanup scope on open, after edits and on confirmation', async () => {
  const options = Intl.DateTimeFormat().resolvedOptions()
  const zone = vi.spyOn(Intl.DateTimeFormat.prototype, 'resolvedOptions')
  zone.mockReturnValue({ ...options, timeZone: 'Asia/Tokyo' })
  const wrapper = mount(UsageCleanupDialog, {
    props: {
      show: false, startDate: '2026-09-01', endDate: '2026-09-02',
      filters: { model: 'first-model', user_id: 11, api_key_id: 22, account_id: 33, group_id: 44 }
    },
    global: { stubs: { teleport: true } }
  })
  await wrapper.setProps({ show: true })
  const model = wrapper.get('.select-trigger')
  expect(model.text()).toBe('first-model')
  for (const id of ['#11', '#22', '#33', '#44']) expect(wrapper.text()).toContain(id)

  await wrapper.setProps({ modelOptions: ['second-model'] })
  expect(model.text()).toBe('first-model')
  await model.trigger('click')
  await wrapper.findAll('[role="option"]').find(option => option.text() === 'second-model')!.trigger('click')
  await wrapper.get('[aria-label="Clear user filter"]').trigger('click')
  expect(wrapper.text()).toContain('Asia/Tokyo')
  zone.mockReturnValue({ ...options, timeZone: 'Europe/Paris' })
  await wrapper.get('button.btn-danger').trigger('click')
  const confirmation = wrapper.findAll('[role="dialog"]')[1]
  for (const value of ['2026-09-01', '2026-09-02', 'Asia/Tokyo', 'second-model', '#33', '#44']) {
    expect(confirmation.text()).toContain(value)
  }
  expect(confirmation.text()).not.toMatch(/first-model|#11|#22/)
  await confirmation.findAll('button').find(button => button.text() === 'admin.usage.cleanup.confirmSubmit')!.trigger('click')
  expect(createCleanupTask).toHaveBeenNthCalledWith(1, {
    start_date: '2026-09-01', end_date: '2026-09-02', timezone: 'Asia/Tokyo',
    model: 'second-model', account_id: 33, group_id: 44
  })

  await wrapper.setProps({ show: false })
  await wrapper.setProps({
    show: true, startDate: '2026-08-31', endDate: '2026-09-03',
    filters: { user_id: 55, api_key_id: 66, account_id: 0, model: 'second-model' }
  })
  await wrapper.get('.select-trigger').trigger('click')
  await wrapper.findAll('[role="option"]').find(option => option.text() === 'admin.usage.allModels')!.trigger('click')
  await wrapper.get('button.btn-danger').trigger('click')
  const reopened = wrapper.findAll('[role="dialog"]')[1]
  for (const value of ['2026-08-31', '2026-09-03', 'Europe/Paris', 'admin.usage.allModels', '#55', '#66']) {
    expect(reopened.text()).toContain(value)
  }
  expect(reopened.text()).not.toMatch(/2026-09-0[12]|second-model|#0|#33|#44/)
  await reopened.findAll('button').find(button => button.text() === 'admin.usage.cleanup.confirmSubmit')!.trigger('click')
  expect(createCleanupTask).toHaveBeenCalledTimes(2)
  expect(createCleanupTask).toHaveBeenNthCalledWith(2, {
    start_date: '2026-08-31', end_date: '2026-09-03', timezone: 'Europe/Paris',
    user_id: 55, api_key_id: 66
  })
})
