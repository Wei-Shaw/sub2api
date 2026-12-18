import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'

import AccountPoolInspector from '../AccountPoolInspector.vue'

const mocks = vi.hoisted(() => ({
  getAllWithCount: vi.fn(),
  list: vi.fn()
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    proxies: { getAllWithCount: mocks.getAllWithCount },
    accounts: { list: mocks.list }
  }
}))

vi.mock('vue-i18n', () => ({
  useI18n: () => ({
    t: (key: string, params?: Record<string, unknown>) =>
      params ? `${key}(${JSON.stringify(params)})` : key
  })
}))

const proxies = [
  { id: 1, name: 'res-gw-a', host: 'gw-a.example.com', port: 8000, status: 'active', account_count: 6 },
  { id: 2, name: 'res-gw-b', host: 'gw-b.example.com', port: 8000, status: 'expired', account_count: 1 },
  { id: 3, name: 'res-gw-c', host: 'gw-c.example.com', port: 8000, status: 'active', account_count: 0 }
]

const accounts = [
  ...Array.from({ length: 6 }, (_, i) => ({
    id: 100 + i,
    name: `acc-a${i}@x.com`,
    status: 'active',
    schedulable: true,
    proxy_id: 1,
    credentials: { plan_type: 'plus' }
  })),
  { id: 200, name: 'acc-b0@x.com', status: 'active', schedulable: true, proxy_id: 2, credentials: { plan_type: 'plus' } },
  { id: 300, name: 'acc-unbound@x.com', status: 'active', schedulable: false, proxy_id: null, credentials: {} }
]

const mountInspector = async () => {
  const wrapper = mount(AccountPoolInspector, {
    props: { show: false },
    global: {
      stubs: {
        BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' },
        Icon: true
      }
    }
  })
  await wrapper.setProps({ show: true })
  await flushPromises()
  return wrapper
}

describe('AccountPoolInspector', () => {
  beforeEach(() => {
    mocks.getAllWithCount.mockReset()
    mocks.list.mockReset()
    mocks.getAllWithCount.mockResolvedValue(proxies)
    mocks.list.mockResolvedValue({ items: accounts, total: accounts.length })
  })

  it('loads proxies with account counts and the first account page when opened', async () => {
    const wrapper = await mountInspector()
    expect(mocks.getAllWithCount).toHaveBeenCalledTimes(1)
    expect(mocks.list).toHaveBeenCalledWith(1, 500, {})
    expect(wrapper.find('[data-testid="pool-group-proxy-1"]').exists()).toBe(true)
  })

  it('groups accounts under their proxy and flags proxies above the 5-account threshold', async () => {
    const wrapper = await mountInspector()
    const overLimit = wrapper.find('[data-testid="pool-group-proxy-1"]')
    expect(overLimit.text()).toContain('acc-a0@x.com')
    expect(overLimit.text()).toContain('acc-a5@x.com')
    expect(overLimit.classes().join(' ')).toContain('border-amber-300')

    const withinLimit = wrapper.find('[data-testid="pool-group-proxy-2"]')
    expect(withinLimit.classes().join(' ')).toContain('border-gray-200')

    // 空代理仍列出来，方便发现「建了代理却没挂账号」
    expect(wrapper.find('[data-testid="pool-group-proxy-3"]').exists()).toBe(true)
    // 未绑定代理的账号单独成组
    expect(wrapper.find('[data-testid="pool-group-proxy-none"]').text()).toContain('acc-unbound@x.com')
  })

  it('narrows the list to one proxy when a filter is picked', async () => {
    const wrapper = await mountInspector()
    await wrapper.find('#pool-inspector-proxy-filter').setValue('proxy-2')
    expect(wrapper.find('[data-testid="pool-group-proxy-1"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="pool-group-proxy-2"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="pool-group-proxy-none"]').exists()).toBe(false)
  })

  it('surfaces load failures instead of rendering an empty pool', async () => {
    mocks.getAllWithCount.mockRejectedValue(new Error('proxy api down'))
    const wrapper = await mountInspector()
    expect(wrapper.text()).toContain('proxy api down')
  })

  it('emits close from the footer button', async () => {
    const wrapper = await mountInspector()
    const buttons = wrapper.findAll('button')
    const closeButton = buttons[buttons.length - 1]
    await closeButton.trigger('click')
    expect(wrapper.emitted('close')).toHaveLength(1)
  })
})
