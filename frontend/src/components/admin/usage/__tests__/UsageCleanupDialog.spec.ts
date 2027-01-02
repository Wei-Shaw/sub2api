import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import type { AdminUsageQueryParams } from '@/api/admin/usage'
import UsageCleanupDialog from '../UsageCleanupDialog.vue'
import UsageFilters from '../UsageFilters.vue'
import Pagination from '@/components/common/Pagination.vue'

const { listCleanupTasks, cancelCleanupTask, createCleanupTask, showError } = vi.hoisted(() => ({
  listCleanupTasks: vi.fn(),
  cancelCleanupTask: vi.fn(),
  createCleanupTask: vi.fn(),
  showError: vi.fn()
}))
vi.mock('@/api/admin', () => ({ adminAPI: { groups: { list: async () => ({ items: [] }) } } }))
vi.mock('@/api/admin/usage', () => ({ adminUsageAPI: { listCleanupTasks, cancelCleanupTask, createCleanupTask } }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError, showSuccess: vi.fn() }) }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))
enableAutoUnmount(afterEach)
beforeEach(() => { vi.clearAllMocks(); vi.spyOn(console, 'error').mockImplementation(() => {}) })
afterEach(() => { vi.restoreAllMocks() })
const page = (number: number) => ({ items: [{ id: number, status: 'succeeded', deleted_rows: number, filters: {} }], total: 15, page: number, page_size: 5 })
async function openDialog(filters: AdminUsageQueryParams = {}, startDate = '2026-09-01', endDate = '2026-09-02') {
  listCleanupTasks.mockResolvedValue(page(1))
  const wrapper = mount(UsageCleanupDialog, {
    props: { show: false, filters, startDate, endDate },
    global: {
      stubs: {
        BaseDialog: { props: ['show'], template: '<div v-if="show"><slot/><slot name="footer"/></div>' },
        Pagination: true
      }
    },
  })
  await wrapper.setProps({ show: true })
  await flushPromises()
  return wrapper
}

describe('cleanup creation and cancellation', () => {
  it('allows cancellation but not creation without explicit calendar dates', async () => {
    const first = page(1)
    first.items[0].status = 'running'
    listCleanupTasks.mockResolvedValueOnce(first)
    const wrapper = await openDialog({}, '', '')
    expect(wrapper.findComponent(UsageFilters).exists()).toBe(false)
    expect(wrapper.find('p.break-words').exists()).toBe(false)
    expect(wrapper.text()).toContain('admin.usage.cleanup.range:')
    expect(wrapper.text()).toContain('admin.usage.cleanup.requiresDateRange')
    expect(wrapper.text()).not.toContain('admin.usage.cleanup.submit')
    expect(wrapper.text()).toContain('#1')
    await wrapper.findAll('button').find(b => b.text() === 'admin.usage.cleanup.cancel')!.trigger('click')
    await wrapper.findAll('button').find(b => b.text() === 'admin.usage.cleanup.cancelConfirm')!.trigger('click')
    await flushPromises()
    expect(cancelCleanupTask).toHaveBeenCalledWith(1)
    expect(createCleanupTask).not.toHaveBeenCalled()
  })

  it('blocks submission if the range switches to rolling during confirmation', async () => {
    const wrapper = await openDialog()
    await wrapper.get('button.btn-danger').trigger('click')
    expect(wrapper.text()).toContain('admin.usage.cleanup.confirmSubmit')
    await wrapper.setProps({ startDate: '', endDate: '' })
    expect(wrapper.text()).not.toContain('admin.usage.cleanup.confirmSubmit')
    expect(wrapper.text()).not.toContain('2026-09-01')
    await wrapper.setProps({ startDate: '2026-09-03', endDate: '2026-09-04' })
    expect(wrapper.text()).toContain('2026-09-03')
    expect(wrapper.text()).not.toContain('admin.usage.cleanup.confirmSubmit')
    expect(createCleanupTask).not.toHaveBeenCalled()
  })
})

describe('cleanup filters', () => {
  const listOnly = { native_compaction_v2: true, billing_mode: 'image', upstream_model_mismatch: false }

  it('keeps list-only filters available on the usage list', () => {
    const wrapper = mount(UsageFilters, {
      props: { modelValue: { ...listOnly }, exporting: false }
    })
    const choices = wrapper.findAll('button[aria-haspopup]').map(button => button.text())
    expect(choices).toEqual(expect.arrayContaining([
      'usage.compactionOnly', 'admin.usage.billingModeImage', 'admin.usage.upstreamModelMatchedOnly'
    ]))
  })

  it('shows only filters that can constrain cleanup', async () => {
    const wrapper = await openDialog({ ...listOnly, request_type: 'sync', billing_type: 0 })
    expect(new Set(wrapper.findAll('label').map(label => label.text()))).toEqual(new Set([
      'admin.usage.userFilter', 'usage.apiKeyFilter', 'usage.model', 'admin.usage.account',
      'usage.type', 'admin.usage.billingType', 'admin.usage.group'
    ]))
    const choices = wrapper.findAll('button[aria-haspopup]').map(button => button.text())
    expect(choices).toHaveLength(4)
    expect(choices).toContain('usage.sync')
    expect(choices).toContain('admin.usage.billingTypeBalance')
  })

  it.each([
    { input: { request_type: 'sync' as const }, expected: { request_type: 'sync', stream: false } },
    { input: { stream: true }, expected: { stream: true } }
  ])('submits only supported conditions with $input', async ({ input, expected }) => {
    const supported = { user_id: 1, api_key_id: 2, account_id: 3, group_id: 4, model: 'example', billing_type: 0 }
    const wrapper = await openDialog({ ...supported, ...listOnly, ...input })
    await wrapper.get('button.btn-danger').trigger('click')
    const confirm = wrapper.findAll('button').find(button => button.text() === 'admin.usage.cleanup.confirmSubmit')
    await confirm!.trigger('click')
    await flushPromises()
    expect(createCleanupTask).toHaveBeenCalledTimes(1)
    expect(createCleanupTask.mock.calls[0][0]).toStrictEqual({
      ...supported,
      ...expected,
      start_date: '2026-09-01',
      end_date: '2026-09-02',
      timezone: expect.any(String)
    })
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
