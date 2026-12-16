import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import UsageCleanupDialog from '../UsageCleanupDialog.vue'
import Pagination from '@/components/common/Pagination.vue'

const { listCleanupTasks, cancelCleanupTask, createCleanupTask, showError } = vi.hoisted(() => ({
  listCleanupTasks: vi.fn(), cancelCleanupTask: vi.fn(), createCleanupTask: vi.fn(), showError: vi.fn()
}))
vi.mock('@/components/admin/usage/UsageFilters.vue', () => ({ default: { template: '<div />' } }))
vi.mock('@/api/admin/usage', () => ({ adminUsageAPI: { listCleanupTasks, cancelCleanupTask, createCleanupTask } }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError, showSuccess: vi.fn() }) }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))
enableAutoUnmount(afterEach)
beforeEach(() => { vi.clearAllMocks(); vi.spyOn(console, 'error').mockImplementation(() => {}) })
afterEach(() => { vi.restoreAllMocks() })
const page = (number: number) => ({ items: [{ id: number, status: 'succeeded', deleted_rows: number, filters: {} }], total: 15, page: number, page_size: 5 })
async function openDialog(startDate = '2026-09-01', endDate = '2026-09-02', first = page(1)) {
  listCleanupTasks.mockResolvedValueOnce(first)
  const wrapper = mount(UsageCleanupDialog, {
    props: { show: false, filters: {}, startDate, endDate },
    global: { stubs: { BaseDialog: { template: '<div><slot/><slot name="footer"/></div>' }, UsageFilters: true, ConfirmDialog: true, Pagination: true } },
  })
  await wrapper.setProps({ show: true })
  await flushPromises()
  return wrapper
}

describe('cleanup creation and cancellation', () => {
  it('allows cancellation but not creation without explicit calendar dates', async () => {
    const first = page(1)
    first.items[0].status = 'running'
    const wrapper = await openDialog('', '', first)
    expect(wrapper.text()).toContain('admin.usage.cleanup.requiresDateRange')
    expect(wrapper.text()).not.toContain('admin.usage.cleanup.submit')
    expect(wrapper.text()).toContain('#1')
    await wrapper.findAll('button').find(b => b.text() === 'admin.usage.cleanup.cancel')!.trigger('click')
    listCleanupTasks.mockResolvedValueOnce(page(1))
    const dialog = wrapper.getComponent({ name: 'ConfirmDialog' })
    expect(dialog.props('show')).toBe(true)
    dialog.vm.$emit('confirm')
    await flushPromises()
    expect(cancelCleanupTask).toHaveBeenCalledWith(1)
    expect(createCleanupTask).not.toHaveBeenCalled()
  })

  it('creates a task with exactly the confirmed calendar dates', async () => {
    const wrapper = await openDialog()
    await wrapper.get('button.btn-danger').trigger('click')
    listCleanupTasks.mockResolvedValueOnce(page(1))
    wrapper.getComponent({ name: 'ConfirmDialog' }).vm.$emit('confirm')
    await flushPromises()
    expect(createCleanupTask).toHaveBeenCalledWith(expect.objectContaining({
      start_date: '2026-09-01', end_date: '2026-09-02'
    }))
  })
})

describe('cleanup task pagination', () => {
  it.each(['success', 'failure'])('ignores an older page request that completes with %s', async (outcome) => {
    const wrapper = await openDialog()
    let resolve!: (value: object) => void
    let reject!: (error: Error) => void
    listCleanupTasks.mockImplementationOnce(() => new Promise((res, rej) => { resolve = res; reject = rej }))
    wrapper.findComponent(Pagination).vm.$emit('update:page', 2)
    await flushPromises()
    listCleanupTasks.mockResolvedValueOnce(page(3))
    wrapper.findComponent(Pagination).vm.$emit('update:page', 3)
    await flushPromises()
    if (outcome === 'success') resolve(page(2))
    else reject(new Error('old failure'))
    await flushPromises()
    expect(wrapper.findComponent(Pagination).props('page')).toBe(3)
    expect(wrapper.text()).toContain('#3')
    expect(showError).not.toHaveBeenCalled()
  })

  it('ignores a pending result after the dialog is closed and reopened', async () => {
    const wrapper = await openDialog()
    let resolve!: (value: object) => void
    listCleanupTasks.mockImplementationOnce(() => new Promise(res => { resolve = res }))
    wrapper.findComponent(Pagination).vm.$emit('update:page', 2)
    await flushPromises()
    await wrapper.setProps({ show: false })
    listCleanupTasks.mockResolvedValueOnce(page(1))
    await wrapper.setProps({ show: true })
    await flushPromises()
    resolve(page(2))
    await flushPromises()
    expect(wrapper.findComponent(Pagination).props('page')).toBe(1)
    expect(wrapper.text()).toContain('#1')
  })
})
